package auth

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

const (
	defaultBcryptCost = 12

	maxEmailBytes    = 254
	minPasswordBytes = 8
	maxPasswordBytes = 72 // bcrypt reads no further

	// unknownUserHash is the salt and digest of a bcrypt hash that belongs to nobody.
	unknownUserHash = ".4xIjxfqS8j8BTN.WFPBGugCIuOcWWZw41heRp82Wh63VObf.L21i"
)

// Service registers accounts and logs users in. It is safe for concurrent use as
// long as its UserStore and Issuer are.
type Service struct {
	users  UserStore
	issuer Issuer
	cost   int
}

// ServiceOption configures a Service.
type ServiceOption func(*Service)

// WithBcryptCost sets the cost of the password hash (default 12). A value that
// bcrypt does not accept is ignored. Tests use bcrypt.MinCost to stay fast.
func WithBcryptCost(cost int) ServiceOption {
	return func(s *Service) {
		if cost >= bcrypt.MinCost && cost <= bcrypt.MaxCost {
			s.cost = cost
		}
	}
}

// NewService returns a Service that keeps accounts in users and gets its access
// tokens from issuer.
func NewService(users UserStore, issuer Issuer, opts ...ServiceOption) *Service {
	s := &Service{users: users, issuer: issuer, cost: defaultBcryptCost}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Register creates an account and returns it without the password hash. Bad input
// gives ErrInvalidEmail or ErrInvalidPassword and never reaches the store.
func (s *Service) Register(ctx context.Context, c Credentials) (User, error) {
	if err := ctx.Err(); err != nil {
		return User{}, err
	}
	email := strings.TrimSpace(c.Email)
	if !validEmail(email) {
		return User{}, ErrInvalidEmail
	}
	if len(c.Password) < minPasswordBytes || len(c.Password) > maxPasswordBytes {
		return User{}, ErrInvalidPassword
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(c.Password), s.cost)
	if err != nil {
		return User{}, fmt.Errorf("hash password: %w", err)
	}
	user, err := s.users.Create(ctx, User{Email: email, PasswordHash: string(hash)})
	if err != nil {
		return User{}, fmt.Errorf("register: %w", err)
	}
	user.PasswordHash = ""
	return user, nil
}

// Login checks the credentials and returns an access token. An unknown email and a
// wrong password both give ErrInvalidCredentials, and take equally long.
func (s *Service) Login(ctx context.Context, c Credentials) (Token, error) {
	if err := ctx.Err(); err != nil {
		return Token{}, err
	}
	// Without this, a 72-byte password followed by anything would be accepted.
	if len(c.Password) > maxPasswordBytes {
		return Token{}, ErrInvalidCredentials
	}

	user, err := s.users.ByEmail(ctx, strings.TrimSpace(c.Email))
	if errors.Is(err, ErrUserNotFound) {
		// The result does not matter: this only spends the time of a real comparison,
		// so the hash must have the same cost as the stored ones.
		hash := fmt.Sprintf("$2a$%02d$%s", s.cost, unknownUserHash)
		_ = bcrypt.CompareHashAndPassword([]byte(hash), []byte(c.Password))
		return Token{}, ErrInvalidCredentials
	}
	if err != nil {
		return Token{}, fmt.Errorf("login: %w", err)
	}

	err = bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(c.Password))
	if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
		return Token{}, ErrInvalidCredentials
	}
	if err != nil {
		return Token{}, fmt.Errorf("login: compare password: %w", err)
	}

	token, err := s.issuer.Issue(ctx, user)
	if err != nil {
		return Token{}, fmt.Errorf("login: %w", err)
	}
	return token, nil
}

// validEmail accepts only a bare address: ParseAddress alone would also take
// "Ann <ann@example.com>".
func validEmail(email string) bool {
	if len(email) > maxEmailBytes {
		return false
	}
	addr, err := mail.ParseAddress(email)
	return err == nil && addr.Address == email
}
