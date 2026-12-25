package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func testJWT(issued, expires time.Time) string {
	payload := fmt.Sprintf(`{"iat":%d,"exp":%d}`, issued.Unix(), expires.Unix())
	return "header." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".signature"
}

func TestTokenLifetime(t *testing.T) {
	issued := time.Unix(1_800_000_000, 0)
	expires := issued.Add(24 * time.Hour)
	gotIssued, gotExpires, err := tokenLifetime(testJWT(issued, expires))
	if err != nil || !gotIssued.Equal(issued) || !gotExpires.Equal(expires) {
		t.Errorf("tokenLifetime = %v, %v, %v", gotIssued, gotExpires, err)
	}
	for _, bad := range []string{"", "tok", "a.!.c", "a.e30.c", testJWT(expires, issued)} {
		if _, _, err := tokenLifetime(bad); err == nil {
			t.Errorf("tokenLifetime(%q): want an error", bad)
		}
	}
}

func TestMaintain(t *testing.T) {
	issued := time.Unix(1_800_000_000, 0)
	old := testJWT(issued, issued.Add(24*time.Hour))
	renewed := testJWT(issued.Add(12*time.Hour), issued.Add(36*time.Hour))

	cases := []struct {
		name      string
		after     time.Duration // since the token was issued
		status    int
		newLogin  bool // `hopperctl login` finishes while the renewal runs
		wantToken string
		wantCalls int // over two checks, a minute apart
	}{
		{"young token is kept", 11 * time.Hour, 200, false, old, 0},
		{"renewed at half its lifetime", 12 * time.Hour, 200, false, renewed, 1},
		{"refused once, not asked again", 12 * time.Hour, 401, false, old, 1},
		{"server trouble is retried", 12 * time.Hour, 503, false, old, 2},
		{"a new login wins over the renewal", 12 * time.Hour, 200, true, renewed + "-login", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			withIsolatedHome(t)
			saveTestToken(t, old)
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Path != "/api/v1/auth/refresh" || r.Header.Get("Authorization") != "Bearer "+old {
					t.Errorf("unexpected request: %s %q", r.URL.Path, r.Header.Get("Authorization"))
				}
				if c.newLogin {
					saveTestToken(t, renewed+"-login")
				}
				w.WriteHeader(c.status)
				_, _ = fmt.Fprintf(w, `{"token":%q}`, renewed)
			}))
			defer srv.Close()

			k := &tokenKeeper{apiTarget: srv.URL, client: srv.Client(), log: discardLogger()}
			now := issued.Add(c.after)
			k.maintain(context.Background(), now)
			k.maintain(context.Background(), now.Add(time.Second)) // too soon to check again
			k.maintain(context.Background(), now.Add(tokenCheckInterval))

			sess, err := loadSession()
			if err != nil {
				t.Fatal(err)
			}
			if sess.Token != c.wantToken {
				t.Errorf("saved token = %q, want %q", sess.Token, c.wantToken)
			}
			if sess.Server != "http://hopper.invalid" {
				t.Errorf("Server = %q, must be kept", sess.Server)
			}
			if calls != c.wantCalls {
				t.Errorf("renewal requests = %d, want %d", calls, c.wantCalls)
			}
		})
	}
}
