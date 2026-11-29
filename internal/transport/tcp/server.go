// Package tcp is the line-based TCP resolver: other services keep one
// connection open and ask "where does this code lead?" many times over it.
//
// Protocol (one request line, one answer line, except QUIT):
//
//	PING            -> PONG
//	RESOLVE <code>  -> OK <target> | ERR not_found | ERR internal
//	QUIT            -> the server closes the connection
//	anything else   -> ERR bad_request
//	line > 4096 B   -> ERR line_too_long, then the connection is closed
package tcp

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/skskuzan/rd-linkforge/internal/link"
	"github.com/skskuzan/rd-linkforge/internal/transport"
)

const (
	// maxLineBytes is the longest accepted request line, newline included.
	maxLineBytes       = 4096
	defaultIdleTimeout = 60 * time.Second
	keepAlivePeriod    = 30 * time.Second
)

// ErrStarted is returned by a second Start or by Start after Shutdown.
var ErrStarted = errors.New("tcp: server was already started")

// Resolver is what the server needs from the application.
// *link.Service satisfies it without an adapter.
type Resolver interface {
	Resolve(ctx context.Context, code string) (link.Link, error)
}

// Option configures a Server.
type Option func(*Server)

// WithIdleTimeout sets how long a connection may stay silent. Default 60 seconds.
// A value that is not positive is ignored.
func WithIdleTimeout(d time.Duration) Option {
	return func(s *Server) {
		if d > 0 {
			s.idleTimeout = d
		}
	}
}

// WithLogger sets the logger of the server. Default: a logger that discards everything.
// A nil logger is ignored.
func WithLogger(l *slog.Logger) Option {
	return func(s *Server) {
		if l != nil {
			s.logger = l
		}
	}
}

// Server is the TCP resolver listener. It implements transport.Server.
type Server struct {
	addr        string
	resolver    Resolver
	idleTimeout time.Duration
	logger      *slog.Logger

	// mu guards every field below. A connection sets its idle deadline only
	// under mu and only while closed is false, and Shutdown sets closed and
	// wakes the connections under mu, so no connection can go back to sleep
	// after Shutdown has woken it.
	mu      sync.Mutex
	started bool
	closed  bool
	ln      net.Listener
	conns   map[net.Conn]struct{}
	ctx     context.Context // parent of every Resolve call
	cancel  context.CancelFunc

	wg sync.WaitGroup // the accept loop and one per connection
}

var _ transport.Server = (*Server)(nil)

// NewServer returns a server that will listen on addr and answer with r.
func NewServer(addr string, r Resolver, opts ...Option) *Server {
	s := &Server{
		addr:        addr,
		resolver:    r,
		idleTimeout: defaultIdleTimeout,
		logger:      slog.New(slog.DiscardHandler),
		conns:       make(map[net.Conn]struct{}),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Start binds the address and returns once the port is bound; connections are
// accepted in the background. ctx is the parent context of every Resolve call.
func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.closed {
		return ErrStarted
	}

	lc := net.ListenConfig{KeepAlive: keepAlivePeriod}
	ln, err := lc.Listen(ctx, "tcp", s.addr)
	if err != nil {
		return fmt.Errorf("tcp: listen on %s: %w", s.addr, err)
	}

	s.started = true
	s.ln = ln
	s.ctx, s.cancel = context.WithCancel(ctx)
	s.wg.Add(1)
	go s.acceptLoop(ln)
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

// Shutdown stops accepting, wakes every idle connection, lets a command in
// progress finish and waits for every goroutine of the server. If ctx ends
// first, it closes all connections, cancels the context of Resolve calls and
// returns ctx.Err(). It may be called more than once, and without Start.
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	if !s.started {
		s.mu.Unlock()
		return nil
	}
	_ = s.ln.Close() // a second close only returns an error we do not need
	now := time.Now()
	for conn := range s.conns {
		_ = conn.SetReadDeadline(now)
	}
	s.mu.Unlock()

	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		s.cancel()
		return nil
	case <-ctx.Done():
		s.mu.Lock()
		for conn := range s.conns {
			_ = conn.Close()
		}
		s.mu.Unlock()
		s.cancel()
		return ctx.Err()
	}
}

func (s *Server) acceptLoop(ln net.Listener) {
	defer s.wg.Done()
	for {
		conn, err := ln.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if !closed {
				s.logger.Error("tcp: accept failed", "err", err)
			}
			return
		}

		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = conn.Close()
			return
		}
		s.conns[conn] = struct{}{}
		s.wg.Add(1)
		s.mu.Unlock()

		go s.serve(conn)
	}
}

func (s *Server) serve(conn net.Conn) {
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
		_ = conn.Close()
	}()

	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 0, maxLineBytes), maxLineBytes)

	for {
		if !s.armIdleDeadline(conn) {
			return // Shutdown has begun
		}
		if !sc.Scan() {
			if errors.Is(sc.Err(), bufio.ErrTooLong) {
				s.reply(conn, "ERR line_too_long")
			}
			return // end of input, idle timeout, wake-up by Shutdown or a read error
		}
		answer, quit := s.handle(sc.Text())
		if quit {
			return
		}
		if !s.reply(conn, answer) {
			return
		}
	}
}

// armIdleDeadline sets the idle read deadline unless Shutdown has begun.
func (s *Server) armIdleDeadline(conn net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	_ = conn.SetReadDeadline(time.Now().Add(s.idleTimeout))
	return true
}

func (s *Server) reply(conn net.Conn, line string) bool {
	if _, err := io.WriteString(conn, line+"\n"); err != nil {
		s.logger.Debug("tcp: write failed", "remote", conn.RemoteAddr().String(), "err", err)
		return false
	}
	return true
}

// handle returns the answer to one request line, or quit for QUIT.
func (s *Server) handle(line string) (answer string, quit bool) {
	fields := strings.Fields(line)
	switch {
	case len(fields) == 1 && fields[0] == "PING":
		return "PONG", false
	case len(fields) == 1 && fields[0] == "QUIT":
		return "", true
	case len(fields) == 2 && fields[0] == "RESOLVE":
		return s.resolve(fields[1]), false
	default:
		return "ERR bad_request", false
	}
}

func (s *Server) resolve(code string) string {
	l, err := s.resolver.Resolve(s.ctx, code)
	switch {
	case err == nil:
		return "OK " + l.Target
	case errors.Is(err, link.ErrNotFound), errors.Is(err, link.ErrExpired):
		return "ERR not_found"
	default:
		s.logger.Error("tcp: resolve failed", "code", code, "err", err)
		return "ERR internal"
	}
}
