package main

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skskuzan/rd-linkforge/internal/link"
	"github.com/skskuzan/rd-linkforge/internal/transport/tcp"
)

// fakeResolver answers from a fixed map.
type fakeResolver map[string]string

func (r fakeResolver) Resolve(_ context.Context, code string) (link.Link, error) {
	target, ok := r[code]
	if !ok {
		return link.Link{}, fmt.Errorf("resolve %q: %w", code, link.ErrNotFound)
	}
	return link.Link{Code: code, Target: target}, nil
}

// startResolver runs a real tcp.Server on a free port and returns its address.
func startResolver(t *testing.T) string {
	t.Helper()
	srv := tcp.NewServer("127.0.0.1:0", fakeResolver{"docs": "https://go.dev/doc"})
	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("start resolver: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Errorf("shutdown resolver: %v", err)
		}
	})
	return srv.Addr()
}

// startSilentServer accepts connections and never answers.
func startSilentServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var (
		mu    sync.Mutex
		conns []net.Conn
		wg    sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return // the listener was closed
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			conn.Close()
		}
	})
	return ln.Addr().String()
}

// closedAddr returns an address where nothing listens.
func closedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	return addr
}

func TestResolveKnownCode(t *testing.T) {
	addr := startResolver(t)
	code, stdout, stderr := callCLI(t, t.Context(), []string{"resolve", "-addr", addr, "docs"}, nil)
	if code != 0 || stdout != "https://go.dev/doc\n" {
		t.Fatalf("code %d, stdout %q, stderr %q; want 0 and the target", code, stdout, stderr)
	}
}

func TestResolveUnknownCode(t *testing.T) {
	addr := startResolver(t)
	code, stdout, stderr := callCLI(t, t.Context(), []string{"resolve", "-addr", addr, "missing"}, nil)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "resolver answered: ERR not_found") {
		t.Fatalf("code %d, stdout %q, stderr %q; want 1 and the answer in stderr", code, stdout, stderr)
	}
}

func TestResolveUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"resolve"},
		{"resolve", "a", "b"},
		{"resolve", ""},
		{"resolve", "a b"},
		{"resolve", "a\tb"},
		{"resolve", "a\nb"},
		{"resolve", " a"},
		{"resolve", "-addr"},
		{"resolve", "-addr", "127.0.0.1:1"},
		{"resolve", "-unknown", "a"},
		{"resolve", "a", "-addr", "127.0.0.1:1"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, stdout, stderr := callCLI(t, t.Context(), args, nil)
			if code != 2 || stdout != "" || stderr == "" {
				t.Fatalf("code %d, stdout %q, stderr %q; want usage error", code, stdout, stderr)
			}
		})
	}
}

func TestResolveServerDown(t *testing.T) {
	code, stdout, stderr := callCLI(t, t.Context(), []string{"resolve", "-addr", closedAddr(t), "docs"}, nil)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "connect to resolver") {
		t.Fatalf("code %d, stdout %q, stderr %q; want a connection error", code, stdout, stderr)
	}
}

func TestResolveSilentServerHonoursTheContext(t *testing.T) {
	addr := startSilentServer(t)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	type result struct {
		code           int
		stdout, stderr string
	}
	done := make(chan result, 1)
	go func() {
		code, stdout, stderr := callCLI(t, ctx, []string{"resolve", "-addr", addr, "docs"}, nil)
		done <- result{code, stdout, stderr}
	}()

	select {
	case r := <-done:
		if r.code != 1 || r.stdout != "" || !strings.Contains(r.stderr, "read answer") {
			t.Fatalf("code %d, stdout %q, stderr %q; want a read error", r.code, r.stdout, r.stderr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("resolve did not return after its context ended")
	}
}
