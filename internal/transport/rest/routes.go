package rest

import (
	"context"
	"embed"
	"net/http"
	"strings"
	"time"

	"github.com/skskuzan/rd-linkforge/internal/auth"
)

const readinessTimeout = 2 * time.Second

//go:embed openapi.yaml
var openAPIDocument []byte

// swagger holds Swagger UI 5.18.2 itself (swagger-ui-dist, Apache License 2.0), so that the documentation works without the internet.
//
//go:embed swagger
var swagger embed.FS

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

	mux.HandleFunc("GET /ws/live", s.live)
	mux.HandleFunc("GET /api/docs", swaggerFile("index.html", "text/html; charset=utf-8"))
	mux.HandleFunc("GET /api/docs/swagger-ui.css", swaggerFile("swagger-ui.css.gz", "text/css; charset=utf-8"))
	mux.HandleFunc("GET /api/docs/swagger-ui-bundle.js", swaggerFile("swagger-ui-bundle.js.gz", "text/javascript; charset=utf-8"))

	mux.HandleFunc("GET /{code}", s.redirect)

	// The catch-all also takes known paths with another method, which the mux would
	// otherwise answer with a plain-text 405.
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, codeNotFound, "no such resource")
	})
	return s.observed(mux)
}

// authorized lets a request through only with a valid bearer token, and passes the ID
// of the caller on.
func (s *Server) authorized(next func(w http.ResponseWriter, r *http.Request, owner string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		claims, ok := s.claims(r.Context(), bearerToken(r))
		if !ok {
			writeError(w, http.StatusUnauthorized, codeUnauthorized, "a valid bearer token is required")
			return
		}
		next(w, r, claims.UserID)
	}
}

// bearerToken returns the token of the Authorization header, or "" without one.
func bearerToken(r *http.Request) string {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

func (s *Server) claims(ctx context.Context, token string) (auth.Claims, bool) {
	if s.verifier == nil || token == "" {
		return auth.Claims{}, false
	}
	claims, err := s.verifier.Verify(ctx, token)
	if err != nil || claims.UserID == "" {
		return auth.Claims{}, false
	}
	return claims, true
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

// swaggerFile serves one embedded file. A .gz file is sent as it is, because every browser
// unpacks it, and it keeps the binary more than a megabyte smaller.
func swaggerFile(name, contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		if strings.HasSuffix(name, ".gz") {
			w.Header().Set("Content-Encoding", "gzip")
		}
		http.ServeFileFS(w, r, swagger, "swagger/"+name)
	}
}
