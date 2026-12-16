package rest

import (
	"context"
	_ "embed"
	"net/http"
	"strings"
	"time"
)

const readinessTimeout = 2 * time.Second

//go:embed openapi.yaml
var openAPIDocument []byte

type statusBody struct {
	Status string `json:"status"`
}

// Handler returns the routes, so that they can be tested without a network.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, statusBody{Status: "ok"})
	})
	mux.HandleFunc("GET /readyz", s.readyz)
	mux.HandleFunc("GET /openapi.yaml", s.openAPI)

	if s.accounts != nil {
		mux.HandleFunc("POST /api/v1/auth/register", s.register)
		mux.HandleFunc("POST /api/v1/auth/login", s.login)
	}

	mux.HandleFunc("POST /api/v1/links", s.authorized(s.createLink))
	mux.HandleFunc("GET /api/v1/links", s.authorized(s.listLinks))
	mux.HandleFunc("GET /api/v1/links/{code}", s.authorized(s.getLink))
	mux.HandleFunc("DELETE /api/v1/links/{code}", s.authorized(s.deleteLink))
	mux.HandleFunc("GET /api/v1/links/{code}/stats", s.authorized(s.linkStats))
	mux.HandleFunc("GET /api/v1/stats/top", s.authorized(s.topLinks))

	mux.HandleFunc("GET /{code}", s.redirect)

	// The catch-all also takes known paths with another method, which the mux would
	// otherwise answer with a plain-text 405.
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, codeNotFound, "no such resource")
	})
	return mux
}

// authorized lets a request through only with a valid bearer token, and passes the ID
// of the caller on.
func (s *Server) authorized(next func(w http.ResponseWriter, r *http.Request, owner string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, ok := s.caller(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, codeUnauthorized, "a valid bearer token is required")
			return
		}
		next(w, r, owner)
	}
}

func (s *Server) caller(r *http.Request) (string, bool) {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	token = strings.TrimSpace(token)
	if s.verifier == nil || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return "", false
	}
	claims, err := s.verifier.Verify(r.Context(), token)
	if err != nil || claims.UserID == "" {
		return "", false
	}
	return claims.UserID, true
}

func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), readinessTimeout)
	defer cancel()
	if err := s.ready(ctx); err != nil {
		s.logger.Error("rest: not ready", "err", err)
		writeJSON(w, http.StatusServiceUnavailable, statusBody{Status: "unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, statusBody{Status: "ready"})
}

func (s *Server) openAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/yaml")
	_, _ = w.Write(openAPIDocument) // a failed write means that the client has gone
}
