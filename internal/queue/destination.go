package queue

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/simuuh/hopper-downloader/internal/extract"
	"github.com/simuuh/hopper-downloader/internal/pathsafe"
	"github.com/simuuh/hopper-downloader/plugins"
)

// destination is the file a run writes to, see claimDestination.
type destination struct {
	key  string // destinationKey of the path; "" until claimed
	size int64  // as reported by the hoster, 0 = unknown
}

// destinationKey identifies a download path. Case is ignored: on Windows,
// macOS and many network shares, names that differ only in case are the
// same file.
func destinationKey(relPath string) string { return strings.ToLower(relPath) }

// claimDestination reserves the path local downloads to for run h and
// returns it. Two transfers must never write to one path: they would share
// the .part file and mix their contents. Names are often known only once
// the hoster resolved the link, so this can't be settled when links are
// added.
//
// A path in use by another item is handled by what the hoster says about
// the size:
//   - Different sizes mean different files. The item gets a numbered name
//     ("movie (2).mkv"), stored on it so that retries keep using it. This
//     also protects the finished file, and the partial one of a paused or
//     failed item.
//   - Otherwise it is taken for the same file from another mirror, as
//     AddLinks does for equal names. While the other run is active, the
//     item goes back to the queue until that run has ended (ok is false).
//     Then the finished file is found and not downloaded again — or, if
//     the other mirror failed, this one takes over.
//
// The reservation ends with the run: it lives in the run's handle.
func (m *Manager) claimDestination(h *runHandle, local *Item, info *plugins.FileInfo) (relPath string, ok bool) {
	m.mu.Lock()
	it, exists := m.items[local.ID]
	if !exists { // cancelled meanwhile
		m.mu.Unlock()
		return "", false
	}
	name := it.Filename
	if name == "" {
		name = info.Name
	}
	name = pathsafe.SanitizeFilename(name)

	m.activeMu.Lock()
	var candidate, waitKey string
	for n := 1; ; n++ {
		candidate = numberedName(name, n)
		relPath = m.joinPackageDir(it.PackageID, candidate)
		key := destinationKey(relPath)
		taken, busy := m.destinationTakenLocked(it.ID, key, info.Size)
		if taken {
			continue
		}
		if busy {
			waitKey = key
		} else {
			h.dest = destination{key: key, size: info.Size}
		}
		break
	}
	m.activeMu.Unlock()

	if waitKey != "" {
		m.mu.Unlock()
		m.finishWithIntentCheck(h, local.ID, func() { m.waitForDestination(local.ID, waitKey) })
		return "", false
	}
	if candidate == name {
		m.mu.Unlock()
		return relPath, true
	}
	it.Filename = candidate
	it.UpdatedAt = time.Now()
	if err := m.store.PutItem(it); err != nil {
		m.log.Error("queue: persist item", "item_id", it.ID, "error", err)
	}
	cp := *it
	m.mu.Unlock()
	local.Filename = candidate
	m.log.Info("queue: another file has this name, saving under a new one", "item_id", cp.ID, "file", name, "new_name", candidate)
	m.publishItem(&cp)
	return relPath, true
}

// destinationTakenLocked reports whether the path key belongs to a
// different file (taken) or to an active run of what may be the same file
// (busy). size is what the hoster reports for item id. Caller holds m.mu
// and m.activeMu.
func (m *Manager) destinationTakenLocked(id, key string, size int64) (taken, busy bool) {
	for other, h := range m.active {
		if other == id || h.dest.key != key {
			continue
		}
		if differentSizes(h.dest.size, size) {
			return true, false
		}
		busy = true
	}
	if busy {
		return false, true
	}
	for _, other := range m.items {
		if other.ID == id || other.Filename == "" || (other.State != StateDone && other.Downloaded == 0) {
			continue
		}
		if differentSizes(other.Size, size) && destinationKey(m.relPathLocked(other)) == key {
			return true, false
		}
	}
	return false, false
}

// differentSizes reports whether two reported sizes can't belong to the
// same file. Hoster APIs may round, hence the 1% tolerance the downloader
// allows as well; an unknown size (0) proves nothing.
func differentSizes(a, b int64) bool {
	if a <= 0 || b <= 0 {
		return false
	}
	return max(a, b)-min(a, b) > max(a, b)/100
}

// waitForDestination puts item id back into the queue; pickNext passes
// over it while an active run writes to key.
func (m *Manager) waitForDestination(id, key string) {
	m.mu.Lock()
	it, ok := m.items[id]
	if !ok {
		m.mu.Unlock()
		return
	}
	m.waitingFor[id] = key
	it.State = StateQueued
	it.Speed = 0
	it.UpdatedAt = time.Now()
	if err := m.store.PutItem(it); err != nil {
		m.log.Error("queue: persist item", "item_id", id, "error", err)
	}
	cp := *it
	m.mu.Unlock()
	m.log.Info("queue: the same file is already being downloaded from another link, waiting for it", "item_id", id)
	m.publishItem(&cp)
}

// destinationBusyLocked reports whether an active run writes to key.
// Caller holds m.activeMu.
func (m *Manager) destinationBusyLocked(key string) bool {
	for _, h := range m.active {
		if h.dest.key == key {
			return true
		}
	}
	return false
}

// numberedName returns name for n = 1 and "name (n)" with its extension
// kept for n > 1. In an archive part the number goes before the part
// suffix ("movie (2).part1.rar"), so renamed parts still form a set. The
// stem is shortened if the result would be too long for a file name.
func numberedName(name string, n int) string {
	if n == 1 {
		return name
	}
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	if extract.IsArchive(name) {
		stem = extract.GroupBase(name)
	}
	suffix := fmt.Sprintf(" (%d)%s", n, name[len(stem):])
	runes := []rune(stem)
	for len(runes) > 1 && pathsafe.SanitizeFilename(string(runes)+suffix) != string(runes)+suffix {
		runes = runes[:len(runes)-1]
	}
	return string(runes) + suffix
}
