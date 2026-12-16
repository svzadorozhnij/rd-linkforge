package auth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const minSecretBytes = 32

// Tokens issues and verifies access tokens: JWTs signed with HS256. It is immutable
// after NewTokens, so it is safe for concurrent use.
type Tokens struct {
	secret []byte
	ttl    time.Duration
	now    func() time.Time
	parser *jwt.Parser
}

var (
	_ Issuer   = (*Tokens)(nil)
	_ Verifier = (*Tokens)(nil)
)

// TokenOption configures Tokens.
type TokenOption func(*Tokens)

// WithTokenClock replaces the time source so that tests can control time. A nil
// clock is ignored.
func WithTokenClock(now func() time.Time) TokenOption {
	return func(t *Tokens) {
		if now != nil {
			t.now = now
		}
	}
}

// NewTokens returns tokens that live for ttl. A secret of fewer than 32 bytes, and a
// ttl that is not positive, give an error that wraps ErrInvalidTokenConfig.
func NewTokens(secret []byte, ttl time.Duration, opts ...TokenOption) (*Tokens, error) {
	if len(secret) < minSecretBytes {
		return nil, fmt.Errorf("%w: the secret must have at least %d bytes", ErrInvalidTokenConfig, minSecretBytes)
	}
	if ttl <= 0 {
		return nil, fmt.Errorf("%w: the ttl must be positive", ErrInvalidTokenConfig)
	}

	t := &Tokens{secret: slices.Clone(secret), ttl: ttl, now: time.Now}
	for _, opt := range opts {
		opt(t)
	}
	t.parser = jwt.NewParser(
		// The token names its own algorithm, so it must not be the one to choose it.
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired(),
		jwt.WithTimeFunc(t.now),
		// The last base64 character has spare bits: without strict decoding a changed
		// character there could still pass.
		jwt.WithStrictDecoding(),
	)
	return t, nil
}

// Issue returns a token that carries only the ID of u and the issue and expiry times.
func (t *Tokens) Issue(ctx context.Context, u User) (Token, error) {
	if err := ctx.Err(); err != nil {
		return Token{}, err
	}
	if u.ID == "" {
		return Token{}, errors.New("auth: cannot issue a token for a user without an ID")
	}

	now := t.now()
	// A JWT holds whole seconds: the returned expiry must be the one in the token.
	expiresAt := now.Add(t.ttl).UTC().Truncate(time.Second)
	value, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
		Subject:   u.ID,
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(expiresAt),
	}).SignedString(t.secret)
	if err != nil {
		return Token{}, fmt.Errorf("sign token: %w", err)
	}
	return Token{Value: value, ExpiresAt: expiresAt}, nil
}

// Verify checks the signature, the algorithm and the expiry of token. Every kind of
// bad token gives an error that wraps ErrInvalidToken.
func (t *Tokens) Verify(ctx context.Context, token string) (Claims, error) {
	if err := ctx.Err(); err != nil {
		return Claims{}, err
	}

	var claims jwt.RegisteredClaims
	if _, err := t.parser.ParseWithClaims(token, &claims, func(*jwt.Token) (any, error) {
		return t.secret, nil
	}); err != nil {
		return Claims{}, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}
	if claims.Subject == "" {
		return Claims{}, fmt.Errorf("%w: no subject", ErrInvalidToken)
	}
	return Claims{UserID: claims.Subject, ExpiresAt: claims.ExpiresAt.UTC()}, nil
}
