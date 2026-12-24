// Package extract handles automatic post-download archive extraction
// (see config.ExtractConfig): .zip and .tar.{gz,bz2} via the standard
// library, .rar — including multi-part sets — by shelling out to an
// external unrar binary (there is no maintained pure-Go RAR decoder;
// unrar's license permits redistribution of the binary but not of
// decompilation/reimplementation, which is why this isn't stdlib-only
// like the other two formats), .7z likewise through an external 7-Zip.
package extract

import (
	"archive/tar"
	"archive/zip"
	"compress/bzip2"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/simuuh/hopper-downloader/internal/pathsafe"
)

// ErrAllPasswordsFailed is returned when every candidate password (see
// Extractor.candidatePasswords) failed to open an encrypted RAR or 7z
// archive.
var ErrAllPasswordsFailed = errors.New("extract: no candidate password opened the archive")

// ErrUnsupportedFormat is returned by Extract for a filename Detect
// doesn't recognize.
var ErrUnsupportedFormat = errors.New("extract: unsupported archive format")

// ErrTooLarge is returned when a zip, tar or 7z archive expands beyond its
// size budget (see Extractor), the shape of a decompression bomb.
var ErrTooLarge = errors.New("extract: archive expands beyond the size limit")

// ErrTooManyEntries is returned when a zip, tar or 7z archive holds more
// entries than the limit (see Extractor).
var ErrTooManyEntries = errors.New("extract: archive has too many entries")

// Limits for zip, tar and 7z extraction. RAR goes through unrar, which is
// left to its own handling.
const (
	// defaultMaxRatio caps what an archive may expand to, as a multiple of
	// its own size. Downloads are mostly already compressed media (about
	// 1:1) or text (up to about 10:1); decompression bombs reach 1000:1
	// and more.
	defaultMaxRatio = 100
	// defaultMinBudget is the budget for archives too small for the ratio
	// to allow a sensible size.
	defaultMinBudget  = 1 << 30
	defaultMaxEntries = 100_000
	copyBufferSize    = 256 << 10
)

// Result summarizes a successful extraction.
type Result struct {
	// ExtractedFiles lists the full paths of every file written.
	ExtractedFiles []string
	// PasswordUsed is the password that worked, or "" if the archive
	// wasn't encrypted (true for every non-RAR result: archive/zip
	// can't open an encrypted zip at all, so a successful KindZip result
	// is never encrypted).
	PasswordUsed string
}

// Progress receives how far an extraction has got, in percent (0–100).
// It is called on the extracting goroutine, only when the value rises
// within one attempt; a RAR password retry starts again from 0. nil means
// the caller doesn't want progress.
type Progress func(percent int)

// Extractor performs extraction. UnrarPath is typically sourced from
// config.ExtractConfig; unlike a caller's password list (see Extract),
// it isn't meant to change live, so it's a plain field rather than a
// per-call parameter.
type Extractor struct {
	// UnrarPath is the unrar binary to invoke for .rar archives; "" is
	// treated as "unrar" (resolved via PATH).
	UnrarPath string
	// SevenZipPath is the 7-Zip binary for .7z archives; "" looks for
	// 7zz, 7z and 7za in PATH.
	SevenZipPath string

	// minBudget and maxEntries override the limits (0 = default);
	// tests use them to stay small.
	minBudget  int64
	maxEntries int
}

// Extract extracts the archive at srcPath into destDir (created if it
// doesn't exist). srcPath's filename (via Detect) selects zip/tar.gz/
// tar.bz2/rar/7z handling; for a multi-part RAR or 7z set, srcPath must be
// the first part (IsFirstPart) — the tool locates the remaining parts itself,
// as long as they're in the same directory as srcPath.
//
// pkgPassword, if non-empty, is tried first (see candidatePasswords),
// ahead of userPasswords. Neither
// has any effect on zip/tar.{gz,bz2}, which don't support
// extraction-time passwords in the standard library (an encrypted zip
// fails outright with a clear error rather than silently
// mis-extracting).
//
// progress, if non-nil, receives the extraction's progress (see
// Progress). For zip it is the bytes written against the entries'
// declared sizes, for tar the compressed bytes read against the
// archive's size, for RAR and 7z the percentage the tool prints itself; one
// that prints none leaves progress uncalled.
//
// userPasswords is a parameter rather than an Extractor field
// deliberately: it's sourced from live settings (PATCH
// /api/v1/settings' extract_passwords, see internal/settings), and a
// single shared *Extractor instance extracting more than one archive
// concurrently would otherwise need its own field mutated per call —
// racy for no benefit, when the caller already has the current value in
// hand at call time.
func (e *Extractor) Extract(ctx context.Context, srcPath, destDir, pkgPassword string, userPasswords []string, progress Progress) (*Result, error) {
	switch kind := Detect(filepath.Base(srcPath)); kind {
	case KindZip, KindTarGz, KindTarBz2:
		lim, err := e.limitsFor(ctx, srcPath)
		if err != nil {
			return nil, err
		}
		switch kind {
		case KindZip:
			return extractZip(lim, srcPath, destDir, progress)
		case KindTarGz:
			return extractTarGz(lim, srcPath, destDir, progress)
		default:
			return extractTarBz2(lim, srcPath, destDir, progress)
		}
	case KindRAR:
		return e.extractRAR(ctx, srcPath, destDir, candidatePasswords(pkgPassword, userPasswords), progress)
	case Kind7z:
		return e.extract7z(ctx, srcPath, destDir, candidatePasswords(pkgPassword, userPasswords), progress)
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedFormat, filepath.Base(srcPath))
	}
}

// candidatePasswords builds the try-order: no password first (most
// archives aren't encrypted — trying "" first, rather than jumping
// straight to a real candidate, keeps Result.PasswordUsed accurate for
// that common case instead of reporting some arbitrary password that
// was merely tried, not actually needed), then the package password,
// then userPasswords — de-duplicated after the leading "" (in first-occurrence order) so an
// entry appearing in more than one source is only ever attempted once.
func candidatePasswords(pkgPassword string, userPasswords []string) []string {
	seen := map[string]bool{"": true}
	out := []string{""}
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	add(pkgPassword)
	for _, p := range userPasswords {
		add(p)
	}
	return out
}

// limits tracks one zip/tar extraction against its context, its
// remaining size budget and its entry count.
type limits struct {
	ctx        context.Context
	left       int64
	entries    int
	maxEntries int
	// written, if non-nil, counts the bytes copy writes (zip progress).
	written *meter
}

// meter turns a running byte count into Progress calls.
type meter struct {
	fn    Progress
	total int64
	done  int64
	last  int
}

// newMeter returns nil when there is nothing to report to or no total to
// measure against; a nil *meter ignores add.
func newMeter(fn Progress, total int64) *meter {
	if fn == nil || total <= 0 {
		return nil
	}
	return &meter{fn: fn, total: total}
}

func (m *meter) add(n int64) {
	if m == nil {
		return
	}
	m.done += n
	pct := int(min(m.done*100/m.total, 100))
	if pct > m.last {
		m.last = pct
		m.fn(pct)
	}
}

// countingReader feeds the bytes read through it into a meter.
type countingReader struct {
	r io.Reader
	m *meter
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.m.add(int64(n))
	return n, err
}

func (e *Extractor) limitsFor(ctx context.Context, srcPath string) (*limits, error) {
	info, err := os.Stat(srcPath)
	if err != nil {
		return nil, fmt.Errorf("extract: stat %q: %w", srcPath, err)
	}
	budget, maxEntries := e.budget(info.Size())
	return &limits{ctx: ctx, left: budget, maxEntries: maxEntries}, nil
}

// budget returns how many bytes and entries an archive of the given size
// may extract to.
func (e *Extractor) budget(archiveSize int64) (size int64, entries int) {
	size = e.minBudget
	if size <= 0 {
		size = defaultMinBudget
	}
	size = max(size, archiveSize*defaultMaxRatio)
	entries = e.maxEntries
	if entries <= 0 {
		entries = defaultMaxEntries
	}
	return size, entries
}

// entry accounts for the next archive entry and reports whether
// extraction may go on.
func (l *limits) entry() error {
	if err := l.ctx.Err(); err != nil {
		return err
	}
	l.entries++
	if l.entries > l.maxEntries {
		return fmt.Errorf("%w (more than %d)", ErrTooManyEntries, l.maxEntries)
	}
	return nil
}

// copy writes src to the file dest, within the remaining budget and while
// the context lasts. A file it couldn't finish is removed.
func (l *limits) copy(dest string, src io.Reader) (err error) {
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("extract: create %q: %w", dest, err)
	}
	defer func() {
		if cerr := out.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("extract: write %q: %w", dest, cerr)
		}
		if err != nil {
			_ = os.Remove(dest)
		}
	}()

	buf := make([]byte, copyBufferSize)
	for {
		if err := l.ctx.Err(); err != nil {
			return err
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			if int64(n) > l.left {
				return ErrTooLarge
			}
			l.left -= int64(n)
			if _, err := out.Write(buf[:n]); err != nil {
				return fmt.Errorf("extract: write %q: %w", dest, err)
			}
			l.written.add(int64(n))
		}
		if errors.Is(rerr, io.EOF) {
			return nil
		}
		if rerr != nil {
			return fmt.Errorf("extract: read entry for %q: %w", dest, rerr)
		}
	}
}

func extractZip(lim *limits, srcPath, destDir string, progress Progress) (*Result, error) {
	r, err := zip.OpenReader(srcPath)
	if err != nil {
		return nil, fmt.Errorf("extract: open zip: %w", err)
	}
	defer func() { _ = r.Close() }()

	// The declared sizes can lie; meter caps at 100 and the size budget
	// in limits is what actually stops an oversized entry.
	var total int64
	for _, f := range r.File {
		if size := int64(f.UncompressedSize64); size > 0 { //nolint:gosec // G115: a size beyond int64 is a lie the cap handles
			total += size
		}
	}
	lim.written = newMeter(progress, total)

	var extracted []string
	for _, f := range r.File {
		if err := lim.entry(); err != nil {
			return nil, err
		}
		dest, err := pathsafe.SafeJoin(destDir, f.Name)
		if err != nil {
			return nil, fmt.Errorf("extract: zip entry %q: %w", f.Name, err)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(dest, 0o750); err != nil {
				return nil, fmt.Errorf("extract: create directory: %w", err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
			return nil, fmt.Errorf("extract: create directory: %w", err)
		}
		if err := writeZipEntry(lim, f, dest); err != nil {
			return nil, err
		}
		extracted = append(extracted, dest)
	}
	return &Result{ExtractedFiles: extracted}, nil
}

func writeZipEntry(lim *limits, f *zip.File, dest string) error {
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("extract: open zip entry %q: %w", f.Name, err)
	}
	defer func() { _ = rc.Close() }()
	return lim.copy(dest, rc)
}

func extractTarGz(lim *limits, srcPath, destDir string, progress Progress) (*Result, error) {
	f, err := openCounted(srcPath, progress)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("extract: gzip reader: %w", err)
	}
	defer func() { _ = gz.Close() }()
	return extractTar(lim, gz, destDir)
}

func extractTarBz2(lim *limits, srcPath, destDir string, progress Progress) (*Result, error) {
	f, err := openCounted(srcPath, progress)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return extractTar(lim, bzip2.NewReader(f), destDir)
}

// countedFile is an archive file whose reads drive a meter: a compressed
// tar's unpacked size isn't known up front, so its progress is how much
// of the archive has been read.
type countedFile struct {
	countingReader
	f *os.File
}

func (c *countedFile) Close() error { return c.f.Close() }

func openCounted(srcPath string, progress Progress) (*countedFile, error) {
	f, err := os.Open(srcPath) //nolint:gosec // G304: srcPath is built by the queue through pathsafe
	if err != nil {
		return nil, fmt.Errorf("extract: open %q: %w", srcPath, err)
	}
	var size int64
	if info, err := f.Stat(); err == nil {
		size = info.Size()
	}
	return &countedFile{countingReader: countingReader{r: f, m: newMeter(progress, size)}, f: f}, nil
}

func extractTar(lim *limits, r io.Reader, destDir string) (*Result, error) {
	tr := tar.NewReader(r)
	var extracted []string
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("extract: read tar entry: %w", err)
		}
		if err := lim.entry(); err != nil {
			return nil, err
		}
		dest, err := pathsafe.SafeJoin(destDir, hdr.Name)
		if err != nil {
			return nil, fmt.Errorf("extract: tar entry %q: %w", hdr.Name, err)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dest, 0o750); err != nil {
				return nil, fmt.Errorf("extract: create directory: %w", err)
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(dest), 0o750); err != nil {
				return nil, fmt.Errorf("extract: create directory: %w", err)
			}
			if err := lim.copy(dest, tr); err != nil {
				return nil, err
			}
			extracted = append(extracted, dest)
		default:
			// Symlinks and other special entry types: skipped, not
			// relevant for typical downloaded-archive contents, and
			// this avoids replicating tar's own symlink-traversal
			// footguns on top of the path-traversal protection above.
		}
	}
	return &Result{ExtractedFiles: extracted}, nil
}

// extractRAR tries each candidate password (see candidatePasswords) in
// order, stopping at the first one that works. It distinguishes a wrong
// password (try the next one) from a real failure — missing unrar
// binary, corrupt archive, disk full — which aborts immediately rather
// than burning through the whole password list for an error no password
// would fix.
func (e *Extractor) extractRAR(ctx context.Context, srcPath, destDir string, passwords []string, progress Progress) (*Result, error) {
	if len(passwords) == 0 {
		passwords = []string{""}
	}

	var lastErr error
	for _, pw := range passwords {
		files, err := e.runUnrar(ctx, srcPath, destDir, pw, progress)
		if err == nil {
			return &Result{ExtractedFiles: files, PasswordUsed: pw}, nil
		}
		if !isWrongPasswordErr(err) {
			return nil, err
		}
		lastErr = err
	}
	return nil, fmt.Errorf("%w (tried %d candidate password(s)): %w", ErrAllPasswordsFailed, len(passwords), lastErr)
}

// passwordViaStdin selects how runUnrar hands unrar an archive
// password. On Unix a process's command line is readable by every local
// user (ps, /proc/<pid>/cmdline), so "-p<password>" would expose it;
// unrar reads the password from stdin instead (checked against unrar
// 6.21, including spaces, quotes and non-ASCII under a UTF-8 locale).
// The RAR environment variable is no alternative: unrar splits it at
// spaces and quotes. On Windows other users can't read a process's
// command line without administrator rights, and whether unrar.exe reads
// a redirected stdin is unverified, so -p stays.
var passwordViaStdin = runtime.GOOS != "windows"

func (e *Extractor) runUnrar(ctx context.Context, srcPath, destDir, password string, progress Progress) ([]string, error) {
	unrarPath := e.UnrarPath
	if unrarPath == "" {
		unrarPath = "unrar"
	}
	if err := os.MkdirAll(destDir, 0o750); err != nil {
		return nil, fmt.Errorf("extract: create destination directory: %w", err)
	}

	// unrar's own text output format isn't stable across versions, so
	// success is measured by diffing destDir's contents before/after
	// rather than parsing stdout.
	before, err := snapshotFiles(destDir)
	if err != nil {
		return nil, err
	}

	args := []string{"x", "-o+", "-y"}
	var stdin io.Reader
	switch {
	case password == "":
		// -p- means "never prompt for a password" — without it, unrar
		// would wait for one on stdin for an encrypted archive.
		args = append(args, "-p-")
	case passwordViaStdin:
		// Without -p, unrar asks for the password and reads it from
		// stdin. A wrong one makes it ask again; stdin is at EOF by then,
		// so it aborts (exit 255) instead of blocking.
		stdin = strings.NewReader(password + "\n")
	default:
		args = append(args, "-p"+password)
	}
	args = append(args, srcPath, destDir+string(os.PathSeparator))

	cmd := exec.CommandContext(ctx, unrarPath, args...) //nolint:gosec // G204: unrarPath is operator-configured (config.ExtractConfig.UnrarPath), not user input
	out := &tailBuffer{max: maxUnrarOutput}
	cmd.Stdout = io.MultiWriter(out, &percentScanner{fn: progress})
	cmd.Stderr = out
	cmd.Stdin = stdin // nil (the null device) unless the password goes this way

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("extract: unrar: %w: %s", err, strings.TrimSpace(out.String()))
	}

	after, err := snapshotFiles(destDir)
	if err != nil {
		return nil, err
	}
	var newFiles []string
	for path := range after {
		if !before[path] {
			newFiles = append(newFiles, path)
		}
	}
	sort.Strings(newFiles)
	return newFiles, nil
}

func snapshotFiles(dir string) (map[string]bool, error) {
	files := make(map[string]bool)
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			files[path] = true
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("extract: scan destination directory: %w", err)
	}
	return files, nil
}

// maxUnrarOutput is how much of unrar's output is kept for the error
// message: it lists every extracted file, so for a big set the full
// output ran to megabytes, all of it stored in each item's ExtractError
// and sent over the WebSocket. Its errors come last.
const maxUnrarOutput = 4 << 10

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	max       int
	buf       []byte
	truncated bool
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
		t.truncated = true
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	if t.truncated {
		return "…" + string(t.buf)
	}
	return string(t.buf)
}

// percentScanner picks the progress percentage out of unrar's stdout.
// unrar redraws it in place as backspaces followed by a right-aligned
// number and "%" ("\b\b\b\b 45%"); for a multi-volume set the number
// covers the whole set (checked against unrar 6.21 writing to a pipe).
// Only a number right after backspaces counts, so a file name like
// "100% Pure.mkv" in the "Extracting …" lines can't move the bar. An
// unrar that prints no such number (other versions, -idp) just leaves
// fn uncalled.
type percentScanner struct {
	fn     Progress
	inRun  bool // after at least one backspace, before anything else
	digits int  // value of the digits seen in the current run, -1 = none
	last   int
}

func (p *percentScanner) Write(b []byte) (int, error) {
	if p.fn == nil {
		return len(b), nil
	}
	for _, c := range b {
		switch {
		case c == '\b':
			p.inRun, p.digits = true, -1
		case !p.inRun:
		case c == ' ' && p.digits < 0:
		case c >= '0' && c <= '9':
			p.digits = max(p.digits, 0)*10 + int(c-'0')
			if p.digits > 100 {
				p.inRun = false
			}
		case c == '%' && p.digits >= 0:
			if p.digits > p.last {
				p.last = p.digits
				p.fn(p.digits)
			}
			p.inRun = false
		default:
			p.inRun = false
		}
	}
	return len(b), nil
}

// isWrongPasswordErr heuristically recognizes unrar's wrong-password
// output. unrar has no single stable exit code for this across versions
// (older versions report a bad password as a checksum/CRC error, the
// same symptom a corrupt archive produces; unrar 6 says "Incorrect
// password" and exits 11), so this is a best-effort text
// match, not a guarantee — worst case, a genuinely corrupt archive gets
// (harmlessly) retried against a few more passwords before failing.
func isWrongPasswordErr(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, marker := range []string{
		"wrong password", "password incorrect", "encrypted", "checksum error", "crc failed",
		// unrar 6+: "Incorrect password for <name>" after -p, and "The
		// specified password is incorrect." after a password read from
		// stdin (checked against unrar 6.21).
		"incorrect password", "password is incorrect",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}
