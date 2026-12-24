package extract

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// need7z returns an Extractor using the real 7-Zip, which also builds the
// test archives; without one installed the test is skipped.
func need7z(t *testing.T) (*Extractor, string) {
	t.Helper()
	e := &Extractor{}
	bin, err := e.sevenZip()
	if err != nil {
		t.Skip(err)
	}
	// Archive passwords and names below aren't ASCII, see docker/Dockerfile.
	t.Setenv("LC_ALL", "C.UTF-8")
	return e, bin
}

// make7z packs files (name → content) into dir/name with extra switches.
func make7z(t *testing.T, bin, dir, name string, files map[string][]byte, switches ...string) string {
	t.Helper()
	src := t.TempDir()
	for f, content := range files {
		p := filepath.Join(src, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	archive := filepath.Join(dir, name)
	args := append([]string{"a", "-bso0", "-bsp0"}, switches...)
	cmd := exec.Command(bin, append(args, archive, ".")...) //nolint:gosec // G204: test
	cmd.Dir = src
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v: %s", name, err, out)
	}
	return archive
}

func wantFile(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s: wrong content (%d bytes, want %d)", filepath.Base(path), len(got), len(want))
	}
}

// wantOnly fails unless dir holds exactly names.
func wantOnly(t *testing.T, dir string, names ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if strings.Join(got, "|") != strings.Join(names, "|") {
		t.Errorf("directory holds %q, want %q", got, names)
	}
}

func TestExtract7z_ReplacesFilesAndReportsProgress(t *testing.T) {
	e, bin := need7z(t)
	dir := t.TempDir()
	archive := make7z(t, bin, dir, "example.7z", map[string][]byte{"a.txt": []byte("new"), "sub/b ü.txt": []byte("b")})
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	last := 0
	res, err := e.Extract(context.Background(), archive, dir, "unused", nil, func(p int) { last = p })
	if err != nil {
		t.Fatal(err)
	}
	if len(res.ExtractedFiles) != 2 || res.PasswordUsed != "" {
		t.Errorf("result = %+v", res)
	}
	if last < 0 || last > 100 {
		t.Errorf("progress = %d", last)
	}
	wantFile(t, filepath.Join(dir, "a.txt"), []byte("new"))
	wantFile(t, filepath.Join(dir, "sub", "b ü.txt"), []byte("b"))
	wantOnly(t, dir, "a.txt", "example.7z", "sub")
}

func TestExtract7z_SplitWithEncryptedNames(t *testing.T) {
	e, bin := need7z(t)
	dir := t.TempDir()
	content := bytes.Repeat([]byte("0123456789"), 5000)
	pw := "pä ss1"
	archive := make7z(t, bin, dir, "example.7z", map[string][]byte{"a.bin": content}, "-mx0", "-v20k", "-mhe=on", "-p"+pw)
	out := filepath.Join(t.TempDir(), "out")
	res, err := e.Extract(context.Background(), archive+".001", out, "wrong", []string{"also wrong", pw}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.PasswordUsed != pw {
		t.Errorf("PasswordUsed = %q", res.PasswordUsed)
	}
	wantFile(t, filepath.Join(out, "a.bin"), content)

	if err := os.Remove(archive + ".002"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Extract(context.Background(), archive+".001", out, pw, nil, nil); err == nil {
		t.Error("extracted although a volume is missing")
	}
}

// A stored (uncompressed) file is written in full before its checksum
// shows that the password was wrong.
func TestExtract7z_WrongPasswordLeavesNothingBehind(t *testing.T) {
	e, bin := need7z(t)
	dir := t.TempDir()
	archive := make7z(t, bin, dir, "example.7z", map[string][]byte{"a.txt": []byte("secret")}, "-mx0", "-pright")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := e.Extract(context.Background(), archive, dir, "wrong", nil, nil)
	if !errors.Is(err, ErrAllPasswordsFailed) {
		t.Errorf("err = %v, want ErrAllPasswordsFailed", err)
	}
	wantFile(t, filepath.Join(dir, "a.txt"), []byte("mine"))
	wantOnly(t, dir, "a.txt", "example.7z")
}

func TestExtract7z_Limits(t *testing.T) {
	e, bin := need7z(t)
	dir := t.TempDir()
	archive := make7z(t, bin, dir, "example.7z", map[string][]byte{"zeros": make([]byte, 4<<20), "b": nil})
	e.minBudget = 1 << 20
	if _, err := e.Extract(context.Background(), archive, dir, "", nil, nil); !errors.Is(err, ErrTooLarge) {
		t.Errorf("err = %v, want ErrTooLarge", err)
	}
	e.minBudget, e.maxEntries = 0, 1
	if _, err := e.Extract(context.Background(), archive, dir, "", nil, nil); !errors.Is(err, ErrTooManyEntries) {
		t.Errorf("err = %v, want ErrTooManyEntries", err)
	}
	wantOnly(t, dir, "example.7z")
}

func TestExtract7z_RefusesOtherFormats(t *testing.T) {
	e, bin := need7z(t)
	dir := t.TempDir()
	zip := make7z(t, bin, dir, "example.zip", map[string][]byte{"a.txt": []byte("a")}, "-tzip")
	archive := filepath.Join(dir, "example.7z")
	if err := os.Rename(zip, archive); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Extract(context.Background(), archive, dir, "", nil, nil); err == nil {
		t.Error("extracted a zip named .7z")
	}
	wantOnly(t, dir, "example.7z")
}

func TestExtract7z_RefusesSymlinks(t *testing.T) {
	e, bin := need7z(t)
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks needs extra rights on Windows")
	}
	src, dir := t.TempDir(), t.TempDir()
	// A target inside the archive: newer versions of 7-Zip refuse others
	// themselves.
	if err := os.Symlink("a.txt", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "example.7z")
	cmd := exec.Command(bin, "a", "-snl", archive, ".") //nolint:gosec // G204: test
	cmd.Dir = src
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if _, err := e.Extract(context.Background(), archive, dir, "", nil, nil); !errors.Is(err, ErrUnsafeEntry) {
		t.Errorf("err = %v, want ErrUnsafeEntry", err)
	}
	wantOnly(t, dir, "example.7z")
}

func TestExtract7z_MissingBinary(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := (&Extractor{}).Extract(context.Background(), "example.7z", t.TempDir(), "", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "no 7-Zip binary found") {
		t.Errorf("err = %v", err)
	}
}

func TestListing(t *testing.T) {
	l := &listing{budget: 10, maxEntries: 2}
	// Split anywhere, CRLF, no size, a name that looks like a property.
	for _, chunk := range []string{"Pa", "th = Size = 99\r\nSi", "ze = 7\r\nEncrypted = -\r\n\r\nPath = b\nSize = \nEncrypted = +\n"} {
		if _, err := l.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	if l.entries != 2 || l.budget != 3 || !l.encrypted {
		t.Errorf("listing = %+v", l)
	}
	if _, err := l.Write([]byte("Size = 4\n")); !errors.Is(err, ErrTooLarge) {
		t.Errorf("err = %v, want ErrTooLarge", err)
	}
	if _, err := (&listing{}).Write(make([]byte, maxListingLine+1)); err == nil {
		t.Error("endless line accepted")
	}
}
