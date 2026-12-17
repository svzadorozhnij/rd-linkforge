package admin

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

func newTestServer(addr string) *Server {
	metrics := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "some_metric 1") })
	return NewServer(addr, metrics, slog.New(slog.DiscardHandler))
}

func TestServerServesMetricsAndProfiles(t *testing.T) {
	s := newTestServer("127.0.0.1:0")
	if s.Addr() != "127.0.0.1:0" {
		t.Errorf("Addr before Start = %q", s.Addr())
	}
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Shutdown(context.Background()) }()
	if err := s.Start(t.Context()); !errors.Is(err, ErrStarted) {
		t.Errorf("second Start = %v", err)
	}
	if err := newTestServer(s.Addr()).Start(t.Context()); err == nil {
		t.Error("Start on a busy port returned nil")
	}

	for path, want := range map[string]string{"/metrics": "some_metric", "/debug/pprof/": "goroutine", "/debug/pprof/heap?debug=1": "heap profile"} {
		resp, err := http.Get("http://" + s.Addr() + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(string(body), want) {
			t.Errorf("%s = %d without %q", path, resp.StatusCode, want)
		}
	}
}

func TestShutdownDoesNotWaitForAProfile(t *testing.T) {
	s := newTestServer("127.0.0.1:0")
	if err := s.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		if resp, err := http.Get("http://" + s.Addr() + "/debug/pprof/trace?seconds=30"); err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	time.Sleep(200 * time.Millisecond) // let the request arrive

	start := time.Now()
	for range 2 {
		if err := s.Shutdown(context.Background()); err != nil {
			t.Errorf("Shutdown = %v", err)
		}
	}
	<-ended
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("Shutdown took %v", took)
	}
	if err := s.Start(t.Context()); !errors.Is(err, ErrStarted) {
		t.Errorf("Start after Shutdown = %v", err)
	}
	if err := newTestServer("127.0.0.1:0").Shutdown(context.Background()); err != nil {
		t.Errorf("Shutdown without Start = %v", err)
	}
}
