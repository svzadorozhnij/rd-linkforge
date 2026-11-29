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
	// resolveTimeout bounds the whole resolve command: dial, request and answer.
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
	ctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()

	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		logger.Error("connect to resolver", "addr", addr, "error", err)
		return 1
	}
	defer conn.Close()

	// Reads and writes do not watch the context by themselves: when it ends
	// (Ctrl+C or the timeout), the deadline makes them return at once.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	if _, err := io.WriteString(conn, "RESOLVE "+code+"\n"); err != nil {
		logger.Error("send request", "addr", addr, "error", err)
		return 1
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = ctxErr
		}
		logger.Error("read answer", "addr", addr, "error", err)
		return 1
	}
	line = strings.TrimRight(line, "\r\n")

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
