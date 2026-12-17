package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// The account of import -api comes from the environment: a flag would show the
	// password in the process list and in the shell history.
	emailKey    = "LF_CLI_EMAIL"
	passwordKey = "LF_CLI_PASSWORD"

	apiTimeout     = 10 * time.Second // of one request
	maxAnswerBytes = 1 << 20
)

// apiError is an answer of the service that is not a success.
type apiError struct {
	status        int
	code, message string
	retryAfter    time.Duration // how long to wait after a 429
}

func (e *apiError) Error() string {
	return fmt.Sprintf("the service answered %d %s: %s", e.status, e.code, e.message)
}

// importToAPI creates a link in a running service for every target of the input file. The
// links belong to the account of the environment. Targets that the service refuses are
// skipped; any other failure ends the import, and the links created so far stay.
func importToAPI(ctx context.Context, opts options, env func(string) (string, bool), logger *slog.Logger) (imported, skipped int, err error) {
	logger.Info("import started")
	defer func() { logger.Info("import finished", "imported", imported, "skipped", skipped) }()

	base, err := url.Parse(strings.TrimSpace(opts.api))
	if err != nil || base.Host == "" || base.Scheme != "http" && base.Scheme != "https" {
		return 0, 0, errors.New("-api must be an http or https address, such as http://localhost:8080")
	}
	email, _ := env(emailKey)
	password, _ := env(passwordKey)
	if strings.TrimSpace(email) == "" || password == "" {
		return 0, 0, fmt.Errorf("%s and %s must hold a registered account", emailKey, passwordKey)
	}
	targets, err := readTargetsFile(opts.input)
	if err != nil {
		return 0, 0, err
	}

	var login struct {
		AccessToken string `json:"access_token"`
	}
	err = postJSON(ctx, base.JoinPath("api/v1/auth/login"), "", map[string]string{"email": email, "password": password}, &login)
	if err != nil {
		return 0, 0, fmt.Errorf("log in: %w", err)
	}

	for _, target := range targets {
		var created struct {
			Code string `json:"code"`
		}
		create := func() error {
			return postJSON(ctx, base.JoinPath("api/v1/links"), login.AccessToken, map[string]string{"target": target.URL}, &created)
		}
		err := create()
		var refused *apiError
		if errors.As(err, &refused) && refused.status == http.StatusTooManyRequests && refused.retryAfter > 0 {
			logger.Info("the service limits the rate, waiting", "wait", refused.retryAfter)
			select {
			case <-time.After(refused.retryAfter):
			case <-ctx.Done():
				return imported, skipped, ctx.Err()
			}
			refused = nil
			err = create()
		}
		if errors.As(err, &refused) && refused.status == http.StatusBadRequest {
			skipped++
			logger.Warn("target skipped", "line", target.Line, "error", err)
			continue
		}
		if err != nil {
			return imported, skipped, fmt.Errorf("create the link of line %d: %w", target.Line, err)
		}
		imported++
		// Targets may contain passwords or tokens; identify them by line and code only.
		logger.Debug("target imported", "line", target.Line, "code", created.Code)
	}
	return imported, skipped, nil
}

// postJSON sends body to the service and decodes the answer into out. An answer that is
// not a success gives an *apiError.
func postJSON(ctx context.Context, address *url.URL, token string, body, out any) error {
	ctx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()

	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address.String(), bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes))
	if err != nil {
		return fmt.Errorf("read the answer: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var failure struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(answer, &failure) != nil || failure.Error.Code == "" {
			failure.Error.Code, failure.Error.Message = "unknown", "not an answer of Linkforge"
		}
		seconds, _ := strconv.Atoi(resp.Header.Get("Retry-After")) // zero without the header
		return &apiError{
			status: resp.StatusCode, code: failure.Error.Code, message: failure.Error.Message,
			retryAfter: time.Duration(seconds) * time.Second,
		}
	}
	if err := json.Unmarshal(answer, out); err != nil {
		return fmt.Errorf("the service answered %d without the expected JSON", resp.StatusCode)
	}
	return nil
}
