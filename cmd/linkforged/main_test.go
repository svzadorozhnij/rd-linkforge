package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skskuzan/rd-linkforge/internal/link"
	"github.com/skskuzan/rd-linkforge/internal/linkio"
)

const (
	testDSN    = "postgres://user:pg-secret-password@db:5432/linkforge"
	testMongo  = "mongodb://user:mongo-secret-password@mongo:27017"
	testSecret = "jwt-secret-0123456789abcdef0123456789"
)

// testEnv returns an environment lookup with valid credentials plus extra.
func testEnv(t *testing.T, extra map[string]string) func(string) (string, bool) {
	t.Helper()
	vars := map[string]string{
		"LF_PG_DSN":     testDSN,
		"LF_MONGO_URI":  testMongo,
		"LF_JWT_SECRET": testSecret,
	}
	for k, v := range extra {
		if v == "" {
			delete(vars, k)
			continue
		}
		vars[k] = v
	}
	return func(key string) (string, bool) {
		v, ok := vars[key]
		return v, ok
	}
}

// writeDB saves links to a database file inside t.TempDir and returns its path.
func writeDB(t *testing.T, links []link.Link) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "links.jsonl")
	if err := linkio.SaveFile(path, links); err != nil {
		t.Fatalf("save database: %v", err)
	}
	return path
}

func testLinks() []link.Link {
	created := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return []link.Link{
		{ID: 1, Code: "000001", Target: "https://go.dev", OwnerID: "cli", CreatedAt: created},
		{ID: 2, Code: "000002", Target: "https://example.com", OwnerID: "cli", CreatedAt: created},
		{ID: 3, Code: "old", Target: "https://old.example", OwnerID: "cli", CreatedAt: created,
			ExpiresAt: created.Add(time.Hour)},
	}
}

// freeAddr asks the system for a free port. The configuration rejects port 0.
func freeAddr(t *testing.T) string {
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

func assertNoCredentials(t *testing.T, out string) {
	t.Helper()
	for _, secret := range []string{testDSN, testMongo, testSecret, "pg-secret-password", "mongo-secret-password"} {
		if strings.Contains(out, secret) {
			t.Errorf("stderr leaks a credential %q:\n%s", secret, out)
		}
	}
}

func TestRunUsageErrors(t *testing.T) {
	db := writeDB(t, testLinks())
	for _, tc := range []struct {
		name string
		args []string
		env  map[string]string
		want string
	}{
		{"no db", nil, nil, "-db is required"},
		{"empty db", []string{"-db", ""}, nil, "-db is required"},
		{"unknown flag", []string{"-db", db, "-verbose"}, nil, "flag provided but not defined"},
		{"extra argument", []string{"-db", db, "extra"}, nil, `unexpected argument "extra"`},
		{"invalid log level", []string{"-db", db}, map[string]string{"LF_LOG_LEVEL": "loud"}, "LF_LOG_LEVEL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			code := run(t.Context(), tc.args, testEnv(t, tc.env), &stderr)
			if code != 2 {
				t.Fatalf("exit code = %d, want 2; stderr:\n%s", code, stderr.String())
			}
			out := stderr.String()
			if !strings.Contains(out, tc.want) || !strings.Contains(out, "usage: linkforged -db FILE") {
				t.Errorf("stderr = %q, want %q and the usage", out, tc.want)
			}
			assertNoCredentials(t, out)
		})
	}
}

func TestRunHelp(t *testing.T) {
	var stderr bytes.Buffer
	if code := run(t.Context(), []string{"-h"}, testEnv(t, nil), &stderr); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if !strings.Contains(stderr.String(), "usage: linkforged -db FILE") {
		t.Errorf("stderr = %q, want the usage", stderr.String())
	}
}

func TestRunFailures(t *testing.T) {
	good := writeDB(t, testLinks())
	duplicate := writeDB(t, []link.Link{
		{ID: 1, Code: "same", Target: "https://a.example", OwnerID: "cli"},
		{ID: 2, Code: "same", Target: "https://b.example", OwnerID: "cli"},
	})

	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { busy.Close() })

	for _, tc := range []struct {
		name string
		db   string
		env  map[string]string
		want string
	}{
		{"invalid configuration", good, map[string]string{"LF_JWT_SECRET": "too-short", "LF_MONGO_URI": ""}, "invalid configuration:"},
		{"missing database", filepath.Join(t.TempDir(), "missing.jsonl"), nil, "load database:"},
		{"duplicate codes", duplicate, nil, "restore link"},
		{"busy address", good, map[string]string{"LF_TCP_ADDR": busy.Addr().String()}, "start resolver"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"LF_TCP_ADDR": freeAddr(t)}
			for k, v := range tc.env {
				env[k] = v
			}
			var stderr bytes.Buffer
			code := run(t.Context(), []string{"-db", tc.db}, testEnv(t, env), &stderr)
			if code != 1 {
				t.Fatalf("exit code = %d, want 1; stderr:\n%s", code, stderr.String())
			}
			out := stderr.String()
			if !strings.Contains(out, tc.want) {
				t.Errorf("stderr = %q, want it to contain %q", out, tc.want)
			}
			assertNoCredentials(t, out)
			if strings.Contains(out, "too-short") {
				t.Errorf("stderr leaks the invalid JWT secret:\n%s", out)
			}
		})
	}
}

// logWatcher is a concurrency-safe log sink that closes started when the
// "resolver started" record appears.
type logWatcher struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	once    sync.Once
	started chan struct{}
}

func newLogWatcher() *logWatcher {
	return &logWatcher{started: make(chan struct{})}
}

func (w *logWatcher) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.buf.Write(p)
	if strings.Contains(w.buf.String(), `"msg":"resolver started"`) {
		w.once.Do(func() { close(w.started) })
	}
	return n, err
}

func (w *logWatcher) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// startedAddr reads the addr attribute of the "resolver started" record.
func (w *logWatcher) startedAddr(t *testing.T) string {
	t.Helper()
	for _, line := range strings.Split(w.String(), "\n") {
		var rec struct {
			Msg   string `json:"msg"`
			Addr  string `json:"addr"`
			Links int    `json:"links"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil || rec.Msg != "resolver started" {
			continue
		}
		if rec.Links != len(testLinks()) {
			t.Errorf("links = %d, want %d", rec.Links, len(testLinks()))
		}
		return rec.Addr
	}
	t.Fatalf("no resolver started record in the log:\n%s", w.String())
	return ""
}

func ask(t *testing.T, conn net.Conn, r *bufio.Reader, line string) string {
	t.Helper()
	if _, err := io.WriteString(conn, line+"\n"); err != nil {
		t.Errorf("write %q: %v", line, err)
		return ""
	}
	got, err := r.ReadString('\n')
	if err != nil {
		t.Errorf("read answer to %q: %v", line, err)
	}
	return strings.TrimSuffix(got, "\n")
}

func TestRunServesAndShutsDown(t *testing.T) {
	db := writeDB(t, testLinks())
	logs := newLogWatcher()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	exit := make(chan int, 1)
	go func() {
		exit <- run(ctx, []string{"-db", db}, testEnv(t, map[string]string{"LF_TCP_ADDR": freeAddr(t)}), logs)
	}()

	select {
	case <-logs.started:
	case code := <-exit:
		t.Fatalf("run returned %d before the resolver started; log:\n%s", code, logs.String())
	case <-time.After(5 * time.Second):
		t.Fatalf("the resolver did not start; log:\n%s", logs.String())
	}
	addr := logs.startedAddr(t)

	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
			if err != nil {
				t.Errorf("dial: %v", err)
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			r := bufio.NewReader(conn)
			for _, tc := range []struct{ send, want string }{
				{"RESOLVE 000001", "OK https://go.dev"},
				{"RESOLVE 000001", "OK https://go.dev"}, // the second answer comes from the cache
				{"RESOLVE 000002", "OK https://example.com"},
				{"RESOLVE missing", "ERR not_found"},
				{"RESOLVE old", "ERR not_found"},
				{"PING", "PONG"},
			} {
				if got := ask(t, conn, r, tc.send); got != tc.want {
					t.Errorf("%q -> %q, want %q", tc.send, got, tc.want)
				}
			}
		}()
	}
	wg.Wait()

	cancel()
	select {
	case code := <-exit:
		if code != 0 {
			t.Fatalf("exit code = %d, want 0; log:\n%s", code, logs.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not return after the context was cancelled")
	}

	out := logs.String()
	if !strings.Contains(out, `"msg":"resolver stopped"`) {
		t.Errorf("log does not contain resolver stopped:\n%s", out)
	}
	assertNoCredentials(t, out)
	if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		conn.Close()
		t.Error("the port still accepts connections after run returned")
	}
}
