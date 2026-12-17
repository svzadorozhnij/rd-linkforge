// Package rest is the public HTTP API of Linkforge: accounts, links, statistics and
// the redirect itself. It knows HTTP and JSON and nothing about storage.
package rest

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/skskuzan/rd-linkforge/internal/auth"
	"github.com/skskuzan/rd-linkforge/internal/click"
	"github.com/skskuzan/rd-linkforge/internal/link"
	"github.com/skskuzan/rd-linkforge/internal/transport"
)

const (
	// readHeaderTimeout stops a client that sends its headers slowly from holding a
	// connection forever.
	readHeaderTimeout = 5 * time.Second
	idleTimeout       = 60 * time.Second
	ipHashKeyBytes    = 32
)

// ErrStarted is returned by a second Start or by Start after Shutdown.
var ErrStarted = errors.New("rest: server was already started")

// Accounts is what the server needs to register and log users in. *auth.Service
// satisfies it.
type Accounts interface {
	Register(ctx context.Context, c auth.Credentials) (auth.User, error)
	Login(ctx context.Context, c auth.Credentials) (auth.Token, error)
}

// Metrics records the answered requests. It must be safe for concurrent use.
type Metrics interface {
	ObserveRequest(route string, status int, d time.Duration)
}

// Option configures a Server. A nil value of any option is ignored.
type Option func(*Server)

// WithVerifier sets what checks the access tokens. Without it no token is accepted.
func WithVerifier(v auth.Verifier) Option {
	return func(s *Server) {
		if v != nil {
			s.verifier = v
		}
	}
}

// WithAccounts adds the routes of registration and login. Without it they do not exist.
func WithAccounts(a Accounts) Option {
	return func(s *Server) {
		if a != nil {
			s.accounts = a
		}
	}
}

// WithReadiness sets the check that /readyz runs. Default: the server is always ready.
func WithReadiness(check func(ctx context.Context) error) Option {
	return func(s *Server) {
		if check != nil {
			s.ready = check
		}
	}
}

// WithIngester sets where the redirect hands the clicks. Default: click.NoopIngester.
func WithIngester(i click.Ingester) Option {
	return func(s *Server) {
		if i != nil {
			s.ingester = i
		}
	}
}

// WithAggregator sets where the statistics come from. Default: click.NoopAggregator.
func WithAggregator(a click.Aggregator) Option {
	return func(s *Server) {
		if a != nil {
			s.aggregator = a
		}
	}
}

// WithPublisher sets where the redirect announces the clicks and where /ws/live gets
// them from. Default: click.NoopPublisher, whose streams end at once.
func WithPublisher(p click.Publisher) Option {
	return func(s *Server) {
		if p != nil {
			s.publisher = p
		}
	}
}

// WithMetrics sets where the answered requests are recorded. Default: nowhere.
func WithMetrics(m Metrics) Option {
	return func(s *Server) {
		if m != nil {
			s.metrics = m
		}
	}
}

// WithRateLimits sets how many times a minute one client address may register or log in,
// and how many links one owner may create. Zero or less means no limit, the default.
// Redirects have no limit: they are cheap, and many visitors can share an address.
func WithRateLimits(authPerMinute, createPerMinute int) Option {
	return func(s *Server) {
		if authPerMinute > 0 {
			s.authLimit = &limiter{max: authPerMinute}
		}
		if createPerMinute > 0 {
			s.createLimit = &limiter{max: createPerMinute}
		}
	}
}

// WithIPHashKey sets the key of the hash of the client address. Default: a random key,
// so the hashes of two processes cannot be compared. An empty key is ignored.
func WithIPHashKey(key []byte) Option {
	return func(s *Server) {
		if len(key) > 0 {
			s.ipHashKey = slices.Clone(key)
		}
	}
}

// WithClock replaces the time source so that tests can control time. Default: time.Now.
func WithClock(now func() time.Time) Option {
	return func(s *Server) {
		if now != nil {
			s.now = now
		}
	}
}

// WithLogger sets the logger. Default: a logger that discards everything.
func WithLogger(l *slog.Logger) Option {
	return func(s *Server) {
		if l != nil {
			s.logger = l
		}
	}
}

// Server is the HTTP listener. It implements transport.Server. It is safe for
// concurrent use as long as everything it was given is.
type Server struct {
	addr        string
	links       link.Shortener
	verifier    auth.Verifier // nil refuses every token
	accounts    Accounts      // nil leaves the auth routes out
	ready       func(ctx context.Context) error
	ingester    click.Ingester
	aggregator  click.Aggregator
	publisher   click.Publisher
	metrics     Metrics // nil records nothing
	ipHashKey   []byte
	authLimit   *limiter // by client address; nil has no limit
	createLimit *limiter // by owner; nil has no limit
	now         func() time.Time
	logger      *slog.Logger

	mu     sync.Mutex // guards the fields below
	closed bool
	ln     net.Listener
	http   *http.Server  // nil before Start
	served chan struct{} // closed when the serving goroutine has ended

	// http.Server forgets a connection once it becomes a WebSocket, so the server
	// keeps track of the live streams itself.
	stopping chan struct{}  // closed by the first Shutdown; ends the live streams
	streams  sync.WaitGroup // Add only under mu and while closed is false
}

var _ transport.Server = (*Server)(nil)

// NewServer returns a server that will listen on addr and serve links.
func NewServer(addr string, links link.Shortener, opts ...Option) *Server {
	s := &Server{
		addr:       addr,
		links:      links,
		ready:      func(context.Context) error { return nil },
		ingester:   click.NoopIngester{},
		aggregator: click.NoopAggregator{},
		publisher:  click.NoopPublisher{},
		stopping:   make(chan struct{}),
		now:        time.Now,
		logger:     slog.New(slog.DiscardHandler),
	}
	for _, opt := range opts {
		opt(s)
	}
	if s.ipHashKey == nil {
		s.ipHashKey = make([]byte, ipHashKeyBytes)
		_, _ = rand.Read(s.ipHashKey) // never fails since Go 1.24
	}
	return s
}

// Start binds the address and returns once the port is bound; requests are served in
// the background. Cancelling ctx does not cancel them: only Shutdown ends the server,
// so that the requests in progress can finish.
func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.http != nil || s.closed {
		return ErrStarted
	}

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", s.addr)
	if err != nil {
		return fmt.Errorf("rest: listen on %s: %w", s.addr, err)
	}

	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		BaseContext:       func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
		// By default net/http prints to stderr by itself.
		ErrorLog: slog.NewLogLogger(s.logger.Handler(), slog.LevelError),
	}
	served := make(chan struct{})
	s.ln, s.http, s.served = ln, srv, served
	go func() {
		defer close(served)
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			s.logger.Error("rest: serve failed", "err", err)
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

// Shutdown stops accepting, says goodbye to the live streams and waits for the requests
// in progress. If ctx ends first, it closes the remaining connections and returns
// ctx.Err(). It may be called more than once, and without Start.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.stopping)
	}
	srv, served := s.http, s.served
	s.mu.Unlock()
	if srv == nil {
		return nil
	}

	err := srv.Shutdown(ctx)
	if err != nil && ctx.Err() != nil {
		_ = srv.Close() // the timeout is the error worth reporting
		err = ctx.Err()
	}
	<-served
	return errors.Join(err, s.waitStreams(ctx))
}
