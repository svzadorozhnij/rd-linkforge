package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// memUsers is a UserStore in memory. The email is unique in any letter case.
type memUsers struct {
	mu     sync.Mutex
	byMail map[string]User
	calls  int
	failBy error
}

func (m *memUsers) Create(_ context.Context, u User) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.calls++
	key := strings.ToLower(u.Email)
	if _, ok := m.byMail[key]; ok {
		return User{}, fmt.Errorf("insert: %w", ErrEmailTaken)
	}
	u.ID = fmt.Sprintf("user-%d", len(m.byMail)+1)
	m.byMail[key] = u

	return u, nil
}

func (m *memUsers) ByEmail(_ context.Context, email string) (User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.failBy != nil {
		return User{}, m.failBy
	}
	u, ok := m.byMail[strings.ToLower(email)]
	if !ok {
		return User{}, fmt.Errorf("find: %w", ErrUserNotFound)
	}

	return u, nil
}

// recordingIssuer remembers the user it was asked to mint a token for.
type recordingIssuer struct {
	mu   sync.Mutex
	user User
}

func (r *recordingIssuer) Issue(_ context.Context, u User) (Token, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.user = u

	return Token{Value: "token-of-" + u.ID}, nil
}

func newTestService(t *testing.T) (*Service, *memUsers, *recordingIssuer) {
	t.Helper()

	users, issuer := &memUsers{byMail: map[string]User{}}, &recordingIssuer{}

	return NewService(users, issuer, WithBcryptCost(bcrypt.MinCost)), users, issuer
}

func TestRegister(t *testing.T) {
	s, users, _ := newTestService(t)
	ctx := context.Background()

	got, err := s.Register(ctx, Credentials{Email: "  ann@example.com ", Password: "correct horse"})
	if err != nil || got.ID != "user-1" || got.Email != "ann@example.com" || got.PasswordHash != "" {
		t.Fatalf("Register = %+v, %v; want the stored user with the trimmed email and no hash", got, err)
	}
	hash := users.byMail["ann@example.com"].PasswordHash
	if !strings.HasPrefix(hash, "$2") || bcrypt.CompareHashAndPassword([]byte(hash), []byte("correct horse")) != nil {
		t.Errorf("the store got %q, want a bcrypt hash of the password", hash)
	}

	if _, err := s.Register(ctx, Credentials{Email: "ANN@example.com", Password: "another one"}); !errors.Is(err, ErrEmailTaken) {
		t.Errorf("duplicate err = %v, want ErrEmailTaken", err)
	}

	for name, tc := range map[string]struct {
		c    Credentials
		want error
	}{
		"empty email": {Credentials{"", "correct horse"}, ErrInvalidEmail}, "spaces only": {Credentials{"   ", "correct horse"}, ErrInvalidEmail},
		"no at sign":         {Credentials{"ann.example.com", "correct horse"}, ErrInvalidEmail},
		"with a name":        {Credentials{"Ann <ann@example.com>", "correct horse"}, ErrInvalidEmail},
		"space inside":       {Credentials{"a nn@example.com", "correct horse"}, ErrInvalidEmail},
		"too long":           {Credentials{strings.Repeat("a", 250) + "@example.com", "correct horse"}, ErrInvalidEmail},
		"password too short": {Credentials{"b@example.com", "1234567"}, ErrInvalidPassword},
		"password too long":  {Credentials{"b@example.com", strings.Repeat("p", 73)}, ErrInvalidPassword},
		"no password":        {Credentials{"b@example.com", ""}, ErrInvalidPassword},
	} {
		before := users.calls
		if _, err := s.Register(ctx, tc.c); !errors.Is(err, tc.want) || users.calls != before {
			t.Errorf("%s: err = %v, store calls %d -> %d; want %v and no store call", name, err, before, users.calls, tc.want)
		}
	}
	if _, err := s.Register(ctx, Credentials{Email: "ok@example.com", Password: strings.Repeat("p", 72)}); err != nil {
		t.Errorf("a password of 72 bytes: %v", err)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	before := users.calls
	if _, err := s.Register(canceled, Credentials{Email: "bob@example.com", Password: "correct horse"}); !errors.Is(err, context.Canceled) || users.calls != before {
		t.Errorf("a cancelled Register: err = %v, the store was called: %t", err, users.calls != before)
	}
}

func TestLogin(t *testing.T) {
	s, users, issuer := newTestService(t)
	ctx := context.Background()
	registered, err := s.Register(ctx, Credentials{Email: "ann@example.com", Password: "correct horse"})
	if err != nil {
		t.Fatal(err)
	}

	token, err := s.Login(ctx, Credentials{Email: " ANN@example.com", Password: "correct horse"})
	if err != nil || token.Value != "token-of-"+registered.ID || issuer.user.ID != registered.ID || issuer.user.Email != "ann@example.com" {
		t.Fatalf("Login = %+v, %v; the issuer got %+v", token, err, issuer.user)
	}

	for name, c := range map[string]Credentials{
		"wrong password": {Email: "ann@example.com", Password: "wrong horse"},
		"unknown email":  {Email: "nobody@example.com", Password: "correct horse"},
		"empty":          {},
	} {
		_, err := s.Login(ctx, c)
		if !errors.Is(err, ErrInvalidCredentials) || errors.Is(err, ErrUserNotFound) {
			t.Errorf("%s: err = %v, want only ErrInvalidCredentials: a wrong password and an unknown email must look the same", name, err)
		}
	}

	users.failBy = errors.New("database is down")
	if _, err := s.Login(ctx, Credentials{Email: "ann@example.com", Password: "correct horse"}); err == nil || errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("a failing store gave %v: it is not the fault of the credentials", err)
	}
	users.failBy = nil

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.Login(canceled, Credentials{Email: "ann@example.com", Password: "correct horse"}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.Login(ctx, Credentials{Email: "ann@example.com", Password: "correct horse"}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
}
