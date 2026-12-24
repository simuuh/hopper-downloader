//go:build live

// Package livetest runs the debrid plugins against the real services with
// the tester's own account. It is excluded from normal builds and test
// runs (build tag "live"); docs/LIVE_TESTS.md explains how to use it.
//
// Its output is meant to be pasted into an issue, so it reports only what
// was checked: no key, link, file name, account label or expiry date.
package livetest

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/simuuh/hopper-downloader/plugins"
	"github.com/simuuh/hopper-downloader/plugins/alldebrid"
	"github.com/simuuh/hopper-downloader/plugins/debridlink"
	"github.com/simuuh/hopper-downloader/plugins/premiumize"
	"github.com/simuuh/hopper-downloader/plugins/realdebrid"
)

// envFile holds the keys, relative to this package's directory (the
// repository root). It is listed in .gitignore.
const envFile = "../../.env.live"

// probeBytes is how much of the file is downloaded: enough to prove that
// the direct link serves the file and honors Range, without using up
// traffic.
const probeBytes = 64 << 10

type service interface {
	plugins.Hoster
	plugins.AccountValidator
}

// account is the TokenSource every plugin takes.
type account struct{ acc *plugins.Account }

func (a account) AccountFor(string) (*plugins.Account, bool) { return a.acc, true }

func TestLive(t *testing.T) {
	settings := loadSettings(t)
	log := slog.New(slog.DiscardHandler) // plugin logs can name hosts and links
	services := []struct {
		env string
		new func(account) service
	}{
		{"REALDEBRID", func(a account) service { return realdebrid.New(a, log) }},
		{"ALLDEBRID", func(a account) service { return alldebrid.New(a, log) }},
		{"DEBRIDLINK", func(a account) service { return debridlink.New(a, log) }},
		{"PREMIUMIZE", func(a account) service { return premiumize.New(a, log) }},
	}
	for _, s := range services {
		t.Run(strings.ToLower(s.env), func(t *testing.T) {
			key := settings("HOPPER_LIVE_" + s.env + "_KEY")
			if key == "" {
				t.Skipf("HOPPER_LIVE_%s_KEY not set", s.env)
			}
			link := settings("HOPPER_LIVE_" + s.env + "_LINK")
			if link == "" {
				link = settings("HOPPER_LIVE_LINK")
			}
			acc := &plugins.Account{Password: key}
			check(t, s.new(account{acc}), acc, link)
		})
	}
}

func check(t *testing.T, svc service, acc *plugins.Account, link string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	red := &redactor{}
	red.hide(acc.Password, "<key>")
	red.hide(link, "<link>")

	info, err := svc.ValidateAccount(ctx, acc)
	if err != nil {
		t.Fatalf("account: %s", red.err(err))
	}
	if !info.Valid {
		t.Fatal("account: the service rejected the key")
	}
	t.Logf("account: ok (expiry reported: %t, traffic reported: %t)", info.ExpiresAt != nil, info.TrafficLeft != nil)

	domains := len(svc.Domains())
	if domains == 0 {
		t.Fatal("hosts: the service returned no usable host list")
	}
	t.Logf("hosts: ok (%d domains)", domains)

	if link == "" {
		t.Skip("download: not checked, no link configured")
	}
	if !svc.Match(link) {
		t.Fatal("match: the service doesn't currently support the link's host")
	}
	t.Log("match: ok")

	file, err := svc.Resolve(ctx, link, acc)
	if err != nil {
		t.Fatalf("resolve: %s", red.err(err))
	}
	red.hide(file.Name, "<name>")
	if !file.Available || file.Name == "" || file.Size <= 0 {
		t.Errorf("resolve: incomplete (available: %t, name: %t, size: %t)", file.Available, file.Name != "", file.Size > 0)
	} else {
		t.Log("resolve: ok (available, name and size reported)")
	}

	direct, err := svc.FetchDownloadURL(ctx, link, acc)
	if err != nil {
		t.Fatalf("direct link: %s", red.err(err))
	}
	red.hide(direct, "<direct link>")
	u, err := url.Parse(direct)
	if err != nil || u.Host == "" {
		t.Fatal("direct link: not a URL")
	}
	red.hide(path.Base(u.Path), "<name>")
	t.Logf("direct link: ok (%s)", u.Scheme)

	total, err := probe(ctx, direct)
	if err != nil {
		t.Fatalf("download: %s", red.err(err))
	}
	if file.Size > 0 && total != file.Size {
		t.Errorf("download: the server's file size differs from the reported one by %d bytes", total-file.Size)
	}
	t.Log("download: ok (first bytes received, resumable)")
}

// probe downloads the start of the file and returns its total size.
func probe(ctx context.Context, direct string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, direct, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", probeBytes-1))
	resp, err := (&http.Client{Timeout: time.Minute}).Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		return 0, fmt.Errorf("HTTP %d instead of 206 for a range request", resp.StatusCode)
	}
	var from, to, total int64
	if _, err := fmt.Sscanf(resp.Header.Get("Content-Range"), "bytes %d-%d/%d", &from, &to, &total); err != nil {
		return 0, errors.New("no usable Content-Range header")
	}
	n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, probeBytes))
	if err != nil {
		return 0, err
	}
	if from != 0 || n != to+1 {
		return 0, fmt.Errorf("received %d bytes, Content-Range announced %d", n, to-from+1)
	}
	return total, nil
}

// redactor removes what identifies the tester or the file from errors.
type redactor struct{ secrets [][2]string }

func (r *redactor) hide(secret, label string) {
	if len(secret) < 4 { // too short to replace without mangling the text
		return
	}
	r.secrets = append(r.secrets, [2]string{secret, label}, [2]string{url.QueryEscape(secret), label}, [2]string{url.PathEscape(secret), label})
}

var anyURL = regexp.MustCompile(`(?i)https?://[^\s"']+`)

func (r *redactor) err(err error) string {
	s := err.Error()
	for _, p := range r.secrets {
		s = strings.ReplaceAll(s, p[0], p[1])
	}
	return anyURL.ReplaceAllString(s, "<url>")
}

func TestRedactor(t *testing.T) {
	r := &redactor{}
	r.hide("top secret", "<key>")
	r.hide("example.part1.rar", "<name>")
	got := r.err(errors.New(`Get "https://host.example/a?k=1": key top+secret, top%20secret, top secret for example.part1.rar`))
	if want := `Get "<url>": key <key>, <key>, <key> for <name>`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// loadSettings returns a lookup that prefers the environment over
// envFile (KEY=value lines, # comments).
func loadSettings(t *testing.T) func(string) string {
	t.Helper()
	values := map[string]string{}
	f, err := os.Open(filepath.FromSlash(envFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err == nil {
		defer func() { _ = f.Close() }()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\ufeff"))
			if k, v, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(line, "#") {
				values[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
			}
		}
		if err := sc.Err(); err != nil {
			t.Fatal(err)
		}
	}
	return func(key string) string {
		if v := os.Getenv(key); v != "" {
			return v
		}
		return values[key]
	}
}

// fakeService answers like a debrid service whose direct link points at a
// local file server, to test check itself.
type fakeService struct{ direct string }

func (fakeService) Name() string      { return "fake" }
func (fakeService) Domains() []string { return []string{"host.example"} }
func (fakeService) Match(string) bool { return true }
func (fakeService) ValidateAccount(context.Context, *plugins.Account) (*plugins.AccountInfo, error) {
	return &plugins.AccountInfo{Valid: true}, nil
}
func (fakeService) Resolve(context.Context, string, *plugins.Account) (*plugins.FileInfo, error) {
	return &plugins.FileInfo{Name: "example.part1.rar", Size: 200_000, Available: true}, nil
}
func (f fakeService) FetchDownloadURL(context.Context, string, *plugins.Account) (string, error) {
	return f.direct, nil
}

func TestCheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "example.part1.rar", time.Time{}, bytes.NewReader(make([]byte, 200_000)))
	}))
	defer srv.Close()
	check(t, fakeService{srv.URL + "/example.part1.rar"}, &plugins.Account{Password: "test-key"}, "https://host.example/file/abc")
}
