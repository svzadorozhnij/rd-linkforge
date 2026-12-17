package rest

import (
	"errors"
	"net/http"

	"github.com/skskuzan/rd-linkforge/internal/auth"
	"github.com/skskuzan/rd-linkforge/internal/link"
)

// The error codes of the API, as listed in openapi.yaml.
const (
	codeNotFound         = "not_found"
	codeExpired          = "expired"
	codeForbidden        = "forbidden"
	codeUnauthorized     = "unauthorized"
	codeAliasTaken       = "alias_taken"
	codeEmailTaken       = "email_taken"
	codeValidationFailed = "validation_failed"
	codeRateLimited      = "rate_limited"
	codeInternal         = "internal"
)

// fail answers with what err means to a client. An error that the API does not know is
// logged and hidden, because its text may hold a query, a host name or a password.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	status, code, message := describe(err)
	if status == http.StatusInternalServerError {
		s.logger.Error("rest: request failed", "request_id", requestID(r.Context()),
			"method", r.Method, "path", r.URL.Path, "err", err)
	}
	writeError(w, status, code, message)
}

func describe(err error) (status int, code, message string) {
	switch {
	case errors.Is(err, link.ErrNotFound):
		return http.StatusNotFound, codeNotFound, "no such link"
	case errors.Is(err, link.ErrExpired):
		return http.StatusGone, codeExpired, "the link has expired"
	case errors.Is(err, link.ErrForbidden):
		return http.StatusForbidden, codeForbidden, "the link belongs to another user"
	case errors.Is(err, link.ErrAliasTaken):
		return http.StatusConflict, codeAliasTaken, "the alias is already taken"
	case errors.Is(err, auth.ErrEmailTaken):
		return http.StatusConflict, codeEmailTaken, "the email is already registered"
	case errors.Is(err, auth.ErrInvalidCredentials):
		return http.StatusUnauthorized, codeUnauthorized, "invalid email or password"
	}
	if message, ok := validationMessage(err); ok {
		return http.StatusBadRequest, codeValidationFailed, message
	}
	return http.StatusInternalServerError, codeInternal, "internal error"
}

func validationMessage(err error) (string, bool) {
	switch {
	case errors.Is(err, link.ErrEmptyTarget):
		return "target is required", true
	case errors.Is(err, link.ErrUnsupportedScheme):
		return "target must start with http:// or https://", true
	case errors.Is(err, link.ErrInvalidTarget):
		return "target must be a valid URL with a host", true
	case errors.Is(err, link.ErrInternalTarget):
		return "target must not be a local or private address", true
	case errors.Is(err, link.ErrInvalidAlias):
		return "alias must have 3 to 32 letters, digits, '-' or '_'", true
	case errors.Is(err, link.ErrReservedAlias):
		return "this alias is reserved", true
	case errors.Is(err, link.ErrInvalidExpiry):
		return "expires_at must be in the future", true
	case errors.Is(err, link.ErrInvalidCursor):
		return "cursor is not valid", true
	case errors.Is(err, auth.ErrInvalidEmail):
		return "email is not a valid address", true
	case errors.Is(err, auth.ErrInvalidPassword):
		return "password must have 8 to 72 bytes", true
	}
	return "", false
}

// badRequest answers a query parameter that cannot be used.
func badRequest(w http.ResponseWriter, message string) {
	writeError(w, http.StatusBadRequest, codeValidationFailed, message)
}
