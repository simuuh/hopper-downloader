package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// session is hopperctl's local, persisted login state: which hopperd
// server to talk to and the JWT obtained from it. It is stored with
// user-only permissions since the token grants full API access.
type session struct {
	Server string `json:"server"`
	Token  string `json:"token"`
}

// apiTimeout bounds every request to hopperd's API. http.DefaultClient
// has none, so an unreachable or hanging server left hopperctl waiting
// forever.
const apiTimeout = 60 * time.Second

const sessionFileName = "hopperctl.json"

// sessionPath returns the session file of the current process: the user's
// own, or the service's when running as an installed Windows Service.
func sessionPath() (string, error) {
	if isWindowsServiceFn() {
		return serviceSessionPath(), nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "hopper", sessionFileName), nil
}

// serviceSessionPath is where the Windows Service keeps its login. It runs
// as LocalSystem and can't see the session in a user's %APPDATA%.
func serviceSessionPath() string {
	return filepath.Join(programDataDir(), sessionFileName)
}

// loginCommand is what the user has to run to log the current process in
// (the service's variant needs an administrator terminal).
func loginCommand() string {
	if isWindowsServiceFn() {
		return "hopperctl login -service"
	}
	return "hopperctl login"
}

func loadSession() (*session, error) {
	p, err := sessionPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("no saved session (run `hopperctl login` first): %w", err)
	}
	var s session
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("parse session file %s: %w", p, err)
	}
	return &s, nil
}

func saveSession(s *session) error {
	p, err := sessionPath()
	if err != nil {
		return err
	}
	return saveSessionAt(s, p)
}

// saveSessionAt writes the session file p. The service's file is limited to
// administrators, because every local account can read %ProgramData%.
func saveSessionAt(s *session, p string) error {
	if p == serviceSessionPath() {
		return writeSession(s, p, restrictToAdmins)
	}
	return writeSession(s, p, nil)
}

// writeSession replaces the session file p through a rename: a running
// watcher renews the token while other hopperctl commands read the file.
// restrict, if set, is applied to the new file while it is still empty.
func writeSession(s *session, p string, restrict func(path string) error) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".hopperctl-*.json") // created with mode 0600
	if err != nil {
		return err
	}
	if restrict != nil {
		err = restrict(tmp.Name())
	}
	if err == nil {
		_, err = tmp.Write(data)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), p)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("write %s: %w", p, err)
	}
	return nil
}

// readStdinTrimmed reads a password piped into stdin. It strips a
// leading UTF-8 BOM (Windows PowerShell prepends one to piped string
// literals, e.g. `"pw" | hopperctl login`) and trailing CR/LF, so the
// same command works the same way across shells.
func readStdinTrimmed() (string, error) {
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return "", err
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	return strings.TrimRight(string(data), "\r\n"), nil
}

func envOr(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

// apiRequestUnauthenticated issues a request without a bearer token, for
// the login call itself (before a session exists).
func apiRequestUnauthenticated(method, url string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}

	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := (&http.Client{Timeout: apiTimeout}).Do(req)
	if err != nil {
		return fmt.Errorf("request to %s failed: %w", url, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	if out != nil && len(respBody) > 0 {
		if err := json.Unmarshal(respBody, out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

// apiRequest issues an authenticated request against the saved session's
// server and decodes a JSON response body into out (if non-nil). A
// non-2xx status is returned as an error including the response body.
func apiRequest(method, path string, body any, out any) error {
	sess, err := loadSession()
	if err != nil {
		return err
	}

	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}

	req, err := http.NewRequest(method, strings.TrimRight(sess.Server, "/")+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+sess.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := (&http.Client{Timeout: apiTimeout}).Do(req)
	if err != nil {
		return fmt.Errorf("request to %s failed: %w", sess.Server, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	if out != nil && len(respBody) > 0 {
		if err := json.Unmarshal(respBody, out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}
