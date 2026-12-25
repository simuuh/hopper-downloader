package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// newTestWatcher returns a watcher without the settle delay, with a saved
// session of its own.
func newTestWatcher(t *testing.T, opts watchOptions, apiTarget string) *watcher {
	t.Helper()
	withIsolatedHome(t)
	saveTestToken(t, "tok")
	w := newWatcher(opts, apiTarget, discardLogger())
	w.settle = 0
	return w
}

func saveTestToken(t *testing.T, token string) {
	t.Helper()
	if err := saveSession(&session{Server: "http://hopper.invalid", Token: token}); err != nil {
		t.Fatal(err)
	}
}

func scanAt(t *testing.T, w *watcher, now time.Time) {
	t.Helper()
	if err := w.scan(context.Background(), now); err != nil {
		t.Fatal(err)
	}
}

func TestIsImportCandidate(t *testing.T) {
	cases := []struct {
		name             string
		dlcOnly, withTxt bool
	}{
		{"file.dlc", true, true},
		{"FILE.DLC", true, true},
		{"links.txt", false, true},
		{"LINKS.TXT", false, true},
		{"readme.md", false, false},
		{"archive", false, false},
	}
	for _, c := range cases {
		if got := isImportCandidate(c.name, false); got != c.dlcOnly {
			t.Errorf("isImportCandidate(%q, false) = %v, want %v", c.name, got, c.dlcOnly)
		}
		if got := isImportCandidate(c.name, true); got != c.withTxt {
			t.Errorf("isImportCandidate(%q, true) = %v, want %v", c.name, got, c.withTxt)
		}
	}
}

func TestSeed_RecordsExistingFilesOnly(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "old.dlc"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	w := newTestWatcher(t, watchOptions{dir: dir}, "")
	w.seed()
	if w.files["old.dlc"] == nil || !w.files["old.dlc"].done {
		t.Errorf("expected old.dlc to be seeded as seen")
	}
	if w.files["notes.md"] != nil {
		t.Errorf("notes.md should not be tracked (not an import candidate)")
	}
	if len(w.files) != 1 {
		t.Errorf("files = %v, want exactly 1 entry", w.files)
	}
}

func TestScan_ImportsNewFileAndSkipsSeeded(t *testing.T) {
	var gotAuth, gotFilename string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if err := r.ParseMultipartForm(1 << 20); err != nil { //nolint:gosec // G120: r.Body is already capped via http.MaxBytesReader above; gosec's form-parsing-limits check has no sanitizer for it and flags ParseMultipartForm unconditionally regardless
			t.Fatal(err)
		}
		_, header, err := r.FormFile("file")
		if err != nil {
			t.Fatal(err)
		}
		gotFilename = header.Filename
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"items":[{"id":"1"},{"id":"2"}]}`))
	}))
	defer target.Close()

	dir := t.TempDir()
	newFile := filepath.Join(dir, "new.dlc")
	if err := os.WriteFile(newFile, []byte("container-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Already-seen files must not be re-imported.
	seededFile := filepath.Join(dir, "already.txt")
	if err := os.WriteFile(seededFile, []byte("urls"), 0o600); err != nil {
		t.Fatal(err)
	}

	w := newTestWatcher(t, watchOptions{dir: dir, deleteAfter: true, importTxt: true}, target.URL)
	saveTestToken(t, "tok123")
	w.files["already.txt"] = &fileState{done: true}
	scanAt(t, w, time.Now())

	if gotFilename != "new.dlc" {
		t.Errorf("target saw filename %q, want new.dlc", gotFilename)
	}
	if gotAuth != "Bearer tok123" {
		t.Errorf("Authorization header = %q", gotAuth)
	}
	if w.files["new.dlc"] != nil {
		t.Errorf("new.dlc was deleted, so a later download with that name must count as new")
	}
	if _, err := os.Stat(newFile); !os.IsNotExist(err) {
		t.Errorf("new.dlc should have been deleted after import (delete_after=true), stat err = %v", err)
	}
	if _, err := os.Stat(seededFile); err != nil {
		t.Errorf("already-seeded file should be untouched: %v", err)
	}
}

func TestScan_KeepsFileWhenDeleteAfterFalse(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"items":[{"id":"1"}]}`))
	}))
	defer target.Close()

	dir := t.TempDir()
	f := filepath.Join(dir, "keep.dlc")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	scanAt(t, newTestWatcher(t, watchOptions{dir: dir}, target.URL), time.Now())

	if _, err := os.Stat(f); err != nil {
		t.Errorf("file should still exist when delete_after=false: %v", err)
	}
}

func TestScan_ImportFailureDoesNotDeleteFile(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer target.Close()

	dir := t.TempDir()
	f := filepath.Join(dir, "fail.dlc")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	scanAt(t, newTestWatcher(t, watchOptions{dir: dir, deleteAfter: true}, target.URL), time.Now())

	if _, err := os.Stat(f); err != nil {
		t.Errorf("file should not be deleted on import failure: %v", err)
	}
}

// A text file that merely contains a URL must survive the watcher: by
// default it isn't even sent, and with import_txt it is imported but kept.
func TestScan_NeverDeletesTxt(t *testing.T) {
	for _, importTxt := range []bool{false, true} {
		t.Run(fmt.Sprintf("import_txt=%t", importTxt), func(t *testing.T) {
			imports := 0
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				imports++
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"items":[{"id":"1"}]}`))
			}))
			defer target.Close()

			dir := t.TempDir()
			f := filepath.Join(dir, "README.txt")
			const content = "My notes, see https://example.com/manual"
			if err := os.WriteFile(f, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}

			opts := watchOptions{dir: dir, deleteAfter: true, importTxt: importTxt}
			w := newTestWatcher(t, opts, target.URL)
			for i := range 2 { // the kept file must not be imported again
				scanAt(t, w, time.Now().Add(time.Duration(i)*time.Hour))
			}

			want := 0
			if importTxt {
				want = 1
			}
			if imports != want {
				t.Errorf("imports = %d, want %d", imports, want)
			}
			if got, err := os.ReadFile(f); err != nil || string(got) != content {
				t.Errorf("README.txt = %q, %v; want it untouched", got, err)
			}
		})
	}
}

func TestApplyTxtFlag(t *testing.T) {
	cases := []struct {
		args       []string
		file, want bool
	}{
		{nil, false, false},
		{nil, true, true},
		{[]string{"-import-txt"}, false, true},
		{[]string{"-import-txt=false"}, true, false},
	}
	for _, c := range cases {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		fs.Bool(txtFlag, false, txtFlagUsage)
		if err := fs.Parse(c.args); err != nil {
			t.Fatal(err)
		}
		cfg := &Config{ImportTxt: c.file}
		applyTxtFlag(fs, cfg)
		if cfg.ImportTxt != c.want {
			t.Errorf("args %v, file %t: ImportTxt = %t, want %t", c.args, c.file, cfg.ImportTxt, c.want)
		}
	}
}

// importServer answers imports with the given status and counts them. A
// status of 0 drops the connection without an answer; the counters are
// atomic because nothing else orders the handler and the test then.
func importServer(t *testing.T, status, imports *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		imports.Add(1)
		code := int(status.Load())
		if code == 0 {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"items":[{"id":"1"}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestScan_RetriesTemporaryFailuresOnly(t *testing.T) {
	cases := []struct {
		name   string
		status int32
		retry  bool
	}{
		{"no answer", 0, true},
		{"restarting behind a proxy", http.StatusBadGateway, true},
		{"rate limited", http.StatusTooManyRequests, true},
		{"broken container", http.StatusBadRequest, false},
		{"too large", http.StatusRequestEntityTooLarge, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var status, imports atomic.Int32
			status.Store(c.status)
			srv := importServer(t, &status, &imports)
			dir := t.TempDir()
			f := filepath.Join(dir, "links.dlc")
			if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			w := newTestWatcher(t, watchOptions{dir: dir, deleteAfter: true}, srv.URL)

			start := time.Now()
			scanAt(t, w, start)
			scanAt(t, w, start.Add(retryBase-time.Second))
			if got := imports.Load(); got != 1 {
				t.Fatalf("imports before the retry delay = %d, want 1", got)
			}

			status.Store(http.StatusCreated)
			scanAt(t, w, start.Add(retryBase))
			_, err := os.Stat(f)
			got := imports.Load()
			if c.retry && (got != 2 || !os.IsNotExist(err)) {
				t.Errorf("imports = %d, stat err = %v; want a successful retry", got, err)
			}
			if !c.retry && (got != 1 || err != nil) {
				t.Errorf("imports = %d, stat err = %v; want the file left alone", got, err)
			}
		})
	}
}

func TestRetryDelay_GrowsUpToMaximum(t *testing.T) {
	if got := retryDelay(0); got != retryBase {
		t.Errorf("retryDelay(0) = %v", got)
	}
	if got := retryDelay(1); got != 2*retryBase {
		t.Errorf("retryDelay(1) = %v", got)
	}
	if got := retryDelay(1_000_000); got != retryMax {
		t.Errorf("retryDelay(1000000) = %v, want %v", got, retryMax)
	}
}

// After a 401 the file waits for a new login and is then imported without
// restarting the watcher.
func TestScan_ImportsAfterNewLogin(t *testing.T) {
	imports, rejected := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fresh" {
			rejected++
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		imports++
		_, _ = w.Write([]byte(`{"items":[{"id":"1"}]}`))
	}))
	defer srv.Close()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "links.dlc"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := newTestWatcher(t, watchOptions{dir: dir}, srv.URL)
	start := time.Now()
	scanAt(t, w, start)
	scanAt(t, w, start.Add(time.Hour))
	if rejected != 1 || imports != 0 {
		t.Fatalf("rejected = %d, imports = %d; want one attempt with the old login", rejected, imports)
	}

	saveTestToken(t, "fresh")
	scanAt(t, w, start.Add(time.Hour))
	if imports != 1 {
		t.Errorf("imports after the new login = %d, want 1", imports)
	}
}

func TestWaitForSession(t *testing.T) {
	withIsolatedHome(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan bool, 1)
	go func() { done <- waitForSession(ctx, time.Millisecond, discardLogger()) }()
	select {
	case <-done:
		t.Fatal("returned without a login")
	case <-time.After(50 * time.Millisecond):
	}
	saveTestToken(t, "tok")
	select {
	case ok := <-done:
		if !ok {
			t.Error("reported no session after the login")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not notice the login")
	}

	withIsolatedHome(t)
	cancel()
	if waitForSession(ctx, time.Millisecond, discardLogger()) {
		t.Error("reported a session although cancelled without one")
	}
}
