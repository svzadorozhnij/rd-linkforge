package rest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/skskuzan/rd-linkforge/internal/auth"
	"github.com/skskuzan/rd-linkforge/internal/click"
	"github.com/skskuzan/rd-linkforge/internal/link"
	"github.com/skskuzan/rd-linkforge/internal/store"
)

// watchedHub tells when somebody has subscribed, so that a test does not publish too early.
type watchedHub struct {
	*click.Hub
	subscribed chan struct{}
}

func newWatchedHub() watchedHub {
	return watchedHub{click.NewHub(), make(chan struct{}, 8)}
}

func (h watchedHub) Subscribe(ctx context.Context, owner string) (<-chan click.Click, func()) {
	ch, stop := h.Hub.Subscribe(ctx, owner)
	h.subscribed <- struct{}{}
	return ch, stop
}

func (h watchedHub) wait(t *testing.T) {
	t.Helper()
	select {
	case <-h.subscribed:
	case <-time.After(5 * time.Second):
		t.Fatal("nobody subscribed")
	}
}

func liveCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func dialLive(t *testing.T, base string, opts *websocket.DialOptions) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.Dial(liveCtx(t), base+"/ws/live", opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

func withHeader(user string) *websocket.DialOptions {
	return &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer tok-" + user}}}
}

func TestLiveStreamShowsOnlyOwnClicks(t *testing.T) {
	hub, metrics := newWatchedHub(), &fakeMetrics{}
	e := newEnv(t, WithPublisher(hub), WithMetrics(metrics))
	e.create("u1", `{"target":"https://example.com","alias":"mine"}`)
	e.create("u2", `{"target":"https://example.com","alias":"other"}`)

	// A browser offers the token as a subprotocol, and comes from another origin.
	conn := dialLive(t, e.api.URL, &websocket.DialOptions{
		Subprotocols: []string{"linkforge", "bearer.tok-u1"},
		HTTPHeader:   http.Header{"Origin": {"http://ui.example"}},
	})
	if conn.Subprotocol() != "linkforge" {
		t.Errorf("subprotocol = %q: the token must not be echoed", conn.Subprotocol())
	}
	hub.wait(t)

	e.do("GET", "/other", "", "")
	e.do("GET", "/mine", "", "")
	_, data, err := conn.Read(liveCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got["code"] != "mine" || got["at"] != "2030-01-02T10:30:00Z" {
		t.Errorf("first message = %s, want the click on mine: the one on other belongs to u2", data)
	}
	if strings.Contains(string(data), "hash") {
		t.Errorf("the message tells about the address of the visitor: %s", data)
	}

	if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Errorf("Close = %v", err)
	}
	for _, route := range metrics.got() {
		if strings.Contains(route, "/ws/live") {
			t.Errorf("a live stream was recorded as a request: %s", route)
		}
	}
}

func TestLiveRefusals(t *testing.T) {
	e := newEnv(t, WithPublisher(click.NewHub()))
	e.do("GET", "/ws/live", "", "").wantError(t, 401, "unauthorized")
	e.do("GET", "/ws/live", "u1", "").wantError(t, 400, "validation_failed")

	_, resp, err := websocket.Dial(liveCtx(t), e.api.URL+"/ws/live", &websocket.DialOptions{Subprotocols: []string{"linkforge", "bearer.wrong"}})
	if err == nil || resp == nil || resp.StatusCode != 401 {
		t.Errorf("a wrong token = %v, %v; want 401", resp, err)
	}
}

func wantClosed(t *testing.T, conn *websocket.Conn, want websocket.StatusCode) {
	t.Helper()
	if _, _, err := conn.Read(liveCtx(t)); websocket.CloseStatus(err) != want {
		t.Errorf("the stream ended with %v, want status %v", err, want)
	}
}

// shortTokens accepts every token and lets it expire soon.
type shortTokens struct{}

func (shortTokens) Verify(context.Context, string) (auth.Claims, error) {
	return auth.Claims{UserID: "u1", ExpiresAt: epoch.Add(50 * time.Millisecond)}, nil
}

func TestLiveStreamEndsWithTheToken(t *testing.T) {
	e := newEnv(t, WithPublisher(click.NewHub()), WithVerifier(shortTokens{}))
	wantClosed(t, dialLive(t, e.api.URL, withHeader("u1")), websocket.StatusPolicyViolation)
}

func TestLiveStreamWithoutAPublisherEnds(t *testing.T) {
	wantClosed(t, dialLive(t, newEnv(t).api.URL, withHeader("u1")), websocket.StatusGoingAway)
}

func TestShutdownEndsTheLiveStreams(t *testing.T) {
	hub := newWatchedHub()
	s := NewServer("127.0.0.1:0", link.NewService(store.New()), WithVerifier(fakeVerifier{}), WithPublisher(hub))
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	conn := dialLive(t, "http://"+s.Addr(), withHeader("u1"))
	hub.wait(t)

	stopped := make(chan error, 1)
	go func() { stopped <- s.Shutdown(liveCtx(t)) }()
	wantClosed(t, conn, websocket.StatusGoingAway)
	if err := <-stopped; err != nil {
		t.Errorf("Shutdown = %v", err)
	}

	// Handler can outlive the listener, but it must not open new streams.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/ws/live", nil)
	req.Header.Set("Authorization", "Bearer tok-u1")
	req.Header.Set("Upgrade", "websocket")
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a stream after Shutdown = %d, want 503", rec.Code)
	}
}

type fakeMetrics struct {
	mu     sync.Mutex
	routes []string
}

func (f *fakeMetrics) ObserveRequest(route string, status int, _ time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes = append(f.routes, route+" "+http.StatusText(status))
}

func (f *fakeMetrics) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.routes...)
}

func TestRequestsAreRecordedByRoute(t *testing.T) {
	metrics := &fakeMetrics{}
	e := newEnv(t, WithMetrics(metrics))
	e.create("u1", `{"target":"https://example.com","alias":"mine"}`)
	e.do("GET", "/mine", "", "")
	e.do("GET", "/missing", "", "")
	e.do("GET", "/api/docs", "", "")
	e.do("GET", "/a/b/c", "", "")

	want := "POST /api/v1/links Created,GET /{code} Found,GET /{code} Not Found,GET /api/docs OK,/ Not Found"
	// The client may see an answer a moment before it is recorded.
	var got string
	for deadline := time.Now().Add(5 * time.Second); got != want && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		got = strings.Join(metrics.got(), ",")
	}
	if got != want {
		t.Errorf("recorded %s\nwant     %s", got, want)
	}
}

func TestSwaggerUI(t *testing.T) {
	e := newEnv(t)
	for path, contentType := range map[string]string{
		"/api/docs": "text/html", "/api/docs/swagger-ui.css": "text/css", "/api/docs/swagger-ui-bundle.js": "javascript",
	} {
		r := e.do("GET", path, "", "")
		if r.status != 200 || !strings.Contains(r.header.Get("Content-Type"), contentType) || r.body == "" {
			t.Errorf("%s = %d, Content-Type %q", path, r.status, r.header.Get("Content-Type"))
		}
	}
}
