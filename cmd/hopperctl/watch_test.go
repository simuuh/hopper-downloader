package main

import (
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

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

func TestSeedSeen_RecordsExistingFilesOnly(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "old.dlc"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	seen := seedSeen(watchOptions{dir: dir})
	if !seen["old.dlc"] {
		t.Errorf("expected old.dlc to be seeded as seen")
	}
	if seen["notes.md"] {
		t.Errorf("notes.md should not be tracked (not an import candidate)")
	}
	if len(seen) != 1 {
		t.Errorf("seen = %v, want exactly 1 entry", seen)
	}
}

func TestScanOnce_ImportsNewFileAndSkipsSeeded(t *testing.T) {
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

	seen := map[string]bool{"already.txt": true}
	client := target.Client()

	if err := scanOnce(watchOptions{dir: dir, deleteAfter: true, importTxt: true}, seen, target.URL, "tok123", client, discardLogger()); err != nil {
		t.Fatal(err)
	}

	if gotFilename != "new.dlc" {
		t.Errorf("target saw filename %q, want new.dlc", gotFilename)
	}
	if gotAuth != "Bearer tok123" {
		t.Errorf("Authorization header = %q", gotAuth)
	}
	if !seen["new.dlc"] {
		t.Errorf("new.dlc should now be marked seen")
	}
	if _, err := os.Stat(newFile); !os.IsNotExist(err) {
		t.Errorf("new.dlc should have been deleted after import (delete_after=true), stat err = %v", err)
	}
	if _, err := os.Stat(seededFile); err != nil {
		t.Errorf("already-seeded file should be untouched: %v", err)
	}
}

func TestScanOnce_KeepsFileWhenDeleteAfterFalse(t *testing.T) {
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

	if err := scanOnce(watchOptions{dir: dir}, map[string]bool{}, target.URL, "tok", target.Client(), discardLogger()); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(f); err != nil {
		t.Errorf("file should still exist when delete_after=false: %v", err)
	}
}

func TestScanOnce_ImportFailureDoesNotDeleteFile(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer target.Close()

	dir := t.TempDir()
	f := filepath.Join(dir, "fail.dlc")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := scanOnce(watchOptions{dir: dir, deleteAfter: true}, map[string]bool{}, target.URL, "tok", target.Client(), discardLogger()); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(f); err != nil {
		t.Errorf("file should not be deleted on import failure: %v", err)
	}
}

// A text file that merely contains a URL must survive the watcher: by
// default it isn't even sent, and with import_txt it is imported but kept.
func TestScanOnce_NeverDeletesTxt(t *testing.T) {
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
			seen := map[string]bool{}
			for range 2 { // the kept file must not be imported again
				if err := scanOnce(opts, seen, target.URL, "tok", target.Client(), discardLogger()); err != nil {
					t.Fatal(err)
				}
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
