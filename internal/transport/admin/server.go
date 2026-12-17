// Package admin is the listener of the operators: metrics and profiles. It has no
// authentication, so its address must not be public.
package admin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"sync"
	"time"

	"github.com/skskuzan/rd-linkforge/internal/transport"
)

const readHeaderTimeout = 5 * time.Second

// ErrStarted is returned by a second Start or by Start after Shutdown.
var ErrStarted = errors.New("admin: server was already started")

// Server serves /metrics and /debug/pprof/. It implements transport.Server and is safe
// for concurrent use.
type Server struct {
	addr   string
	http   *http.Server
	logger *slog.Logger

	mu     sync.Mutex // guards the fields below
	closed bool
	ln     net.Listener  // nil before Start
	served chan struct{} // closed when the serving goroutine has ended
}

var _ transport.Server = (*Server)(nil)

// NewServer returns a server that will listen on addr and serve metrics at /metrics.
func NewServer(addr string, metrics http.Handler, logger *slog.Logger) *Server {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", metrics)
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return &Server{
		addr:   addr,
		logger: logger,
		http: &http.Server{
			Handler:           mux,
			ReadHeaderTimeout: readHeaderTimeout,
			ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
		},
	}
}

// Start binds the address and returns once the port is bound.
func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln != nil || s.closed {
		return ErrStarted
	}

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", s.addr)
	if err != nil {
		return fmt.Errorf("admin: listen on %s: %w", s.addr, err)
	}
	served := make(chan struct{})
	s.ln, s.served = ln, served
	go func() {
		defer close(served)
		if err := s.http.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			s.logger.Error("admin: serve failed", "err", err)
		}
	}()
	return nil
}

// Addr returns the configured address before Start and the bound address after.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln != nil {
		return s.ln.Addr().String()
	}
	return s.addr
}

// Shutdown closes the connections at once, without waiting for ctx: a 30-second profile in
// progress must not use up the time that the service needs to save its clicks. It may be
// called more than once, and without Start.
func (s *Server) Shutdown(context.Context) error {
	s.mu.Lock()
	s.closed = true
	served := s.served
	s.mu.Unlock()
	if served == nil {
		return nil
	}
	err := s.http.Close()
	<-served
	return err
}
