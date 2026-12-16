// Command linkforged is the Linkforge service binary.
package main

import (
	"context"
	"crypto/rand"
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

	"github.com/skskuzan/rd-linkforge/internal/config"
	"github.com/skskuzan/rd-linkforge/internal/link"
	"github.com/skskuzan/rd-linkforge/internal/store/postgres"
	"github.com/skskuzan/rd-linkforge/internal/transport"
	"github.com/skskuzan/rd-linkforge/internal/transport/tcp"
	"github.com/skskuzan/rd-linkforge/pkg/cache"
	"github.com/skskuzan/rd-linkforge/pkg/shortid"
)

// shutdownTimeout bounds the graceful shutdown of the listeners.
const shutdownTimeout = 15 * time.Second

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

	lru, err := cache.NewLRU[string, link.Link](cfg.CacheSize)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "create cache:", err)
		return 1
	}
	svc := link.NewService(
		postgres.NewLinkStore(pool),
		link.WithCache(lru),
		link.WithCodeGenerator(shortid.NewCodeGenerator(rand.Reader)),
	)

	var srv transport.Server = tcp.NewServer(cfg.TCPAddr, svc, tcp.WithLogger(logger))
	if err := srv.Start(ctx); err != nil {
		_, _ = fmt.Fprintln(stderr, "start resolver:", err)
		return 1
	}
	logger.Info("resolver started", "addr", srv.Addr())

	<-ctx.Done()

	// ctx is already done, so the shutdown gets a fresh context of its own.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("resolver shutdown failed", "error", err)
		return 1
	}
	logger.Info("resolver stopped")
	return 0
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
