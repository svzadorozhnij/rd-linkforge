package rest

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/skskuzan/rd-linkforge/internal/click"
)

const (
	// liveProtocol is the subprotocol that the server agrees to.
	liveProtocol = "linkforge"
	// bearerProtocol is the prefix of the subprotocol that carries a token. A browser
	// cannot set headers on a WebSocket, and a token in the URL would end up in logs.
	bearerProtocol = "bearer."

	livePingInterval = 30 * time.Second
	// liveIOTimeout is how long a client may take to accept a message or answer a ping.
	liveIOTimeout = 5 * time.Second
)

type liveClickBody struct {
	Code      string    `json:"code"`
	At        time.Time `json:"at"`
	Referer   string    `json:"referer"`
	UserAgent string    `json:"user_agent"`
}

// live streams the clicks on the links of the caller over a WebSocket.
func (s *Server) live(w http.ResponseWriter, r *http.Request) {
	token := bearerToken(r)
	if token == "" {
		token = protocolToken(r)
	}
	claims, ok := s.claims(r.Context(), token)
	if !ok {
		writeError(w, http.StatusUnauthorized, codeUnauthorized, "a valid bearer token is required")
		return
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		badRequest(w, "this address is a WebSocket")
		return
	}
	if !s.addStream() {
		writeError(w, http.StatusServiceUnavailable, codeInternal, "the server is shutting down")
		return
	}
	defer s.streams.Done()

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols: []string{liveProtocol},
		// The origin check protects cookies, which a browser sends by itself. Here the
		// page has to know the token, so any origin may connect.
		InsecureSkipVerify: true,
	})
	if err != nil {
		return // Accept has already answered
	}
	defer func() { _ = conn.CloseNow() }() // after a proper Close it only returns an error

	ctx := context.WithoutCancel(r.Context())
	clicks, unsubscribe := s.publisher.Subscribe(ctx, claims.UserID)
	defer unsubscribe()

	var expired <-chan time.Time
	if !claims.ExpiresAt.IsZero() {
		timer := time.NewTimer(claims.ExpiresAt.Sub(s.now()))
		defer timer.Stop()
		expired = timer.C
	}
	s.stream(ctx, conn, clicks, expired)
}

// stream writes clicks to conn until the client leaves, the token expires or the server
// shuts down.
func (s *Server) stream(ctx context.Context, conn *websocket.Conn, clicks <-chan click.Click, expired <-chan time.Time) {
	// The client has nothing to say: CloseRead only answers its control frames, and ends
	// gone when it leaves.
	gone := conn.CloseRead(ctx)
	ping := time.NewTicker(livePingInterval)
	defer ping.Stop()

	for {
		var err error
		select {
		case <-gone.Done():
			return
		case <-s.stopping:
			_ = conn.Close(websocket.StatusGoingAway, "the server is shutting down")
			return
		case <-expired:
			_ = conn.Close(websocket.StatusPolicyViolation, "the token has expired")
			return
		case <-ping.C:
			err = withTimeout(ctx, conn.Ping)
		case c, ok := <-clicks:
			if !ok {
				_ = conn.Close(websocket.StatusGoingAway, "the stream has ended")
				return
			}
			err = withTimeout(ctx, func(ctx context.Context) error { return writeClick(ctx, conn, c) })
		}
		if err != nil {
			s.logger.Debug("rest: live stream ended", "err", err)
			return
		}
	}
}

func writeClick(ctx context.Context, conn *websocket.Conn, c click.Click) error {
	message, err := json.Marshal(liveClickBody{
		Code:      c.Code,
		At:        c.At.UTC(),
		Referer:   c.Referer,
		UserAgent: c.UserAgent,
	})
	if err != nil {
		return err
	}
	return conn.Write(ctx, websocket.MessageText, message)
}

func withTimeout(ctx context.Context, f func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, liveIOTimeout)
	defer cancel()
	return f(ctx)
}

// protocolToken returns the token among the offered subprotocols, or "" without one.
func protocolToken(r *http.Request) string {
	for _, header := range r.Header.Values("Sec-WebSocket-Protocol") {
		for protocol := range strings.SplitSeq(header, ",") {
			if token, ok := strings.CutPrefix(strings.TrimSpace(protocol), bearerProtocol); ok {
				return token
			}
		}
	}
	return ""
}

// addStream registers a live stream unless Shutdown has begun.
func (s *Server) addStream() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.streams.Add(1)
	return true
}

// waitStreams waits until every live stream has ended, or ctx has.
func (s *Server) waitStreams(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		s.streams.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
