package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// tokenCheckInterval is how often a running watcher looks whether its
// login token is due for renewal.
const tokenCheckInterval = time.Minute

// httpError is a non-2xx answer from hopperd.
type httpError struct {
	status int
	body   string
}

func (e *httpError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.status, e.body) }

func isUnauthorized(err error) bool {
	var he *httpError
	return errors.As(err, &he) && he.status == http.StatusUnauthorized
}

// postAPI sends an authenticated POST and decodes the JSON answer into out.
func postAPI(ctx context.Context, client *http.Client, url, token, contentType string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode >= 300 {
		return &httpError{status: resp.StatusCode, body: strings.TrimSpace(string(data))}
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	return nil
}

// tokenLifetime reads when a JWT was issued and when it expires. The
// signature is not checked (only hopperd can): the times merely decide
// when to ask for a new token.
func tokenLifetime(token string) (issued, expires time.Time, err error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, time.Time{}, errors.New("not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("decode JWT payload: %w", err)
	}
	var c struct {
		IssuedAt  int64 `json:"iat"`
		ExpiresAt int64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &c); err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("parse JWT payload: %w", err)
	}
	if c.IssuedAt == 0 || c.ExpiresAt <= c.IssuedAt {
		return time.Time{}, time.Time{}, errors.New("JWT has no usable lifetime")
	}
	return time.Unix(c.IssuedAt, 0), time.Unix(c.ExpiresAt, 0), nil
}

// tokenKeeper keeps the saved login session usable while a watcher runs.
// hopperd only extends a token that is still valid, so it is renewed once
// half its lifetime is over. The session file is the single source: a
// `hopperctl login` during the run takes effect without a restart.
type tokenKeeper struct {
	apiTarget string
	client    *http.Client
	log       *slog.Logger

	nextCheck time.Time
	refused   string // token hopperd declined to extend; asking again is pointless
	failing   bool   // the last attempt failed for another reason (logged once)
}

func (k *tokenKeeper) token() (string, error) {
	sess, err := loadSession()
	if err != nil {
		return "", err
	}
	return sess.Token, nil
}

// maintain renews the token if it is due. It never fails: until the token
// expires the old one keeps working, and after that imports wait for a login.
func (k *tokenKeeper) maintain(ctx context.Context, now time.Time) {
	if now.Before(k.nextCheck) {
		return
	}
	k.nextCheck = now.Add(tokenCheckInterval)

	sess, err := loadSession()
	if err != nil || sess.Token == k.refused {
		return
	}
	issued, expires, err := tokenLifetime(sess.Token)
	if err != nil || now.Before(issued.Add(expires.Sub(issued)/2)) {
		return
	}

	var resp loginResponse
	err = postAPI(ctx, k.client, strings.TrimRight(k.apiTarget, "/")+"/api/v1/auth/refresh", sess.Token, "", nil, &resp)
	if err == nil && resp.Token == "" {
		err = errors.New("hopperd sent no token")
	}
	if err == nil {
		err = replaceSessionToken(sess.Token, resp.Token)
	}
	switch {
	case err == nil:
		k.failing = false
		k.log.Info("hopperctl: login renewed", "expires", resp.ExpiresAt.Format(time.RFC3339))
	case ctx.Err() != nil:
	case isUnauthorized(err):
		k.refused = sess.Token
		k.log.Warn("hopperctl: the login can't be renewed, log in again; new files wait until then", "run", loginCommand(), "api_target", k.apiTarget, "login_expires", expires.Format(time.RFC3339))
	case !k.failing:
		k.failing = true
		k.log.Warn("hopperctl: renewing the login failed, retrying", "error", err)
	}
}

// replaceSessionToken stores a renewed token, unless the session was
// replaced by a new login in the meantime.
func replaceSessionToken(old, renewed string) error {
	sess, err := loadSession()
	if err != nil {
		return err
	}
	if sess.Token != old {
		return nil
	}
	sess.Token = renewed
	return saveSession(sess)
}
