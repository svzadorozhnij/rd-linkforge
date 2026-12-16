package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
	"hash"
	"strings"
	"testing"
	"time"
)

var (
	secret = []byte("0123456789abcdef0123456789abcdef")
	epoch  = time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC)
)

func b64(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

// sign builds a token by hand: header.payload.signature.
func sign(header, payload string, newHash func() hash.Hash, key []byte) string {
	input := b64(header) + "." + b64(payload)
	mac := hmac.New(newHash, key)
	mac.Write([]byte(input))

	return input + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func hs256(payload string, key []byte) string {
	return sign(`{"alg":"HS256","typ":"JWT"}`, payload, sha256.New, key)
}

func TestNewTokensChecksItsSettings(t *testing.T) {
	for name, tc := range map[string]struct {
		secret []byte
		ttl    time.Duration
	}{"short secret": {[]byte("too short"), time.Minute}, "zero ttl": {secret, 0}, "negative ttl": {secret, -time.Minute}} {
		if _, err := NewTokens(tc.secret, tc.ttl); !errors.Is(err, ErrInvalidTokenConfig) {
			t.Errorf("%s: err = %v, want ErrInvalidTokenConfig", name, err)
		}
	}
}

func TestIssueAndVerify(t *testing.T) {
	now := epoch
	tokens, err := NewTokens(secret, 15*time.Minute, WithTokenClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	token, err := tokens.Issue(ctx, User{ID: "user-1", Email: "ann@example.com"})
	if err != nil || strings.Count(token.Value, ".") != 2 || !token.ExpiresAt.Equal(epoch.Add(15*time.Minute)) {
		t.Fatalf("Issue = %+v, %v; want a JWT with three parts that expires in 15 minutes", token, err)
	}
	if strings.Contains(token.Value, "ann@example.com") {
		t.Error("the email is in the token: it holds only the ID of the user")
	}
	if claims, err := tokens.Verify(ctx, token.Value); err != nil || claims.UserID != "user-1" || !claims.ExpiresAt.Equal(token.ExpiresAt) {
		t.Errorf("Verify = %+v, %v", claims, err)
	}

	now = epoch.Add(15*time.Minute - time.Second)
	if _, err := tokens.Verify(ctx, token.Value); err != nil {
		t.Errorf("just before the expiry: %v", err)
	}
	now = epoch.Add(15*time.Minute + time.Second)
	if _, err := tokens.Verify(ctx, token.Value); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("after the expiry: err = %v, want ErrInvalidToken", err)
	}

	if _, err := tokens.Issue(ctx, User{}); err == nil {
		t.Error("Issue for a user without an ID returned nil")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := tokens.Issue(canceled, User{ID: "u"}); !errors.Is(err, context.Canceled) {
		t.Errorf("Issue err = %v, want context.Canceled", err)
	}
	if _, err := tokens.Verify(canceled, token.Value); !errors.Is(err, context.Canceled) {
		t.Errorf("Verify err = %v, want context.Canceled", err)
	}
}

func TestVerifyRefusesWhatIsNotOurToken(t *testing.T) {
	now := epoch
	clock := WithTokenClock(func() time.Time { return now })
	tokens, _ := NewTokens(secret, 15*time.Minute, clock)
	other, _ := NewTokens([]byte("another secret, also 32 bytes!!!"), time.Hour, clock)

	good, _ := tokens.Issue(context.Background(), User{ID: "user-1"})
	foreign, _ := other.Issue(context.Background(), User{ID: "user-1"})
	parts := strings.Split(good.Value, ".")

	exp := fmt.Sprint(epoch.Add(time.Hour).Unix())
	payload := `{"sub":"user-1","exp":` + exp + `}`
	hs512 := sign(`{"alg":"HS512","typ":"JWT"}`, payload, sha512.New, secret)

	for name, token := range map[string]string{
		"empty": "", "not a JWT": "hello", "two parts": parts[0] + "." + parts[1], "garbage parts": "a.b.c",
		"payload of another user": parts[0] + "." + b64(`{"sub":"user-2","exp":`+exp+`}`) + "." + parts[2],
		"broken signature":        parts[0] + "." + parts[1] + "." + parts[2][:len(parts[2])-2] + "xx",
		"another secret":          foreign.Value,
		"algorithm none":          b64(`{"alg":"none","typ":"JWT"}`) + "." + b64(payload) + ".",
		"another algorithm":       hs512,
		"no expiry":               hs256(`{"sub":"user-1"}`, secret),
		"no subject":              hs256(`{"exp":`+exp+`}`, secret),
		"empty subject":           hs256(`{"sub":"","exp":`+exp+`}`, secret),
		"expired in the claims":   hs256(`{"sub":"user-1","exp":`+fmt.Sprint(epoch.Add(-time.Minute).Unix())+`}`, secret),
	} {
		if claims, err := tokens.Verify(context.Background(), token); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("%s: Verify = %+v, %v; want ErrInvalidToken", name, claims, err)
		}
	}

	if claims, err := tokens.Verify(context.Background(), hs256(payload, secret)); err != nil || claims.UserID != "user-1" {
		t.Errorf("a correctly signed token was refused: %+v, %v", claims, err)
	}
}
