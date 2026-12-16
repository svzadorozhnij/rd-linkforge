// Package auth holds the identity model and the contracts for issuing and
// verifying access tokens.
package auth

import "time"

// User is an account that owns links. PasswordHash is never serialised onto a
// transport.
type User struct {
	ID           string // a UUID, assigned by the database
	Email        string
	PasswordHash string
	CreatedAt    time.Time
}

// Credentials is a login attempt.
type Credentials struct {
	Email    string
	Password string
}

// Claims is what a verified token asserts.
type Claims struct {
	UserID    string
	ExpiresAt time.Time
}

// Token is an issued access token and its expiry.
type Token struct {
	Value     string
	ExpiresAt time.Time
}
