//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// withProgramData points the service's data directory at a temp dir.
func withProgramData(t *testing.T) {
	t.Helper()
	withIsolatedHome(t)
	t.Setenv("ProgramData", t.TempDir())
}

func accessList(t *testing.T, path string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return sd.String()
}

func TestRestrictToAdmins(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.json")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restrictToAdmins(path); err != nil {
		t.Fatal(err)
	}
	got := accessList(t, path)
	if !strings.HasPrefix(got, "D:P") || strings.Count(got, "(A;") != 2 ||
		!strings.Contains(got, ";;;SY)") || !strings.Contains(got, ";;;BA)") {
		t.Errorf("access list = %s, want only SYSTEM and Administrators, nothing inherited", got)
	}
}

// The access list must be on the file before the token is, and survive the
// rename, also when a renewal replaces the file. The test's own account
// stands in for the Administrators group: without administrator rights the
// real list would lock the test out.
func TestWriteSession_RestrictsBeforeWritingToken(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid.String()
	restrict := func(path string) error {
		if info, err := os.Stat(path); err != nil || info.Size() != 0 {
			t.Errorf("restricted too late: %v, %v", info, err)
		}
		return setAccessList(path, "D:P(A;;FA;;;SY)(A;;FA;;;"+sid+")")
	}

	path := filepath.Join(t.TempDir(), "hopper", sessionFileName)
	for _, token := range []string{"first", "renewed"} {
		if err := writeSession(&session{Token: token}, path, restrict); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(data), token) {
			t.Errorf("session file = %s, %v; want token %q", data, err, token)
		}
		if got := accessList(t, path); !strings.HasPrefix(got, "D:P") || strings.Count(got, "(A;") != 2 {
			t.Errorf("access list = %s, want the restricted one", got)
		}
	}
}

func TestWriteSession_NoTokenWithoutRestriction(t *testing.T) {
	dir := t.TempDir()
	fail := func(string) error { return os.ErrPermission }
	if err := writeSession(&session{Token: "tok"}, filepath.Join(dir, sessionFileName), fail); err == nil {
		t.Error("want an error")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("entries = %v, %v; want nothing left behind", entries, err)
	}
}

func TestSessionPath_ServiceUsesProgramData(t *testing.T) {
	withProgramData(t)
	own, err := sessionPath()
	if err != nil {
		t.Fatal(err)
	}
	old := isWindowsServiceFn
	isWindowsServiceFn = func() bool { return true }
	t.Cleanup(func() { isWindowsServiceFn = old })
	got, err := sessionPath()
	if err != nil || got != serviceSessionPath() || got == own {
		t.Errorf("sessionPath() as a service = %q, %v (own: %q)", got, err, own)
	}
}

func TestShareSessionWithService(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name, token string
		copied      bool
	}{
		{"valid login", testJWT(now, now.Add(time.Hour)), true},
		{"expired login", testJWT(now.Add(-2*time.Hour), now.Add(-time.Hour)), false},
		{"no login", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.copied && !isElevated() {
				t.Skip("writing the service's login needs administrator rights")
			}
			withProgramData(t)
			if c.token != "" {
				saveTestToken(t, c.token)
			}
			msg := shareSessionWithService()
			_, err := os.Stat(serviceSessionPath())
			if copied := err == nil; copied != c.copied {
				t.Errorf("copied = %v, want %v (%s)", copied, c.copied, msg)
			}
			if !c.copied && !strings.Contains(msg, "hopperctl login -service") {
				t.Errorf("message %q doesn't say how to log in", msg)
			}
			if err := removeServiceConfig(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(serviceSessionPath()); !os.IsNotExist(err) {
				t.Errorf("the login survived uninstalling: %v", err)
			}
		})
	}
}
