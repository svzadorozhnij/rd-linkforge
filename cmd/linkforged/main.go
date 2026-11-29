// Command linkforged is the Linkforge service binary.
package main

import (
	"context"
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

	"github.com/skskuzan/rd-linkforge/internal/config"
	"github.com/skskuzan/rd-linkforge/internal/link"
	"github.com/skskuzan/rd-linkforge/internal/linkio"
	"github.com/skskuzan/rd-linkforge/internal/store"
	"github.com/skskuzan/rd-linkforge/internal/transport"
	"github.com/skskuzan/rd-linkforge/internal/transport/tcp"
	"github.com/skskuzan/rd-linkforge/pkg/cache"
)

// shutdownTimeout bounds the graceful shutdown of the listeners.
const shutdownTimeout = 15 * time.Second

const usage = "usage: linkforged -db FILE"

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
	db := fs.String("db", "", "path of the JSON Lines link database (required)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2 // the flag package has already printed the error and the usage
	}
	if *db == "" {
		_, _ = fmt.Fprintln(stderr, "linkforged: -db is required")
		fs.Usage()
		return 2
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

	st, count, err := loadStore(ctx, *db)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}

	lru, err := cache.NewLRU[string, link.Link](cfg.CacheSize)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "create cache:", err)
		return 1
	}
	svc := link.NewService(st, link.WithCache(lru))

	var srv transport.Server = tcp.NewServer(cfg.TCPAddr, svc, tcp.WithLogger(logger))
	if err := srv.Start(ctx); err != nil {
		_, _ = fmt.Fprintln(stderr, "start resolver:", err)
		return 1
	}
	logger.Info("resolver started", "addr", srv.Addr(), "links", count)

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

// loadStore reads the database file into a new in-memory store and returns
// the store and the number of links in it.
func loadStore(ctx context.Context, path string) (*store.Store, int, error) {
	links, err := linkio.LoadFile(path)
	if err != nil {
		return nil, 0, fmt.Errorf("load database: %w", err)
	}
	st := store.New()
	for _, l := range links {
		if _, err := st.Create(ctx, l); err != nil {
			return nil, 0, fmt.Errorf("restore link %d (%q): %w", l.ID, l.Code, err)
		}
	}
	return st, len(links), nil
}
