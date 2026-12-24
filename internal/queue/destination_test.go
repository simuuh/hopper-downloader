package queue

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// gatedServer serves every /file/<id> as "movie.mkv"; the second half of the body
// follows only once release is closed, so that runs overlap for sure.
type gatedServer struct {
	*httptest.Server
	release chan struct{}
	started atomic.Int32 // GET requests that reached the body
}

func newGatedServer(t *testing.T, files map[string][]byte) *gatedServer {
	t.Helper()
	s := &gatedServer{release: make(chan struct{})}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		content, ok := files[path.Base(r.URL.Path)]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Disposition", `attachment; filename="movie.mkv"`)
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		if r.Method == http.MethodHead {
			return
		}
		if r.Header.Get("Range") == "bytes=0-0" { // the downloader's probe
			return
		}
		s.started.Add(1)
		_, _ = w.Write(content[:len(content)/2])
		w.(http.Flusher).Flush()
		select {
		case <-s.release:
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write(content[len(content)/2:])
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *gatedServer) waitStarted(t *testing.T, n int32) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); s.started.Load() < n; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d transfers started, want %d", s.started.Load(), n)
		}
	}
}

func wantContent(t *testing.T, file string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s holds other bytes than expected (%d, want %d)", filepath.Base(file), len(got), len(want))
	}
}

func startTwoRuns(t *testing.T) *Manager {
	t.Helper()
	mgr, _ := newTestManager(t, newTestStore(t), Config{ParallelFiles: 2, PollInterval: 10 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	mgr.Start(ctx)
	return mgr
}

func addLink(t *testing.T, mgr *Manager, url string) *Item {
	t.Helper()
	it, err := mgr.addItem("", url, AddOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return it
}

func TestSameName_DifferentFilesBothSurvive(t *testing.T) {
	a, b := bytes.Repeat([]byte("A"), 300_000), bytes.Repeat([]byte("B"), 500_000)
	srv := newGatedServer(t, map[string][]byte{"a": a, "b": b})
	mgr := startTwoRuns(t)

	first := addLink(t, mgr, srv.URL+"/file/a")
	srv.waitStarted(t, 1)
	second := addLink(t, mgr, srv.URL+"/file/b")
	srv.waitStarted(t, 2) // both transfers run at the same time
	close(srv.release)
	waitForState(t, mgr, first.ID, StateDone, 5*time.Second)
	if it := waitForState(t, mgr, second.ID, StateDone, 5*time.Second); it.Filename != "movie (2).mkv" {
		t.Errorf("second item's name = %q", it.Filename)
	}
	wantContent(t, filepath.Join(mgr.engine.BaseDir(), "movie.mkv"), a)
	wantContent(t, filepath.Join(mgr.engine.BaseDir(), "movie (2).mkv"), b)
}

// The larger file must not replace the finished smaller one.
func TestSameName_FinishedFileIsKept(t *testing.T) {
	a, b := bytes.Repeat([]byte("A"), 300_000), bytes.Repeat([]byte("B"), 500_000)
	srv := newGatedServer(t, map[string][]byte{"a": a, "b": b})
	close(srv.release)
	mgr := startTwoRuns(t)
	waitForState(t, mgr, addLink(t, mgr, srv.URL+"/file/a").ID, StateDone, 5*time.Second)
	waitForState(t, mgr, addLink(t, mgr, srv.URL+"/file/b").ID, StateDone, 5*time.Second)
	wantContent(t, filepath.Join(mgr.engine.BaseDir(), "movie.mkv"), a)
	wantContent(t, filepath.Join(mgr.engine.BaseDir(), "movie (2).mkv"), b)
}

func TestSameName_MirrorWaitsAndIsNotDownloadedAgain(t *testing.T) {
	content := bytes.Repeat([]byte("A"), 300_000)
	srv := newGatedServer(t, map[string][]byte{"a": content, "b": content})
	mgr := startTwoRuns(t)
	first := addLink(t, mgr, srv.URL+"/file/a")
	srv.waitStarted(t, 1)
	second := addLink(t, mgr, srv.URL+"/file/b")
	waitUntilWaiting(t, mgr, second.ID)
	close(srv.release)
	waitForState(t, mgr, first.ID, StateDone, 5*time.Second)
	waitForState(t, mgr, second.ID, StateDone, 5*time.Second)
	wantContent(t, filepath.Join(mgr.engine.BaseDir(), "movie.mkv"), content)
	if n := srv.started.Load(); n != 1 {
		t.Errorf("%d transfers, want 1", n)
	}
	if entries, _ := os.ReadDir(mgr.engine.BaseDir()); len(entries) != 1 {
		t.Errorf("downloads folder holds %d entries, want 1", len(entries))
	}
}

// If the first mirror goes away, the waiting one takes over the path.
func TestSameName_MirrorTakesOver(t *testing.T) {
	a, b := bytes.Repeat([]byte("A"), 300_000), bytes.Repeat([]byte("B"), 300_000)
	srv := newGatedServer(t, map[string][]byte{"a": a, "b": b})
	mgr := startTwoRuns(t)
	first := addLink(t, mgr, srv.URL+"/file/a")
	srv.waitStarted(t, 1)
	second := addLink(t, mgr, srv.URL+"/file/b")
	waitUntilWaiting(t, mgr, second.ID)
	if err := mgr.Pause(first.ID); err != nil {
		t.Fatal(err)
	}
	srv.waitStarted(t, 2)
	close(srv.release)
	waitForState(t, mgr, second.ID, StateDone, 5*time.Second)
	wantContent(t, filepath.Join(mgr.engine.BaseDir(), "movie.mkv"), b)

	if err := mgr.Resume(first.ID); err != nil {
		t.Fatal(err)
	}
	waitForState(t, mgr, first.ID, StateDone, 5*time.Second)
	wantContent(t, filepath.Join(mgr.engine.BaseDir(), "movie.mkv"), b)
}

// Removing an item that shares its path with a running one must not take
// the running one's partial file away.
func TestSameName_CancelWaitingKeepsRunningTransfer(t *testing.T) {
	content := bytes.Repeat([]byte("A"), 300_000)
	srv := newGatedServer(t, map[string][]byte{"a": content, "b": content})
	mgr := startTwoRuns(t)
	first := addLink(t, mgr, srv.URL+"/file/a")
	srv.waitStarted(t, 1)
	second, err := mgr.addItem("", srv.URL+"/file/b", AddOptions{Filename: "movie.mkv"})
	if err != nil {
		t.Fatal(err)
	}
	waitUntilWaiting(t, mgr, second.ID)
	if err := mgr.Cancel(second.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(mgr.engine.BaseDir(), "movie.mkv.part")); err != nil {
		t.Errorf("partial file of the running transfer: %v", err)
	}
	close(srv.release)
	waitForState(t, mgr, first.ID, StateDone, 5*time.Second)
	wantContent(t, filepath.Join(mgr.engine.BaseDir(), "movie.mkv"), content)
}

func waitUntilWaiting(t *testing.T, mgr *Manager, id string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		mgr.mu.RLock()
		_, waiting := mgr.waitingFor[id]
		mgr.mu.RUnlock()
		if waiting {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("item never waited for the other run")
		}
	}
}

func TestNumberedName(t *testing.T) {
	for name, want := range map[string]string{
		"movie.mkv":          "movie (2).mkv",
		"movie":              "movie (2)",
		"example.part01.rar": "example (2).part01.rar",
		"example.7z.003":     "example (2).7z.003",
		"example.tar.gz":     "example (2).tar.gz",
	} {
		if got := numberedName(name, 2); got != want {
			t.Errorf("numberedName(%q) = %q, want %q", name, got, want)
		}
		if got := numberedName(name, 1); got != name {
			t.Errorf("numberedName(%q, 1) = %q", name, got)
		}
	}
	long := strings.Repeat("ü", 118) + ".mkv" // 240 bytes, the limit
	got := numberedName(long, 12)
	if !strings.HasSuffix(got, " (12).mkv") || len(got) > 240 {
		t.Errorf("numbered long name: %d bytes, %q", len(got), got[len(got)-12:])
	}
}

func TestDifferentSizes(t *testing.T) {
	for _, c := range []struct {
		a, b int64
		want bool
	}{{0, 100, false}, {100, 0, false}, {1000, 1000, false}, {1000, 1009, false}, {1000, 1100, true}, {1100, 1000, true}} {
		if got := differentSizes(c.a, c.b); got != c.want {
			t.Errorf("differentSizes(%d, %d) = %v", c.a, c.b, got)
		}
	}
}
