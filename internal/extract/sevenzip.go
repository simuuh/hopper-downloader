package extract

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/simuuh/hopper-downloader/internal/pathsafe"
)

// ErrUnsafeEntry is returned when a 7z archive holds something other than
// files and directories, such as a symlink that could point outside the
// destination.
var ErrUnsafeEntry = errors.New("extract: archive contains a link or special file")

// errWrongPassword marks a 7-Zip failure another password may fix.
var errWrongPassword = errors.New("extract: 7-Zip: wrong or missing password")

// sevenZipNames are the names 7-Zip's command line tool goes by: 7zz is
// the official Linux/macOS build (Debian package 7zip), 7z and 7za are
// p7zip and the Windows build.
var sevenZipNames = []string{"7zz", "7z", "7za"}

func (e *Extractor) sevenZip() (string, error) {
	if e.SevenZipPath != "" {
		return e.SevenZipPath, nil
	}
	for _, name := range sevenZipNames {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("extract: no 7-Zip binary found (looked for %s)", strings.Join(sevenZipNames, ", "))
}

// extract7z tries each candidate password like extractRAR. Every attempt
// lists the archive first: the listing gives the size and entry count to
// check against the limits before anything is written.
//
// 7-Zip writes into a directory of its own inside destDir, and only a
// complete, checked result is moved out of it. With a wrong password
// 7-Zip can write whole files of garbage before the checksum gives it
// away, and those must neither stay behind nor replace existing files.
func (e *Extractor) extract7z(ctx context.Context, srcPath, destDir string, passwords []string, progress Progress) (*Result, error) {
	bin, err := e.sevenZip()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(destDir, 0o750); err != nil {
		return nil, fmt.Errorf("extract: create destination directory: %w", err)
	}
	size, err := sevenZipSetSize(srcPath)
	if err != nil {
		return nil, err
	}
	stage, err := pathsafe.SafeJoin(destDir, pathsafe.SanitizeFilename("."+GroupBase(filepath.Base(srcPath))+".extracting"))
	if err != nil {
		return nil, fmt.Errorf("extract: staging directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(stage) }()

	for _, pw := range passwords {
		// Also clears what an extraction cut off by a crash left behind.
		if err := os.RemoveAll(stage); err != nil {
			return nil, fmt.Errorf("extract: clear staging directory: %w", err)
		}
		err := e.run7z(ctx, bin, srcPath, stage, pw, size, progress)
		if errors.Is(err, errWrongPassword) {
			continue
		}
		if err != nil {
			return nil, err
		}
		files, err := moveExtracted(stage, destDir)
		if err != nil {
			return nil, err
		}
		return &Result{ExtractedFiles: files, PasswordUsed: pw}, nil
	}
	return nil, fmt.Errorf("%w (tried %d candidate password(s))", ErrAllPasswordsFailed, len(passwords))
}

// run7z lists the archive, checks the listing and extracts into stage.
func (e *Extractor) run7z(ctx context.Context, bin, srcPath, stage, password string, archiveSize int64, progress Progress) error {
	budget, maxEntries := e.budget(archiveSize)
	list := &listing{budget: budget, maxEntries: maxEntries}
	if err := exec7z(ctx, bin, srcPath, password, list, "l", "-slt", "-ba"); err != nil {
		if list.err != nil {
			return list.err
		}
		return err
	}
	if list.encrypted && password == "" {
		// Only the contents are encrypted: extracting would fail after
		// writing garbage.
		return errWrongPassword
	}
	return exec7z(ctx, bin, srcPath, password, &percentScanner{fn: progress}, "x", "-y", "-bso0", "-bsp1", "-o"+stage)
}

// exec7z runs one 7-Zip command on srcPath. How the password gets there
// follows passwordViaStdin: without -p, 7-Zip asks for it and reads
// stdin, also when hopperd has a terminal (checked against 7-Zip 26.02,
// including spaces and non-ASCII characters).
func exec7z(ctx context.Context, bin, srcPath, password string, stdout io.Writer, command ...string) error {
	args := command
	// The type is fixed, so a file merely named .7z doesn't reach 7-Zip's
	// parsers for dozens of other formats.
	if sevenZipPartRe.MatchString(srcPath) {
		args = append(args, "-t7z.split")
	} else {
		args = append(args, "-t7z")
	}
	var stdin io.Reader
	if password != "" && passwordViaStdin {
		stdin = strings.NewReader(password + "\n")
	} else {
		args = append(args, "-p"+password) // a bare -p keeps it from asking
	}
	args = append(args, "--", srcPath)

	cmd := exec.CommandContext(ctx, bin, args...) //nolint:gosec // G204: bin is operator-configured or a fixed name from PATH
	stderr := &tailBuffer{max: maxUnrarOutput}
	cmd.Stdout, cmd.Stderr, cmd.Stdin = stdout, stderr, stdin
	err := cmd.Run()
	if err == nil {
		return nil
	}
	msg := strings.TrimSpace(stderr.String())
	if strings.Contains(strings.ToLower(msg), "wrong password") {
		return errWrongPassword
	}
	return fmt.Errorf("extract: 7-Zip: %w: %s", err, msg)
}

// sevenZipSetSize is the size of the archive with all its volumes.
func sevenZipSetSize(srcPath string) (int64, error) {
	name := filepath.Base(srcPath)
	if !sevenZipPartRe.MatchString(name) {
		info, err := os.Stat(srcPath)
		if err != nil {
			return 0, fmt.Errorf("extract: stat %q: %w", srcPath, err)
		}
		return info.Size(), nil
	}
	entries, err := os.ReadDir(filepath.Dir(srcPath))
	if err != nil {
		return 0, fmt.Errorf("extract: read archive directory: %w", err)
	}
	var total int64
	for _, entry := range entries {
		if !sevenZipPartRe.MatchString(entry.Name()) || !strings.EqualFold(GroupBase(entry.Name()), GroupBase(name)) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return 0, fmt.Errorf("extract: stat %q: %w", entry.Name(), err)
		}
		total += info.Size()
	}
	return total, nil
}

// listing reads the output of "7zz l -slt" (blocks of "Key = value"
// lines, one block per entry) and checks it against the limits. A
// violation fails the write, which ends the listing early.
type listing struct {
	budget     int64
	maxEntries int

	entries   int
	encrypted bool
	err       error
	line      []byte
}

// maxListingLine is far more than any line 7-Zip prints for an entry.
const maxListingLine = 64 << 10

func (l *listing) Write(p []byte) (int, error) {
	n := len(p)
	for l.err == nil && len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			l.line = append(l.line, p...)
			p = nil
		} else {
			l.line = append(l.line, p[:i]...)
			p = p[i+1:]
			l.parse(strings.TrimRight(string(l.line), "\r"))
			l.line = l.line[:0]
		}
		if len(l.line) > maxListingLine {
			l.err = errors.New("extract: 7-Zip: unreadable archive listing")
		}
	}
	return n, l.err
}

func (l *listing) parse(line string) {
	key, value, ok := strings.Cut(line, " = ")
	if !ok {
		return
	}
	switch key {
	case "Path":
		if l.entries++; l.entries > l.maxEntries {
			l.err = fmt.Errorf("%w (more than %d)", ErrTooManyEntries, l.maxEntries)
		}
	case "Size":
		size, err := strconv.ParseUint(value, 10, 63)
		if err != nil {
			return // empty for entries without a size
		}
		if int64(size) > l.budget { //nolint:gosec // G115: parsed with 63 bits
			l.err = ErrTooLarge
			return
		}
		l.budget -= int64(size) //nolint:gosec // G115: parsed with 63 bits
	case "Encrypted":
		l.encrypted = l.encrypted || value == "+"
	}
}

// moveExtracted moves the tree under stage into destDir, replacing files
// of the same name, and returns the new paths. If stage holds anything
// but files and directories, nothing is moved.
func moveExtracted(stage, destDir string) ([]string, error) {
	var dirs, files []string
	err := filepath.WalkDir(stage, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(stage, path)
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			// WalkDir reads the directory after this call, so a mode from
			// the archive that forbids it can still be corrected here.
			dirs = append(dirs, rel)
			return os.Chmod(path, 0o750) //nolint:gosec // G302: a directory needs the execute bit
		case d.Type().IsRegular():
			files = append(files, rel)
			return nil
		default:
			return fmt.Errorf("%w: %s", ErrUnsafeEntry, rel)
		}
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil // an empty archive: 7-Zip created nothing
	}
	if err != nil {
		return nil, fmt.Errorf("extract: check extracted files: %w", err)
	}
	for _, rel := range dirs {
		if err := os.MkdirAll(filepath.Join(destDir, rel), 0o750); err != nil {
			return nil, fmt.Errorf("extract: create directory: %w", err)
		}
	}
	moved := make([]string, 0, len(files))
	for _, rel := range files {
		dest := filepath.Join(destDir, rel)
		if err := os.Rename(filepath.Join(stage, rel), dest); err != nil {
			return nil, fmt.Errorf("extract: move extracted file: %w", err)
		}
		moved = append(moved, dest)
	}
	return moved, nil
}
