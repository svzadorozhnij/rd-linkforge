package auth

import "errors"

var (
	ErrEmailTaken   = errors.New("auth: email is taken")
	ErrUserNotFound = errors.New("auth: user not found")

	ErrInvalidEmail    = errors.New("auth: invalid email")
	ErrInvalidPassword = errors.New("auth: password must have 8 to 72 bytes")

	// ErrInvalidCredentials covers both a wrong password and an unknown email, so
	// that a caller cannot learn which emails are registered.
	ErrInvalidCredentials = errors.New("auth: invalid email or password")

	ErrInvalidToken       = errors.New("auth: invalid token")
	ErrInvalidTokenConfig = errors.New("auth: invalid token configuration")
)
