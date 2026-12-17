package rest

import (
	"net/http"
	"time"

	"github.com/skskuzan/rd-linkforge/internal/auth"
)

type credentialsBody struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type userBody struct {
	ID        string    `json:"id"`
	Email     string    `json:"email"`
	CreatedAt time.Time `json:"created_at"`
}

type tokenBody struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int64  `json:"expires_in"` // seconds
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	if !s.within(s.authLimit, w, clientKey(r.RemoteAddr)) {
		return
	}
	var body credentialsBody
	if !readJSON(w, r, &body) {
		return
	}
	user, err := s.accounts.Register(r.Context(), auth.Credentials{Email: body.Email, Password: body.Password})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, userBody{ID: user.ID, Email: user.Email, CreatedAt: user.CreatedAt.UTC()})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if !s.within(s.authLimit, w, clientKey(r.RemoteAddr)) {
		return
	}
	var body credentialsBody
	if !readJSON(w, r, &body) {
		return
	}
	token, err := s.accounts.Login(r.Context(), auth.Credentials{Email: body.Email, Password: body.Password})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, tokenBody{
		AccessToken: token.Value,
		ExpiresIn:   int64(token.ExpiresAt.Sub(s.now()) / time.Second),
	})
}
