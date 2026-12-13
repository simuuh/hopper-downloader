package queue

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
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
	placeholder := res.Packages[0].ID

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	for _, it := range res.Items {
		waitForState(t, mgr, it.ID, StateDone, 3*time.Second)
	}

	if mgr.packageSnapshot(placeholder) != nil {
		t.Error("the emptied placeholder package should be gone")
	}
	pkgs := packageNamesOf(mgr)
	if len(pkgs) != 1 || pkgs[0] != "Some.Release.2026" {
		t.Fatalf("packages = %v, want [Some.Release.2026]", pkgs)
	}
	for _, n := range []string{"Some.Release.2026.part1.rar", "Some.Release.2026.part2.rar"} {
		if _, err := os.Stat(filepath.Join(baseDir, "Some.Release.2026", n)); err != nil {
			t.Errorf("%s not in the release folder: %v", n, err)
		}
	}
}

// One submission, several releases, only file IDs in the URLs: every
// release ends up in a package and folder of its own.
func TestPlaceByRelease_SplitsReleases(t *testing.T) {
	srv := fileIDServer(t, map[string]string{
		"id1": "Release.A.2026.part1.rar",
		"id2": "Release.B.2026.part1.rar",
		"id3": "Release.A.2026.part2.rar",
		"id4": "Clip.2026.mkv",
	}, []byte("data"))
	mgr, baseDir := newTestManager(t, newTestStore(t), Config{ParallelFiles: 2, PollInterval: 20 * time.Millisecond})

	var links []LinkInput
	for _, id := range []string{"id1", "id2", "id3", "id4"} {
		links = append(links, LinkInput{URL: srv.URL + "/file/" + id})
	}
	res, err := mgr.AddLinks(links, "site.example", AddOptions{ProvisionalName: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	for _, it := range res.Items {
		waitForState(t, mgr, it.ID, StateDone, 3*time.Second)
	}

	got := packageNamesOf(mgr)
	want := []string{"Clip.2026", "Release.A.2026", "Release.B.2026"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("packages = %v, want %v", got, want)
	}
	for _, f := range []string{
		"Release.A.2026/Release.A.2026.part1.rar",
		"Release.A.2026/Release.A.2026.part2.rar",
		"Release.B.2026/Release.B.2026.part1.rar",
		"Clip.2026/Clip.2026.mkv",
	} {
		if _, err := os.Stat(filepath.Join(baseDir, filepath.FromSlash(f))); err != nil {
			t.Errorf("%s missing: %v", f, err)
		}
	}
}

// A package split from a placeholder waits for the placeholder's unnamed
// items before extracting: one of them may be its next part.
func TestPlaceByRelease_ExtractWaitsForPlaceholderItems(t *testing.T) {
	srv := fileIDServer(t, map[string]string{
		"id1": "Release.A.2026.part1.rar",
		"id2": "Release.A.2026.part2.rar",
	}, []byte("data"))
	fe := &fakeExtractor{}
	mgr, _ := newExtractTestManager(t, fe, &fakeExtractSettings{enabled: true}, 1)

	res, err := mgr.AddLinks([]LinkInput{{URL: srv.URL + "/file/id1"}, {URL: srv.URL + "/file/id2"}},
		"site.example", AddOptions{ProvisionalName: true, StartPaused: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	if err := mgr.Resume(res.Items[0].ID); err != nil {
		t.Fatal(err)
	}
	first := waitForState(t, mgr, res.Items[0].ID, StateDone, 3*time.Second)
	if first.Filename != "Release.A.2026.part1.rar" {
		t.Fatalf("Filename = %q", first.Filename)
	}
	time.Sleep(100 * time.Millisecond)
	if fe.callCount() != 0 {
		t.Fatalf("extracted while part 2 was still unnamed in the placeholder")
	}

	if err := mgr.Resume(res.Items[1].ID); err != nil {
		t.Fatal(err)
	}
	waitForItemExtractState(t, mgr, first.ID, ExtractStateExtracted)
	if fe.callCount() != 1 {
		t.Errorf("extractor called %d times, want 1", fe.callCount())
	}
}

func packageNamesOf(mgr *Manager) []string {
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	var out []string
	for _, p := range mgr.packages {
		out = append(out, p.Name)
	}
	sort.Strings(out)
	return out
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
