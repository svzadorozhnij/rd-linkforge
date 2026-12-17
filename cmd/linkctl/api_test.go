package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/skskuzan/rd-linkforge/internal/auth"
	"github.com/skskuzan/rd-linkforge/internal/link"
	"github.com/skskuzan/rd-linkforge/internal/store"
	"github.com/skskuzan/rd-linkforge/internal/transport/rest"
)

// oneAccount is both the accounts and the verifier of the API: one user, one token.
type oneAccount struct{}

func (oneAccount) Register(context.Context, auth.Credentials) (auth.User, error) {
	return auth.User{}, auth.ErrEmailTaken
}

func (oneAccount) Login(_ context.Context, c auth.Credentials) (auth.Token, error) {
	if c.Email != "ann@example.com" || c.Password != "private-password" {
		return auth.Token{}, auth.ErrInvalidCredentials
	}
	return auth.Token{Value: "good-token"}, nil
}

func (oneAccount) Verify(_ context.Context, token string) (auth.Claims, error) {
	if token != "good-token" {
		return auth.Claims{}, auth.ErrInvalidToken
	}
	return auth.Claims{UserID: "ann"}, nil
}

func startAPI(t *testing.T) (string, *store.Store) {
	t.Helper()
	links := store.New()
	api := httptest.NewServer(rest.NewServer("", link.NewService(links), rest.WithAccounts(oneAccount{}), rest.WithVerifier(oneAccount{})).Handler())
	t.Cleanup(api.Close)
	return api.URL, links
}

func accountEnv(password string) map[string]string {
	return map[string]string{emailKey: "ann@example.com", passwordKey: password, "LF_LOG_LEVEL": "debug"}
}

func TestImportToAPI(t *testing.T) {
	api, links := startAPI(t)
	input := filepath.Join(t.TempDir(), "targets")
	writeTestFile(t, input, "# targets\nhttps://example.com/?token=private-token\nftp://private-host\nhttps://go.dev\n")

	code, stdout, stderr := callCLI(t, t.Context(), []string{"import", "-in", input, "-api", api + "/"}, accountEnv("private-password"))
	if code != 1 || stdout != "imported: 2\nskipped: 1\n" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	saved := links.All()
	if len(saved) != 2 || saved[0].OwnerID != "ann" {
		t.Errorf("the service holds %+v, want two links of ann", saved)
	}
	if !strings.Contains(stderr, "line=3") {
		t.Errorf("the log does not say which line was skipped: %q", stderr)
	}
	if strings.Contains(stderr, "private") || strings.Contains(stderr, "good-token") {
		t.Errorf("the log leaks a secret or a target: %q", stderr)
	}
}

func TestImportToAPIFailures(t *testing.T) {
	api, _ := startAPI(t)
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, "<html>")
	}))
	defer foreign.Close()
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/login") {
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "t"})
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failing.Close()
	input := filepath.Join(t.TempDir(), "targets")
	writeTestFile(t, input, "https://go.dev\n")

	for name, tc := range map[string]struct {
		api, input string
		env        map[string]string
		want       string
	}{
		"wrong password":  {api, input, accountEnv("private-wrong"), "401 unauthorized"},
		"no account":      {api, input, nil, passwordKey},
		"not an address":  {"localhost:8080", input, accountEnv("private-password"), "-api must be"},
		"no input file":   {api, input + "-missing", accountEnv("private-password"), "open targets"},
		"service is down": {"http://" + closedAddr(t), input, accountEnv("private-password"), "log in"},
		"not Linkforge":   {foreign.URL, input, accountEnv("private-password"), "502 unknown"},
		"failure midway":  {failing.URL, input, accountEnv("private-password"), "line 1"},
	} {
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := callCLI(t, t.Context(), []string{"import", "-in", tc.input, "-api", tc.api}, tc.env)
			if code != 1 || stdout != "" || !strings.Contains(stderr, tc.want) {
				t.Fatalf("code %d, stdout %q, stderr %q; want 1 and %q", code, stdout, stderr, tc.want)
			}
			if strings.Contains(stderr, "private-wrong") || strings.Contains(stderr, "private-password") {
				t.Errorf("stderr leaks the password: %q", stderr)
			}
		})
	}
}

func TestImportNeedsOneDestination(t *testing.T) {
	for _, args := range [][]string{
		{"import", "-in=f", "-db=f", "-api=http://localhost"},
		{"import", "-api=http://localhost"},
		{"import", "-in=f", "-api= "},
		{"ping", "extra"},
		{"ping", "-unknown"},
	} {
		if code, stdout, stderr := callCLI(t, t.Context(), args, nil); code != 2 || stdout != "" || stderr == "" {
			t.Errorf("%v: code %d, stdout %q, stderr %q; want a usage error", args, code, stdout, stderr)
		}
	}
}

func TestPing(t *testing.T) {
	code, stdout, stderr := callCLI(t, t.Context(), []string{"ping", "-addr", startResolver(t)}, nil)
	if code != 0 || !strings.HasPrefix(stdout, "PONG ") {
		t.Errorf("code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	code, stdout, stderr = callCLI(t, t.Context(), []string{"ping", "-addr", closedAddr(t)}, nil)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "connect to resolver") {
		t.Errorf("server down: code %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestImportWaitsForTheRateLimit(t *testing.T) {
	var creates atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/login") {
			_, _ = io.WriteString(w, `{"access_token":"t"}`)
			return
		}
		if creates.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = io.WriteString(w, `{"code":"abc123"}`)
	}))
	defer api.Close()
	input := filepath.Join(t.TempDir(), "targets")
	writeTestFile(t, input, "https://go.dev\n")

	code, stdout, stderr := callCLI(t, t.Context(), []string{"import", "-in", input, "-api", api.URL}, accountEnv("private-password"))
	if code != 0 || stdout != "imported: 1\nskipped: 0\n" || creates.Load() != 2 {
		t.Fatalf("code %d, %d attempts, stdout %q, stderr %q", code, creates.Load(), stdout, stderr)
	}
}
