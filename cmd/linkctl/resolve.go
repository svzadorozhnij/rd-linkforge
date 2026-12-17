package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"time"
	"unicode"
)

const (
	// resolveTimeout bounds a whole exchange with the resolver: dial, request and answer.
	resolveTimeout     = 5 * time.Second
	defaultResolveAddr = "127.0.0.1:7070"
)

// validateCode rejects codes that would break the one-line protocol.
func validateCode(code string) error {
	if code == "" {
		return errors.New("usage: linkctl resolve [-addr HOST:PORT] CODE; CODE must not be empty")
	}
	if strings.IndexFunc(code, unicode.IsSpace) >= 0 {
		return errors.New("usage: linkctl resolve [-addr HOST:PORT] CODE; CODE must not contain whitespace")
	}
	return nil
}

// resolveCode asks the resolver at addr where code leads. It prints the target
// to stdout and returns the exit code.
func resolveCode(ctx context.Context, addr, code string, stdout, stderr io.Writer, logger *slog.Logger) int {
	line, ok := ask(ctx, addr, "RESOLVE "+code, logger)
	if !ok {
		return 1
	}
	target, ok := strings.CutPrefix(line, "OK ")
	if !ok {
		_, _ = fmt.Fprintf(stderr, "resolver answered: %s\n", line)
		return 1
	}
	if _, err := fmt.Fprintln(stdout, target); err != nil {
		logger.Error("write target", "error", err)
		return 1
	}
	return 0
}

// ping checks that the resolver at addr answers. It prints the answer and the time it took
// to stdout and returns the exit code.
func ping(ctx context.Context, addr string, stdout, stderr io.Writer, logger *slog.Logger) int {
	start := time.Now()
	line, ok := ask(ctx, addr, "PING", logger)
	if !ok {
		return 1
	}
	if line != "PONG" {
		_, _ = fmt.Fprintf(stderr, "resolver answered: %s\n", line)
		return 1
	}
	if _, err := fmt.Fprintf(stdout, "PONG %s\n", time.Since(start).Round(time.Microsecond)); err != nil {
		logger.Error("write answer", "error", err)
		return 1
	}
	return 0
}

// ask sends one request line to the resolver at addr and returns the answer line. It logs
// a failure and reports false.
func ask(ctx context.Context, addr, request string, logger *slog.Logger) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()

	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		logger.Error("connect to resolver", "addr", addr, "error", err)
		return "", false
	}
	defer conn.Close()

	// Reads and writes do not watch the context by themselves: when it ends
	// (Ctrl+C or the timeout), the deadline makes them return at once.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	if _, err := io.WriteString(conn, request+"\n"); err != nil {
		logger.Error("send request", "addr", addr, "error", err)
		return "", false
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = ctxErr
		}
		logger.Error("read answer", "addr", addr, "error", err)
		return "", false
	}
	return strings.TrimRight(line, "\r\n"), true
}
