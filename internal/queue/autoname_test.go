package queue

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fileIDServer serves files at /file/<id> whose real name is known only
// from Content-Disposition, like hoster links that carry just a file ID.
func fileIDServer(t *testing.T, names map[string]string, content []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := names[filepath.Base(r.URL.Path)]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(content)))
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(content)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAddLinks_ProvisionalNameTakesReleaseName(t *testing.T) {
	content := []byte("part data")
	srv := fileIDServer(t, map[string]string{
		"id1": "Some.Release.2026.part1.rar",
		"id2": "Some.Release.2026.part2.rar",
	}, content)
	mgr, baseDir := newTestManager(t, newTestStore(t), Config{ParallelFiles: 1, PollInterval: 20 * time.Millisecond})

	res, err := mgr.AddLinks([]LinkInput{{URL: srv.URL + "/file/id1"}, {URL: srv.URL + "/file/id2"}},
		"site.example", AddOptions{ProvisionalName: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Packages) != 1 || !res.Packages[0].AutoName {
		t.Fatalf("packages = %+v, want one AutoName package", res.Packages)
	}
	pkgID := res.Packages[0].ID

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	for _, it := range res.Items {
		waitForState(t, mgr, it.ID, StateDone, 3*time.Second)
	}

	pkg := mgr.packageSnapshot(pkgID)
	if pkg == nil || pkg.Name != "Some.Release.2026" || pkg.AutoName {
		t.Fatalf("package = %+v, want name Some.Release.2026 without AutoName", pkg)
	}
	for _, n := range []string{"Some.Release.2026.part1.rar", "Some.Release.2026.part2.rar"} {
		if _, err := os.Stat(filepath.Join(baseDir, "Some.Release.2026", n)); err != nil {
			t.Errorf("%s not in the release folder: %v", n, err)
		}
	}
}

func TestAddLinks_ExplicitNameIsKept(t *testing.T) {
	mgr, _ := newTestManager(t, newTestStore(t), Config{})
	res, err := mgr.AddLinks([]LinkInput{{URL: "https://example.com/a.iso"}, {URL: "https://example.com/b.iso"}},
		"isos", AddOptions{StartPaused: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Packages[0].AutoName {
		t.Error("a name the caller chose must not be replaced")
	}
}

func TestAddLinks_ProvisionalNameNotUsedForArchiveRelease(t *testing.T) {
	mgr, _ := newTestManager(t, newTestStore(t), Config{})
	res, err := mgr.AddLinks([]LinkInput{rg("Movie.2026.part1.rar"), rg("Movie.2026.part2.rar")},
		"site.example", AddOptions{StartPaused: true, ProvisionalName: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Packages) != 1 || res.Packages[0].Name != "Movie.2026" || res.Packages[0].AutoName {
		t.Fatalf("packages = %+v, want Movie.2026", res.Packages)
	}
}

func TestRenamePackage_ClearsAutoName(t *testing.T) {
	mgr, _ := newTestManager(t, newTestStore(t), Config{})
	res, err := mgr.AddLinks([]LinkInput{{URL: "https://example.com/a.iso"}, {URL: "https://example.com/b.iso"}},
		"", AddOptions{StartPaused: true})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Packages[0].AutoName {
		t.Fatal(`"Links <date>" package should be AutoName`)
	}
	pkg, err := mgr.RenamePackage(res.Packages[0].ID, "mine")
	if err != nil {
		t.Fatal(err)
	}
	if pkg.AutoName {
		t.Error("a manual rename must keep the user's name")
	}
}

func TestReleaseName(t *testing.T) {
	cases := map[string]string{
		"Some.Release.2026.part3.rar": "Some.Release.2026",
		"Some.Release.2026.mkv":       "Some.Release.2026",
		"":                            "",
	}
	for in, want := range cases {
		if got := releaseName(in); got != want {
			t.Errorf("releaseName(%q) = %q, want %q", in, got, want)
		}
	}
}
