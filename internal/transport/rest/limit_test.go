package rest

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRateLimits(t *testing.T) {
	e := newEnv(t, WithRateLimits(2, 1))
	const wrong = `{"email":"ann@example.com","password":"wrong horse"}`
	e.do("POST", "/api/v1/auth/login", "", wrong).wantError(t, 401, "unauthorized")
	e.do("POST", "/api/v1/auth/register", "", wrong)
	r := e.do("POST", "/api/v1/auth/login", "", wrong)
	r.wantError(t, 429, "rate_limited")
	if got := r.header.Get("Retry-After"); got != "60" {
		t.Errorf("Retry-After = %q, want 60", got)
	}

	const body = `{"target":"https://example.com"}`
	e.create("u1", body)
	e.do("POST", "/api/v1/links", "u1", body).wantError(t, 429, "rate_limited")
	e.create("u2", body) // every owner has a limit of their own

	e.now = e.now.Add(time.Minute)
	e.create("u1", body)
	e.do("POST", "/api/v1/auth/login", "", wrong).wantError(t, 401, "unauthorized")
}

func TestClientKey(t *testing.T) {
	for addr, want := range map[string]string{
		"192.0.2.1:1234":          "192.0.2.1",
		"[::ffff:192.0.2.1]:1234": "192.0.2.1",
		"[2001:db8::1]:1":         "2001:db8::/64",
		"[2001:db8::2:3]:99":      "2001:db8::/64",
		"not an address":          "not an address",
	} {
		if got := clientKey(addr); got != want {
			t.Errorf("clientKey(%q) = %q, want %q", addr, got, want)
		}
	}
}

func TestInternalTargetIsRefused(t *testing.T) {
	newEnv(t).do("POST", "/api/v1/links", "u1", `{"target":"http://127.0.0.1:6060/metrics"}`).wantError(t, 400, "validation_failed")
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestRequestsAreLogged(t *testing.T) {
	logs := &syncBuffer{}
	e := newEnv(t, WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
	r := e.do("GET", "/missing?token=very-secret", "u1", "")

	// The client may see the answer a moment before it is logged.
	for deadline := time.Now().Add(5 * time.Second); logs.String() == "" && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(logs.String()), &got); err != nil {
		t.Fatalf("the log is not one JSON line: %q", logs.String())
	}
	if got["request_id"] == "" || got["request_id"] != r.header.Get("X-Request-ID") {
		t.Errorf("logged request_id %v, the client got %q", got["request_id"], r.header.Get("X-Request-ID"))
	}
	if got["method"] != "GET" || got["path"] != "/missing" || got["status"] != 404.0 {
		t.Errorf("logged %v", got)
	}
	if strings.Contains(logs.String(), "very-secret") || strings.Contains(logs.String(), "tok-u1") {
		t.Errorf("the log leaks a credential: %s", logs.String())
	}
}
