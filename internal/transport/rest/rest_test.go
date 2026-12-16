package rest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skskuzan/rd-linkforge/internal/auth"
	"github.com/skskuzan/rd-linkforge/internal/click"
	"github.com/skskuzan/rd-linkforge/internal/link"
	"github.com/skskuzan/rd-linkforge/internal/store"
)

var epoch = time.Date(2030, 1, 2, 10, 30, 0, 0, time.UTC)

type fakeIngester struct {
	mu     sync.Mutex
	clicks []click.Click
	full   bool // answers like a pipeline whose queue is full
}

func (f *fakeIngester) Submit(c click.Click) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clicks = append(f.clicks, c)

	return !f.full
}

func (f *fakeIngester) got() []click.Click {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]click.Click(nil), f.clicks...)
}

// fakeStats records what it was asked and answers with fixed data.
type fakeStats struct {
	code    string
	window  click.Window
	gran    click.Granularity
	n       int
	buckets []click.Bucket
	totals  []click.Total
}

func (f *fakeStats) Series(_ context.Context, code string, w click.Window, g click.Granularity) ([]click.Bucket, error) {
	f.code, f.window, f.gran = code, w, g
	return f.buckets, nil
}

func (f *fakeStats) Top(_ context.Context, w click.Window, n int) ([]click.Total, error) {
	f.window, f.n = w, n
	return f.totals, nil
}

// fakeVerifier accepts the tokens "tok-<user>". "poisoned" returns claims together with an error.
type fakeVerifier struct{}

func (fakeVerifier) Verify(_ context.Context, token string) (auth.Claims, error) {
	if token == "poisoned" {
		return auth.Claims{UserID: "u1"}, auth.ErrInvalidToken
	}
	user, ok := strings.CutPrefix(token, "tok-")
	if !ok {
		return auth.Claims{}, auth.ErrInvalidToken
	}

	return auth.Claims{UserID: user}, nil // "tok-" alone is a token without a subject
}

// fakeAccounts knows one account: ann@example.com with the password "correct horse".
type fakeAccounts struct{}

func (fakeAccounts) Register(_ context.Context, c auth.Credentials) (auth.User, error) {
	switch c.Email {
	case "taken@example.com":
		return auth.User{}, fmt.Errorf("register: %w", auth.ErrEmailTaken)
	case "not-an-email":
		return auth.User{}, auth.ErrInvalidEmail
	case "boom@example.com":
		return auth.User{}, errors.New("pq: password authentication failed for user admin")
	}
	if len(c.Password) < 8 {
		return auth.User{}, auth.ErrInvalidPassword
	}

	return auth.User{ID: "user-1", Email: c.Email, PasswordHash: "must-never-be-sent", CreatedAt: epoch}, nil
}

func (fakeAccounts) Login(_ context.Context, c auth.Credentials) (auth.Token, error) {
	if c.Email == "ann@example.com" && c.Password == "correct horse" {
		return auth.Token{Value: "tok-ann", ExpiresAt: epoch.Add(15 * time.Minute)}, nil
	}

	return auth.Token{}, fmt.Errorf("login: %w", auth.ErrInvalidCredentials)
}

type env struct {
	t      *testing.T
	api    *httptest.Server
	clicks *fakeIngester
	stats  *fakeStats
	now    time.Time
}

// newEnv builds the API over the real service and the memory store of your project. The
// clock of the service and the clock of the server are the same variable.
func newEnv(t *testing.T, opts ...Option) *env {
	t.Helper()

	e := &env{t: t, clicks: &fakeIngester{}, stats: &fakeStats{}, now: epoch}
	clock := func() time.Time { return e.now }

	svc := link.NewService(store.New(), link.WithClock(clock))
	opts = append([]Option{
		WithIngester(e.clicks), WithAggregator(e.stats), WithClock(clock), WithIPHashKey([]byte("key-1")),
		WithVerifier(fakeVerifier{}), WithAccounts(fakeAccounts{}),
	}, opts...)
	e.api = httptest.NewServer(NewServer("127.0.0.1:0", svc, opts...).Handler())
	t.Cleanup(e.api.Close)

	return e
}

type reply struct {
	status int
	header http.Header
	body   string
}

// do sends a request. The user "u1" sends "Authorization: Bearer tok-u1", an empty user sends
// no Authorization header. Redirects are not followed.
func (e *env) do(method, path, user, body string) reply {
	e.t.Helper()

	req, err := http.NewRequest(method, e.api.URL+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	if user != "" {
		req.Header.Set("Authorization", "Bearer tok-"+user)
	}

	return e.send(req)
}

func (e *env) send(req *http.Request) reply {
	e.t.Helper()

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)

	return reply{resp.StatusCode, resp.Header, string(raw)}
}

func (r reply) json(t *testing.T) map[string]any {
	t.Helper()

	var out map[string]any
	if err := json.Unmarshal([]byte(r.body), &out); err != nil {
		t.Fatalf("the body is not a JSON object: %q (%v)", r.body, err)
	}

	return out
}

// wantError checks the status, the JSON content type and the error code of the answer.
func (r reply) wantError(t *testing.T, status int, code string) {
	t.Helper()

	if r.status != status {
		t.Errorf("status = %d, want %d; body: %s", r.status, status, r.body)
		return
	}
	if ct := r.header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	e, _ := r.json(t)["error"].(map[string]any)
	if msg, _ := e["message"].(string); e["code"] != code || msg == "" {
		t.Errorf("error = %v, want the code %q and a message; body: %s", e, code, r.body)
	}
}

func (e *env) create(user, body string) map[string]any {
	e.t.Helper()

	r := e.do("POST", "/api/v1/links", user, body)
	if r.status != http.StatusCreated {
		e.t.Fatalf("create %s: status %d, body %s", body, r.status, r.body)
	}

	return r.json(e.t)
}

func TestTokenRules(t *testing.T) {
	e := newEnv(t)
	ask := func(authorization string) reply {
		req, _ := http.NewRequest("GET", e.api.URL+"/api/v1/links", nil)
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}

		return e.send(req)
	}

	for name, header := range map[string]string{
		"no header": "", "another scheme": "Basic dTE6cGFzcw==", "no token": "Bearer", "empty token": "Bearer    ",
		"unknown token": "Bearer nope", "claims and an error": "Bearer poisoned", "no scheme": "tok-u1", "no subject": "Bearer tok-",
	} {
		t.Run(name, func(t *testing.T) { ask(header).wantError(t, 401, "unauthorized") })
	}
	for _, header := range []string{"Bearer tok-u1", "bearer tok-u1", "BEARER   tok-u1"} {
		if r := ask(header); r.status != 200 {
			t.Errorf("%q = %d, want 200 (the scheme is case-insensitive)", header, r.status)
		}
	}

	for _, tc := range []struct{ method, path string }{
		{"POST", "/api/v1/links"}, {"GET", "/api/v1/links/000001"}, {"DELETE", "/api/v1/links/000001"},
		{"GET", "/api/v1/links/000001/stats"}, {"GET", "/api/v1/stats/top"},
	} {
		e.do(tc.method, tc.path, "", "{}").wantError(t, 401, "unauthorized")
	}

	bare := httptest.NewServer(NewServer("127.0.0.1:0", link.NewService(store.New())).Handler())
	defer bare.Close()
	req, _ := http.NewRequest("GET", bare.URL+"/api/v1/links", nil)
	req.Header.Set("Authorization", "Bearer tok-u1")
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != 401 {
		t.Errorf("a server without a verifier must refuse every token: %v, %v", resp, err)
	}
}

func TestAccounts(t *testing.T) {
	e := newEnv(t)
	const good = `{"email":"ann@example.com","password":"correct horse"}`

	r := e.do("POST", "/api/v1/auth/register", "", good)
	if body := r.json(t); r.status != 201 || body["id"] != "user-1" || body["email"] != "ann@example.com" || body["created_at"] != "2030-01-02T10:30:00Z" {
		t.Errorf("register = %d %s", r.status, r.body)
	}
	if strings.Contains(r.body, "hash") || strings.Contains(r.body, "must-never-be-sent") || strings.Contains(r.body, "password") {
		t.Errorf("the answer shows the password or its hash: %s", r.body)
	}
	for name, body := range map[string]string{
		"empty body": ``, "unknown field": `{"email":"a@example.com","password":"correct horse","admin":true}`,
		"two objects": good + `{}`, "invalid email": `{"email":"not-an-email","password":"correct horse"}`,
		"short password": `{"email":"a@example.com","password":"short"}`,
	} {
		t.Run(name, func(t *testing.T) {
			e.do("POST", "/api/v1/auth/register", "", body).wantError(t, 400, "validation_failed")
		})
	}
	e.do("POST", "/api/v1/auth/register", "", `{"email":"taken@example.com","password":"correct horse"}`).wantError(t, 409, "email_taken")
	boom := e.do("POST", "/api/v1/auth/register", "", `{"email":"boom@example.com","password":"correct horse"}`)
	boom.wantError(t, 500, "internal")
	if strings.Contains(boom.body, "admin") {
		t.Errorf("the text of an internal error reached the client: %s", boom.body)
	}

	r = e.do("POST", "/api/v1/auth/login", "", good)
	if body := r.json(t); r.status != 200 || body["access_token"] != "tok-ann" || body["expires_in"] != float64(900) {
		t.Errorf("login = %d %s, want the token and expires_in 900 (seconds)", r.status, r.body)
	}
	e.do("POST", "/api/v1/auth/login", "", `{"email":"ann@example.com","password":"wrong horse"}`).wantError(t, 401, "unauthorized")
	e.do("POST", "/api/v1/auth/login", "", `{"email":"nobody@example.com","password":"correct horse"}`).wantError(t, 401, "unauthorized")
	e.do("POST", "/api/v1/auth/login", "", `{"email":"ann@example.com"`).wantError(t, 400, "validation_failed")

	bare := httptest.NewServer(NewServer("127.0.0.1:0", link.NewService(store.New())).Handler())
	defer bare.Close()
	if resp, err := http.Post(bare.URL+"/api/v1/auth/login", "application/json", strings.NewReader(`{}`)); err != nil || resp.StatusCode != 404 {
		t.Errorf("without WithAccounts the route must not exist: %v, %v", resp, err)
	}
}

func TestHealthAndReadiness(t *testing.T) {
	e := newEnv(t)
	if r := e.do("GET", "/healthz", "", ""); r.status != 200 || r.json(t)["status"] != "ok" {
		t.Errorf("healthz = %d %s", r.status, r.body)
	}
	if r := e.do("GET", "/readyz", "", ""); r.status != 200 || r.json(t)["status"] != "ready" {
		t.Errorf("default readyz = %d %s, want 200 ready", r.status, r.body)
	}

	var sawDeadline bool
	failing := true
	e = newEnv(t, WithReadiness(func(ctx context.Context) error {
		_, sawDeadline = ctx.Deadline()
		if failing {
			return errors.New("postgres: password authentication failed")
		}

		return nil
	}))
	r := e.do("GET", "/readyz", "", "")
	if r.status != 503 || r.json(t)["status"] != "unavailable" || strings.Contains(r.body, "password") {
		t.Errorf("failing check = %d %s, want 503 unavailable without the text of the error", r.status, r.body)
	}
	if !sawDeadline {
		t.Error("the check got a context without a deadline: a stuck database must not hold /readyz forever")
	}
	failing = false
	if r := e.do("GET", "/readyz", "", ""); r.status != 200 {
		t.Errorf("recovered check = %d, want 200", r.status)
	}
}

func TestCreateGetDeleteAndOwners(t *testing.T) {
	e := newEnv(t)

	created := e.create("u1", `{"target":"https://example.com/page"}`)
	if created["code"] != "000001" || created["target"] != "https://example.com/page" || created["owner_id"] != "u1" || created["created_at"] != "2030-01-02T10:30:00Z" {
		t.Errorf("created = %v", created)
	}
	if _, has := created["expires_at"]; has {
		t.Errorf("a link that never expires must not have expires_at: %v", created)
	}
	r := e.do("POST", "/api/v1/links", "u1", `{"target":"https://example.com/2","alias":"my-link","expires_at":"2031-05-06T07:08:09Z"}`)
	if r.status != 201 || r.header.Get("Location") != "/api/v1/links/my-link" || r.json(t)["expires_at"] != "2031-05-06T07:08:09Z" {
		t.Errorf("with alias = %d, Location %q; body %s", r.status, r.header.Get("Location"), r.body)
	}
	if got := e.do("GET", "/api/v1/links/000001", "u1", ""); got.status != 200 || got.json(t)["target"] != "https://example.com/page" {
		t.Errorf("get = %d %s", got.status, got.body)
	}

	for _, path := range []string{"/api/v1/links/000001", "/api/v1/links/000001/stats"} {
		e.do("GET", path, "u2", "").wantError(t, 403, "forbidden")
	}
	e.do("DELETE", "/api/v1/links/000001", "u2", "").wantError(t, 403, "forbidden")
	for _, path := range []string{"/api/v1/links/nope", "/api/v1/links/nope/stats"} {
		e.do("GET", path, "u1", "").wantError(t, 404, "not_found")
	}

	if r := e.do("DELETE", "/api/v1/links/000001", "u1", ""); r.status != 204 || r.body != "" {
		t.Errorf("delete = %d %q, want 204 and no body", r.status, r.body)
	}
	e.do("DELETE", "/api/v1/links/000001", "u1", "").wantError(t, 404, "not_found")
	e.do("GET", "/000001", "", "").wantError(t, 404, "not_found")
}

func TestCreateValidation(t *testing.T) {
	e := newEnv(t)
	e.create("u1", `{"target":"https://example.com","alias":"taken"}`)

	for name, body := range map[string]string{
		"empty body": ``, "not JSON": `target=https://example.com`, "an array": `[]`,
		"unknown field": `{"target":"https://example.com","color":"red"}`, "target is a number": `{"target":5}`,
		"two objects": `{"target":"https://example.com"}{"target":"https://example.org"}`, "missing target": `{}`,
		"ftp target": `{"target":"ftp://example.com"}`, "no host": `{"target":"https://"}`,
		"bad alias": `{"target":"https://example.com","alias":"a b"}`, "reserved alias": `{"target":"https://example.com","alias":"api"}`,
		"expiry in the past":   `{"target":"https://example.com","expires_at":"2001-01-01T00:00:00Z"}`,
		"expiry is not a time": `{"target":"https://example.com","expires_at":"tomorrow"}`,
		"body over 1 MiB":      `{"target":"https://example.com/` + strings.Repeat("a", 2<<20) + `"}`,
	} {
		t.Run(name, func(t *testing.T) { e.do("POST", "/api/v1/links", "u1", body).wantError(t, 400, "validation_failed") })
	}
	e.do("POST", "/api/v1/links", "u2", `{"target":"https://example.com","alias":"taken"}`).wantError(t, 409, "alias_taken")
}

func TestListLinksInPages(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 5; i++ {
		e.create("u1", fmt.Sprintf(`{"target":"https://example.com/%d"}`, i))
	}
	e.create("u2", `{"target":"https://example.org"}`)

	var codes []string
	var requests int
	path := "/api/v1/links?limit=2"
	for ; requests < 10; requests++ {
		r := e.do("GET", path, "u1", "")
		if r.status != 200 {
			t.Fatalf("list = %d %s", r.status, r.body)
		}
		body := r.json(t)
		for _, item := range body["items"].([]any) {
			l := item.(map[string]any)
			if l["owner_id"] != "u1" {
				t.Errorf("a link of %v in the list of u1", l["owner_id"])
			}
			codes = append(codes, l["code"].(string))
		}
		next, _ := body["next_cursor"].(string)
		if next == "" {
			break
		}
		path = "/api/v1/links?limit=2&cursor=" + next
	}
	if strings.Join(codes, " ") != "000001 000002 000003 000004 000005" || requests != 2 {
		t.Errorf("the walk gave %v after %d requests, want the five links in order after 3 requests (the last page has one link and no next_cursor)", codes, requests+1)
	}

	empty := e.do("GET", "/api/v1/links", "nobody", "")
	if items, ok := empty.json(t)["items"].([]any); !ok || len(items) != 0 || empty.json(t)["next_cursor"] != nil {
		t.Errorf("a user without links: %d %s, want an empty array (not null) and no next_cursor", empty.status, empty.body)
	}
	e.do("GET", "/api/v1/links?limit=abc", "u1", "").wantError(t, 400, "validation_failed")
	e.do("GET", "/api/v1/links?cursor=!!", "u1", "").wantError(t, 400, "validation_failed")
}

func TestRedirectAndClicks(t *testing.T) {
	e := newEnv(t)
	e.create("u1", `{"target":"https://example.com/page?a=1"}`)
	e.create("u1", `{"target":"https://example.com/soon","alias":"soon","expires_at":"2030-01-02T11:00:00Z"}`)

	req, _ := http.NewRequest("GET", e.api.URL+"/000001", nil)
	req.Header.Set("Referer", "https://ref.example")
	req.Header.Set("User-Agent", "probe/1.0")
	r := e.send(req)
	if r.status != 302 || r.header.Get("Location") != "https://example.com/page?a=1" || r.header.Get("Cache-Control") != "private, max-age=0" {
		t.Fatalf("= %d, Location %q, Cache-Control %q", r.status, r.header.Get("Location"), r.header.Get("Cache-Control"))
	}

	got := e.clicks.got()
	if len(got) != 1 {
		t.Fatalf("%d clicks submitted, want 1", len(got))
	}
	c := got[0]
	if c.Code != "000001" || !c.At.Equal(epoch) || c.Referer != "https://ref.example" || c.UserAgent != "probe/1.0" {
		t.Errorf("click = %+v", c)
	}
	if c.IPHash == "" || strings.Contains(c.IPHash, "127.0.0.1") {
		t.Errorf("IPHash = %q: the client address must be hashed", c.IPHash)
	}

	e.do("GET", "/000001", "", "")
	if again := e.clicks.got(); len(again) != 2 || again[1].IPHash != c.IPHash {
		t.Errorf("the same client must give the same hash: %+v", again)
	}
	other := newEnv(t, WithIPHashKey([]byte("key-2")))
	other.create("u1", `{"target":"https://example.com"}`)
	other.do("GET", "/000001", "", "")
	if other.clicks.got()[0].IPHash == c.IPHash {
		t.Error("the hash does not depend on the key")
	}

	e.do("GET", "/missing", "", "").wantError(t, 404, "not_found")
	e.now = epoch.Add(time.Hour)
	e.do("GET", "/soon", "", "").wantError(t, 410, "expired")
	if len(e.clicks.got()) != 2 {
		t.Error("a click was counted for an unknown or an expired link")
	}

	e.clicks.full = true
	if r := e.do("GET", "/000001", "", ""); r.status != 302 {
		t.Errorf("status = %d, want 302 even when the click was dropped", r.status)
	}
}

func TestStatistics(t *testing.T) {
	e := newEnv(t)
	e.create("u1", `{"target":"https://example.com"}`)
	e.stats.buckets = []click.Bucket{{Start: epoch.Truncate(time.Hour), Clicks: 3}, {Start: epoch.Add(time.Hour).Truncate(time.Hour), Clicks: 5}}

	r := e.do("GET", "/api/v1/links/000001/stats?from=2030-01-01T00:00:00Z&to=2030-01-03T00:00:00Z&granularity=day", "u1", "")
	body := r.json(t)
	buckets, _ := body["buckets"].([]any)
	if r.status != 200 || body["code"] != "000001" || body["granularity"] != "day" || len(buckets) != 2 ||
		buckets[0].(map[string]any)["start"] != "2030-01-02T10:00:00Z" || buckets[0].(map[string]any)["clicks"] != float64(3) {
		t.Errorf("series = %d %s", r.status, r.body)
	}
	from, to := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2030, 1, 3, 0, 0, 0, 0, time.UTC)
	if e.stats.code != "000001" || !e.stats.window.From.Equal(from) || !e.stats.window.To.Equal(to) || e.stats.gran != click.GranularityDay {
		t.Errorf("the aggregator got %q %+v %q", e.stats.code, e.stats.window, e.stats.gran)
	}

	e.stats.buckets = nil
	r = e.do("GET", "/api/v1/links/000001/stats", "u1", "")
	if b, ok := r.json(t)["buckets"].([]any); !ok || len(b) != 0 {
		t.Errorf("no clicks must give an empty array, not null: %s", r.body)
	}
	if e.stats.gran != click.GranularityHour || !e.stats.window.To.Equal(epoch) || !e.stats.window.From.Equal(epoch.Add(-24*time.Hour)) {
		t.Errorf("defaults: %q %+v, want hour and the 24 hours before now", e.stats.gran, e.stats.window)
	}
	for _, q := range []string{"granularity=week", "from=yesterday", "to=tomorrow", "from=2030-01-03T00:00:00Z&to=2030-01-02T00:00:00Z", "from=2030-01-02T00:00:00Z&to=2030-01-02T00:00:00Z"} {
		e.do("GET", "/api/v1/links/000001/stats?"+q, "u1", "").wantError(t, 400, "validation_failed")
	}

	e.stats.totals = []click.Total{{Code: "a", Clicks: 9}, {Code: "b", Clicks: 4}}
	r = e.do("GET", "/api/v1/stats/top", "u1", "")
	items, _ := r.json(t)["items"].([]any)
	if r.status != 200 || len(items) != 2 || items[0].(map[string]any)["code"] != "a" || items[1].(map[string]any)["clicks"] != float64(4) {
		t.Errorf("top = %d %s", r.status, r.body)
	}
	if e.stats.n != 10 || !e.stats.window.To.Equal(epoch) || !e.stats.window.From.Equal(epoch.Add(-24*time.Hour)) {
		t.Errorf("top defaults: n=%d window %+v", e.stats.n, e.stats.window)
	}
	e.do("GET", "/api/v1/stats/top?n=3&from=2030-01-01T00:00:00Z&to=2030-01-02T00:00:00Z", "u1", "")
	if e.stats.n != 3 || !e.stats.window.From.Equal(from) {
		t.Errorf("n=%d window %+v", e.stats.n, e.stats.window)
	}
	e.stats.totals = nil
	if items, ok := e.do("GET", "/api/v1/stats/top", "u1", "").json(t)["items"].([]any); !ok || len(items) != 0 {
		t.Error("no data must give an empty array, not null")
	}
	for _, q := range []string{"n=0", "n=-1", "n=101", "n=abc", "from=bad", "from=2030-01-03T00:00:00Z&to=2030-01-02T00:00:00Z"} {
		e.do("GET", "/api/v1/stats/top?"+q, "u1", "").wantError(t, 400, "validation_failed")
	}
}

// brokenLinks fails every Shorten with an error that must not reach the client.
type brokenLinks struct{ link.Shortener }

func (brokenLinks) Shorten(context.Context, link.ShortenRequest) (link.Link, error) {
	return link.Link{}, errors.New("pq: password authentication failed for user admin")
}

func TestDocumentUnknownRoutesAndHiddenErrors(t *testing.T) {
	e := newEnv(t)

	r := e.do("GET", "/openapi.yaml", "", "")
	if r.status != 200 || !strings.Contains(r.header.Get("Content-Type"), "yaml") {
		t.Fatalf("openapi = %d, Content-Type %q", r.status, r.header.Get("Content-Type"))
	}
	for _, want := range []string{"openapi: 3", "/{code}:", "/api/v1/links:", "/api/v1/links/{code}:", "/api/v1/links/{code}/stats:",
		"/api/v1/stats/top:", "/api/v1/auth/register:", "/api/v1/auth/login:", "/readyz:", "bearer", "email_taken"} {
		if !strings.Contains(r.body, want) {
			t.Errorf("the document does not contain %q", want)
		}
	}

	e.do("GET", "/a/b/c", "", "").wantError(t, 404, "not_found")
	e.do("PUT", "/api/v1/links", "u1", "").wantError(t, 404, "not_found")

	api := httptest.NewServer(NewServer("127.0.0.1:0", brokenLinks{link.NewService(store.New())}, WithVerifier(fakeVerifier{})).Handler())
	defer api.Close()
	req, _ := http.NewRequest("POST", api.URL+"/api/v1/links", strings.NewReader(`{"target":"https://example.com"}`))
	req.Header.Set("Authorization", "Bearer tok-u1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	broken := reply{resp.StatusCode, resp.Header, string(raw)}
	broken.wantError(t, 500, "internal")
	if strings.Contains(broken.body, "password") {
		t.Errorf("the text of an internal error reached the client: %s", broken.body)
	}
}

func TestServerLifecycle(t *testing.T) {
	s := NewServer("127.0.0.1:0", link.NewService(store.New()))
	if s.Addr() != "127.0.0.1:0" {
		t.Errorf("Addr before Start = %q", s.Addr())
	}
	if err := NewServer("127.0.0.1:0", nil).Shutdown(context.Background()); err != nil {
		t.Errorf("Shutdown without Start = %v, want nil", err)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); !errors.Is(err, ErrStarted) {
		t.Errorf("second Start = %v, want ErrStarted", err)
	}
	if err := NewServer(s.Addr(), nil).Start(context.Background()); err == nil {
		t.Error("Start on a busy port returned nil")
	}
	if resp, err := http.Get("http://" + s.Addr() + "/healthz"); err != nil || resp.StatusCode != 200 {
		t.Errorf("healthz = %v, %v", resp, err)
	}

	addr := s.Addr()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if err := s.Shutdown(ctx); err != nil {
		t.Errorf("second Shutdown: %v", err)
	}
	if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		conn.Close()
		t.Error("the port still accepts connections after Shutdown")
	}
	if err := s.Start(context.Background()); !errors.Is(err, ErrStarted) {
		t.Errorf("Start after Shutdown = %v, want ErrStarted", err)
	}
}

// slowLinks blocks Resolve until release is closed.
type slowLinks struct {
	link.Shortener
	entered chan struct{}
	release chan struct{}
}

func (s slowLinks) Resolve(ctx context.Context, code string) (link.Link, error) {
	s.entered <- struct{}{}
	select {
	case <-s.release:
	case <-ctx.Done():
	}

	return link.Link{Code: code, Target: "https://example.com"}, nil
}

func startSlow(t *testing.T) (*Server, slowLinks) {
	t.Helper()

	slow := slowLinks{Shortener: link.NewService(store.New()), entered: make(chan struct{}, 1), release: make(chan struct{})}
	s := NewServer("127.0.0.1:0", slow)
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}

	return s, slow
}

func TestShutdownWaitsForTheRequestInProgress(t *testing.T) {
	s, slow := startSlow(t)
	got := make(chan int, 1)
	go func() {
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := client.Get("http://" + s.Addr() + "/abc")
		if err != nil {
			got <- -1
			return
		}
		resp.Body.Close()
		got <- resp.StatusCode
	}()
	<-slow.entered

	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		done <- s.Shutdown(ctx)
	}()
	select {
	case err := <-done:
		t.Fatalf("Shutdown returned (%v) while a request was running", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(slow.release)
	if code := <-got; code != 302 {
		t.Errorf("the request in progress got %d, want 302", code)
	}
	if err := <-done; err != nil {
		t.Errorf("Shutdown: %v", err)
	}
}

func TestShutdownTimeoutClosesTheConnections(t *testing.T) {
	s, slow := startSlow(t)
	defer close(slow.release)

	clientErr := make(chan error, 1)
	go func() {
		resp, err := http.Get("http://" + s.Addr() + "/abc")
		if err == nil {
			resp.Body.Close()
		}
		clientErr <- err
	}()
	<-slow.entered

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := s.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Shutdown = %v, want context.DeadlineExceeded", err)
	}
	select {
	case err := <-clientErr:
		if err == nil {
			t.Error("the request got an answer although its handler was stuck")
		}
	case <-time.After(3 * time.Second):
		t.Error("the connection of the stuck request was not closed after the timeout of Shutdown")
	}
}
