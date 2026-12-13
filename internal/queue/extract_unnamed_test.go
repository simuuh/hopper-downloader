package queue

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/simuuh/hopper-downloader/internal/downloader"
)

// setupUnnamedWait puts two finished parts of one archive and one queued
// item without a known file name into package pkg1, with the parts on
// disk, and returns the manager, the downloads dir, the first part and
// the unnamed item.
func setupUnnamedWait(t *testing.T, fe *fakeExtractor) (*Manager, string, *Item, *Item) {
	t.Helper()
	mgr, baseDir := newExtractTestManager(t, fe, &fakeExtractSettings{enabled: true}, 1)
	first := &Item{ID: newID(), PackageID: "pkg1", Filename: "archive.part1.rar"}
	second := &Item{ID: newID(), PackageID: "pkg1", Filename: "archive.part2.rar"}
	for _, it := range []*Item{first, second} {
		injectDoneItem(t, mgr, it)
		if err := os.WriteFile(filepath.Join(baseDir, it.Filename), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	unnamed := &Item{ID: newID(), PackageID: "pkg1", URL: "https://hoster.example/file/0a1b2c3d"}
	injectDoneItem(t, mgr, unnamed)
	mgr.mu.Lock()
	mgr.items[unnamed.ID].State = StateQueued
	mgr.mu.Unlock()
	return mgr, baseDir, first, unnamed
}

func TestMaybeExtract_WaitsForUnnamedItems(t *testing.T) {
	fe := &fakeExtractor{}
	mgr, _, first, _ := setupUnnamedWait(t, fe)

	mgr.maybeExtract(first)

	time.Sleep(50 * time.Millisecond)
	if fe.callCount() != 0 {
		t.Fatalf("extractor called %d times while an item with unknown name is unfinished, want 0", fe.callCount())
	}
	if got, _ := mgr.Get(first.ID); got.ExtractState != ExtractStatePending {
		t.Errorf("ExtractState = %q, want %q", got.ExtractState, ExtractStatePending)
	}
}

// When the unnamed item turns out to be something else, its completion
// must still start the archive that waited for it.
func TestComplete_UnnamedItemReleasesWaitingArchive(t *testing.T) {
	fe := &fakeExtractor{}
	mgr, baseDir, first, unnamed := setupUnnamedWait(t, fe)
	mgr.maybeExtract(first)

	other := filepath.Join(baseDir, "other.mkv")
	if err := os.WriteFile(other, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr.complete(unnamed.ID, &downloader.Result{Path: other, BytesWritten: 1})

	waitForItemExtractState(t, mgr, first.ID, ExtractStateExtracted)
	if fe.callCount() != 1 {
		t.Errorf("extractor called %d times, want 1", fe.callCount())
	}
}

func TestCancel_UnnamedItemReleasesWaitingArchive(t *testing.T) {
	fe := &fakeExtractor{}
	mgr, _, first, unnamed := setupUnnamedWait(t, fe)
	mgr.maybeExtract(first)

	if err := mgr.Cancel(unnamed.ID); err != nil {
		t.Fatal(err)
	}

	waitForItemExtractState(t, mgr, first.ID, ExtractStateExtracted)
}
