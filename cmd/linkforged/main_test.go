package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skskuzan/rd-linkforge/internal/link"
	"github.com/skskuzan/rd-linkforge/internal/store/postgres"
)

const (
	testDSN    = "postgres://user:pg-secret-password@db:5432/linkforge"
	testMongo  = "mongodb://user:mongo-secret-password@mongo:27017"
	testSecret = "jwt-secret-0123456789abcdef0123456789"

	// deadDSN points at a port nobody listens on; connect_timeout keeps the test fast.
	deadDSN = "postgres://postgres:secret@127.0.0.1:1/x?connect_timeout=1"

	// testSchema keeps this package's rows apart from the store tests, which empty the
	// tables of the default schema and may run at the same time.
	testSchema = "linkforged_test"
)

// testEnv returns an environment lookup with valid credentials plus extra.
// An empty value in extra removes the variable.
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

func assertNoCredentials(t *testing.T, out string, extra ...string) {
	t.Helper()
	secrets := append([]string{testDSN, testMongo, testSecret, "pg-secret-password", "mongo-secret-password"}, extra...)
	for _, secret := range secrets {
		if strings.Contains(out, secret) {
			t.Errorf("stderr leaks a credential %q:\n%s", secret, out)
		}
	}
}

func TestRunUsageErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		env  map[string]string
		want string
	}{
		{"argument", []string{"extra"}, nil, `unexpected argument "extra"`},
		{"old db flag", []string{"-db", "links.jsonl"}, nil, "flag provided but not defined"},
		{"invalid log level", nil, map[string]string{"LF_LOG_LEVEL": "loud"}, "LF_LOG_LEVEL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			code := run(t.Context(), tc.args, testEnv(t, tc.env), &stderr)
			if code != 2 {
				t.Fatalf("exit code = %d, want 2; stderr:\n%s", code, stderr.String())
			}
			out := stderr.String()
			if !strings.Contains(out, tc.want) || !strings.Contains(out, usage) {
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
	if !strings.Contains(stderr.String(), usage) {
		t.Errorf("stderr = %q, want the usage", stderr.String())
	}
}

func TestRunFailuresWithoutDatabase(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"invalid configuration", map[string]string{"LF_JWT_SECRET": "too-short", "LF_MONGO_URI": ""}, "invalid configuration:"},
		{"nobody listens", map[string]string{"LF_PG_DSN": deadDSN}, "connect to postgres:"},
		{"unparsable dsn", map[string]string{"LF_PG_DSN": "postgres://user:pg-secret-password@db:notaport/x"}, "connect to postgres:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"LF_TCP_ADDR": freeAddr(t)}
			for k, v := range tc.env {
				env[k] = v
			}
			var stderr bytes.Buffer
			code := run(t.Context(), nil, testEnv(t, env), &stderr)
			if code != 1 {
				t.Fatalf("exit code = %d, want 1; stderr:\n%s", code, stderr.String())
			}
			out := stderr.String()
			if !strings.Contains(out, tc.want) {
				t.Errorf("stderr = %q, want it to contain %q", out, tc.want)
			}
			assertNoCredentials(t, out, deadDSN, "secret@", "too-short")
		})
	}
}

// testDB prepares an empty links table in testSchema of the LF_TEST_PG_DSN database and
// returns a DSN that points run at that schema, plus a store on it.
// The test is skipped when the variable is not set.
func testDB(t *testing.T) (string, *postgres.LinkStore, *pgxpool.Pool) {
	t.Helper()

	base := os.Getenv("LF_TEST_PG_DSN")
	if base == "" {
		t.Skip("LF_TEST_PG_DSN is not set: run `docker compose up -d --wait postgres` and see the README")
	}

	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse LF_TEST_PG_DSN: %v", err)
	}
	q := u.Query()
	q.Set("search_path", testSchema)
	u.RawQuery = q.Encode()
	dsn := u.String()

	ctx := context.Background()
	admin, err := pgxpool.New(ctx, base)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS `+testSchema); err != nil {
		t.Fatalf("create schema: %v", err)
	}

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := postgres.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE links, users RESTART IDENTITY`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	return dsn, postgres.NewLinkStore(pool), pool
}

func TestRunBusyAddress(t *testing.T) {
	dsn, _, _ := testDB(t)

	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = busy.Close() })

	var stderr bytes.Buffer
	code := run(t.Context(), nil, testEnv(t, map[string]string{"LF_PG_DSN": dsn, "LF_TCP_ADDR": busy.Addr().String()}), &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "start resolver") {
		t.Fatalf("exit code = %d, stderr = %q; want 1 and start resolver", code, stderr.String())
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
			Msg  string `json:"msg"`
			Addr string `json:"addr"`
		}
		if json.Unmarshal([]byte(line), &rec) == nil && rec.Msg == "resolver started" {
			return rec.Addr
		}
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

func TestRunServesFromPostgresAndShutsDown(t *testing.T) {
	dsn, st, _ := testDB(t)
	ctx := context.Background()
	created, err := st.Create(ctx, link.Link{Code: "hello1", Target: "https://go.dev", OwnerID: "u1"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	logs := newLogWatcher()
	runCtx, cancel := context.WithCancel(t.Context())
	defer cancel()

	exit := make(chan int, 1)
	go func() {
		exit <- run(runCtx, nil, testEnv(t, map[string]string{"LF_PG_DSN": dsn, "LF_TCP_ADDR": freeAddr(t)}), logs)
	}()

	select {
	case <-logs.started:
	case code := <-exit:
		t.Fatalf("run returned %d before the resolver started; log:\n%s", code, logs.String())
	case <-time.After(10 * time.Second):
		t.Fatalf("the resolver did not start; log:\n%s", logs.String())
	}

	conn, err := net.DialTimeout("tcp", logs.startedAddr(t), 3*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	r := bufio.NewReader(conn)

	if got := ask(t, conn, r, "RESOLVE hello1"); got != "OK https://go.dev" {
		t.Errorf("first RESOLVE hello1 -> %q, want OK https://go.dev", got)
	}
	// With the row gone, only the cache can still answer.
	if err := st.Delete(ctx, created.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got := ask(t, conn, r, "RESOLVE hello1"); got != "OK https://go.dev" {
		t.Errorf("second RESOLVE hello1 -> %q, want OK https://go.dev from the cache", got)
	}
	if got := ask(t, conn, r, "RESOLVE nope99"); got != "ERR not_found" {
		t.Errorf("RESOLVE nope99 -> %q, want ERR not_found", got)
	}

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
	assertNoCredentials(t, out, dsn)
}
