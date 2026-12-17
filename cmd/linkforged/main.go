// Command linkforged is the Linkforge service binary.
package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/skskuzan/rd-linkforge/internal/auth"
	"github.com/skskuzan/rd-linkforge/internal/click"
	"github.com/skskuzan/rd-linkforge/internal/config"
	"github.com/skskuzan/rd-linkforge/internal/link"
	"github.com/skskuzan/rd-linkforge/internal/observability"
	"github.com/skskuzan/rd-linkforge/internal/store/mongodb"
	"github.com/skskuzan/rd-linkforge/internal/store/postgres"
	"github.com/skskuzan/rd-linkforge/internal/transport"
	"github.com/skskuzan/rd-linkforge/internal/transport/admin"
	"github.com/skskuzan/rd-linkforge/internal/transport/rest"
	"github.com/skskuzan/rd-linkforge/internal/transport/tcp"
	"github.com/skskuzan/rd-linkforge/pkg/cache"
	"github.com/skskuzan/rd-linkforge/pkg/shortid"
)

const (
	// shutdownTimeout bounds the whole graceful shutdown.
	shutdownTimeout = 15 * time.Second
	// disconnectTimeout bounds closing the MongoDB client, after the shutdown.
	disconnectTimeout = 5 * time.Second
	// cacheTTL bounds how long this instance can serve a link deleted on another one.
	cacheTTL = 5 * time.Minute
	// tokenTTL is how long a login lasts.
	tokenTTL = 15 * time.Minute
	// authPerMinute slows down guessing passwords; each attempt also costs a bcrypt hash.
	authPerMinute = 20
	// createPerMinute keeps one account from filling the database.
	createPerMinute = 300
)

const usage = "usage: linkforged (configuration comes from LF_* environment variables)"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.LookupEnv, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, env func(string) (string, bool), stderr io.Writer) int {
	if env == nil {
		env = os.LookupEnv
	}

	fs := flag.NewFlagSet("linkforged", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { _, _ = fmt.Fprintln(stderr, usage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2 // the flag package has already printed the error and the usage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "linkforged: unexpected argument %q\n", fs.Arg(0))
		fs.Usage()
		return 2
	}

	levelText, ok := env("LF_LOG_LEVEL")
	if !ok || strings.TrimSpace(levelText) == "" {
		levelText = "info"
	}
	level, err := config.ParseLevel(levelText)
	if err != nil {
		fmt.Fprintf(stderr, "linkforged: LF_LOG_LEVEL: %v\n", err)
		fs.Usage()
		return 2
	}
	// The service logs JSON: its logs are read by machines.
	logger := slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: level}))

	cfg, err := config.NewEnvLoader(env).Load(ctx)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "invalid configuration:", err)
		return 1
	}

	pool, err := connectPostgres(ctx, cfg.PGDSN)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	defer pool.Close()

	client, clicks, err := connectMongo(ctx, cfg.MongoURI)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	defer disconnect(client, logger)

	links, err := cache.NewSharded[string, link.Link](cfg.CacheSize, cache.WithTTL(cacheTTL))
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "create cache:", err)
		return 1
	}
	metrics := observability.NewPrometheus()
	svc := link.NewService(
		postgres.NewLinkStore(pool),
		link.WithCache(links),
		link.WithMetrics(metrics),
		link.WithCodeGenerator(shortid.NewCodeGenerator(rand.Reader)),
	)

	tokens, err := auth.NewTokens([]byte(cfg.JWTSecret), tokenTTL)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "create tokens:", err)
		return 1
	}
	accounts := auth.NewService(postgres.NewUserStore(pool), tokens)

	counters := click.NewCounters()
	// Before the first new click, or it could be counted twice.
	if err := restoreCounters(ctx, clicks, counters); err != nil {
		counters.Close()
		_, _ = fmt.Fprintln(stderr, "restore statistics:", err)
		return 1
	}
	pipeline := click.NewPipeline(clicks, click.WithSink(counters), click.WithMetrics(metrics))
	pipeline.Start()

	servers := []transport.Server{
		tcp.NewServer(cfg.TCPAddr, svc, tcp.WithLogger(logger)),
		rest.NewServer(cfg.HTTPAddr, svc,
			rest.WithVerifier(tokens),
			rest.WithAccounts(accounts),
			rest.WithIngester(pipeline),
			rest.WithAggregator(counters),
			rest.WithPublisher(click.NewHub()),
			rest.WithMetrics(metrics),
			rest.WithRateLimits(authPerMinute, createPerMinute),
			rest.WithIPHashKey(ipHashKey(cfg.JWTSecret)),
			rest.WithReadiness(func(ctx context.Context) error {
				return errors.Join(pool.Ping(ctx), client.Ping(ctx, nil))
			}),
			rest.WithLogger(logger),
		),
		// Last, so that the metrics stay readable while the others stop.
		admin.NewServer(cfg.AdminAddr, metrics.Handler(), logger),
	}

	for _, srv := range servers {
		if err := srv.Start(ctx); err != nil {
			_, _ = fmt.Fprintln(stderr, "start listener:", err)
			if err := shutdown(servers, pipeline, counters); err != nil {
				logger.Error("shutdown failed", "error", err)
			}
			return 1
		}
		logger.Info("listening", "addr", srv.Addr())
	}

	<-ctx.Done()

	if err := shutdown(servers, pipeline, counters); err != nil {
		logger.Error("shutdown failed", "error", err)
		return 1
	}
	logger.Info("stopped")
	return 0
}

// restoreCounters counts the clicks that earlier runs have stored.
func restoreCounters(ctx context.Context, clicks *mongodb.ClickStore, counters *click.Counters) error {
	totals, err := clicks.HourTotals(ctx)
	if err != nil {
		return err
	}
	return counters.Restore(ctx, totals)
}

// shutdown stops the parts in the order in which a click travels: without servers no new
// click can arrive, then the pipeline writes the queued ones to MongoDB and to the
// counters, and only then may the counters stop. A server that never started is fine.
func shutdown(servers []transport.Server, pipeline *click.Pipeline, counters *click.Counters) error {
	// The context of run is already done, so the shutdown gets a fresh one of its own.
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	var errs []error
	for _, srv := range servers {
		errs = append(errs, srv.Shutdown(ctx))
	}
	errs = append(errs, pipeline.Shutdown(ctx))
	counters.Close()
	return errors.Join(errs...)
}

// ipHashKey derives the key of the client address hash from the JWT secret, so that one
// key does not do two jobs.
func ipHashKey(secret string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("ip-hash"))
	return mac.Sum(nil)
}

// connectPostgres opens a pool, checks that the database answers and applies the schema.
// Its errors never carry the DSN: it holds the password.
func connectPostgres(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		// A parse error quotes the DSN, so only say which variable is wrong.
		return nil, errors.New("connect to postgres: LF_PG_DSN is not a valid connection string")
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to postgres: %w", err)
	}
	if err := postgres.Migrate(ctx, pool); err != nil {
		pool.Close()
		return nil, err // Migrate's error already starts with "migrate:"
	}
	return pool, nil
}

// connectMongo opens a client, checks that the database answers and creates the indexes.
// Its errors never carry the URI: it holds the password.
func connectMongo(ctx context.Context, uri string) (*mongo.Client, *mongodb.ClickStore, error) {
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		// A parse error can quote the URI, so only say which variable is wrong.
		return nil, nil, errors.New("connect to mongodb: LF_MONGO_URI is not a valid connection string")
	}
	store := mongodb.NewClickStore(client.Database("linkforge"))
	err = client.Ping(ctx, nil)
	if err == nil {
		err = store.EnsureIndexes(ctx)
	}
	if err != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), disconnectTimeout)
		defer cancel()
		return nil, nil, fmt.Errorf("connect to mongodb: %w", errors.Join(err, client.Disconnect(closeCtx)))
	}
	return client, store, nil
}

func disconnect(client *mongo.Client, logger *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), disconnectTimeout)
	defer cancel()
	if err := client.Disconnect(ctx); err != nil {
		logger.Error("disconnect from mongodb failed", "error", err)
	}
}
