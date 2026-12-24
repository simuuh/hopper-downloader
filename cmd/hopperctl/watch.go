package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// watchPollInterval controls how often the watched directory is
// rescanned. No new dependencies are allowed for Phase 2 (see
// docs/ARCHITECTURE.md), so this polls with os.ReadDir instead of pulling in an
// fsnotify-style OS-event watcher — perfectly adequate for a directory
// that only ever receives a browser's finished .dlc/.txt downloads, not
// a high-churn filesystem.
const watchPollInterval = 1 * time.Second

// settleDelay is how long a newly-seen file is left alone before being
// read: browsers write the final bytes and rename into place, and a
// download that's still in flight (a .crdownload/.part sibling, or the
// final file not yet fully flushed) must not be read mid-write.
const settleDelay = 500 * time.Millisecond

// importTimeout bounds a single import POST to hopperd. .dlc/.txt files
// are always small text (see api/import_handlers.go's own cap), so a
// hung target must not wedge the watch loop indefinitely.
const importTimeout = 30 * time.Second

// watchOptions says which directory to watch and what to do with the
// files in it.
type watchOptions struct {
	dir         string
	deleteAfter bool // remove a .dlc once it is imported; never applies to .txt
	importTxt   bool // import .txt files too, not only .dlc
}

func (c *Config) watchOptions() watchOptions {
	return watchOptions{dir: c.WatchDir, deleteAfter: c.DeleteAfter, importTxt: c.ImportTxt}
}

func isTxt(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".txt")
}

func isImportCandidate(name string, importTxt bool) bool {
	return strings.EqualFold(filepath.Ext(name), ".dlc") || (importTxt && isTxt(name))
}

// seedSeen records every candidate file already present without
// importing it, so a (re)started watcher never re-floods hopperd with
// files a prior run already handled.
func seedSeen(opts watchOptions) map[string]bool {
	seen := make(map[string]bool)
	if entries, err := os.ReadDir(opts.dir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && isImportCandidate(e.Name(), opts.importTxt) {
				seen[e.Name()] = true
			}
		}
	}
	return seen
}

// runWatch polls opts.dir for new .dlc (and, if enabled, .txt) files until
// ctx is cancelled,
// importing each one against apiTarget (hopperd's REST API base URL —
// see Config.ResolvedAPITarget, NOT the CnL proxy target the session
// happens to have logged into) using token for auth (the endpoint is
// JWT-authenticated, unlike the CnL proxy which needs no auth beyond
// trusted_cidrs). Files already present at startup are recorded but not
// imported, so restarting the watcher never re-floods hopperd with old
// files that a prior run already handled (in particular when
// delete_after is false and they're still sitting in the directory).
func runWatch(ctx context.Context, opts watchOptions, apiTarget, token string, log *slog.Logger) error {
	seen := seedSeen(opts)

	log.Info("hopperctl: watching directory", "dir", opts.dir, "api_target", apiTarget, "delete_after", opts.deleteAfter, "import_txt", opts.importTxt)
	client := &http.Client{Timeout: importTimeout}
	ticker := time.NewTicker(watchPollInterval)
	defer ticker.Stop()

	unreadable := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			// Logged on change only: at one scan per second, a missing
			// directory would otherwise flood the log.
			err := scanOnce(opts, seen, apiTarget, token, client, log)
			switch {
			case err != nil && !unreadable:
				log.Warn("hopperctl: cannot read watch directory, retrying", "dir", opts.dir, "error", err)
			case err == nil && unreadable:
				log.Info("hopperctl: watch directory is readable again", "dir", opts.dir)
			}
			unreadable = err != nil
		}
	}
}

// scanOnce imports every new candidate file in opts.dir. The returned error
// is only about reading that directory; a failed import is logged here.
//
// An imported .txt is never deleted: hopperd accepts any text containing a
// URL, so a successful import doesn't prove the file was only a link list.
func scanOnce(opts watchOptions, seen map[string]bool, apiTarget, token string, client *http.Client, log *slog.Logger) error {
	entries, err := os.ReadDir(opts.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !isImportCandidate(e.Name(), opts.importTxt) || seen[e.Name()] {
			continue
		}
		seen[e.Name()] = true
		time.Sleep(settleDelay)

		path := filepath.Join(opts.dir, e.Name())
		res, err := importFile(apiTarget, token, client, path)
		if err != nil {
			log.Warn("hopperctl: import failed", "file", e.Name(), "error", err)
			continue
		}
		log.Info("hopperctl: imported file", "file", e.Name(), "items", len(res.Items), "duplicates", len(res.Duplicates))

		if opts.deleteAfter && !isTxt(e.Name()) {
			if err := os.Remove(path); err != nil {
				log.Warn("hopperctl: failed to delete imported file", "file", e.Name(), "error", err)
			}
		}
	}
	return nil
}

type importResult struct {
	Items      []json.RawMessage `json:"items"`
	Duplicates []string          `json:"duplicates"`
}

// importFile POSTs path as a multipart "file" field to apiTarget's
// /api/v1/import, the same endpoint the Web UI's dropzone uses,
// authenticated with token (from the saved login session).
func importFile(apiTarget, token string, client *http.Client, path string) (*importResult, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", filepath.Base(path))
	if err != nil {
		return nil, err
	}
	if _, err := part.Write(data); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}

	req, err := http.NewRequest(http.MethodPost, strings.TrimRight(apiTarget, "/")+"/api/v1/import", &buf)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request to %s failed: %w", apiTarget, err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var result importResult
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	return &result, nil
}

const (
	txtFlag      = "import-txt"
	txtFlagUsage = "also import .txt files with links, not only .dlc (overrides hopperctl.yaml)"
)

// applyTxtFlag overrides cfg.ImportTxt only if the flag was given, so that
// both -import-txt and -import-txt=false win over hopperctl.yaml.
func applyTxtFlag(fs *flag.FlagSet, cfg *Config) {
	fs.Visit(func(f *flag.Flag) {
		if f.Name == txtFlag {
			cfg.ImportTxt = f.Value.String() == "true"
		}
	})
}

func cmdWatch(args []string) error {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	dir := fs.String("dir", "", "directory to watch (overrides hopperctl.yaml)")
	fs.Bool(txtFlag, false, txtFlagUsage)
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if *dir != "" {
		cfg.WatchDir = *dir
	}
	applyTxtFlag(fs, cfg)

	sess, err := loadSession()
	if err != nil {
		return fmt.Errorf("watch needs a logged-in session to call /api/v1/import: %w", err)
	}

	apiTarget := cfg.ResolvedAPITarget()
	if apiTarget == "" {
		return fmt.Errorf("no api_target (or target to derive it from) configured: set `target:`/`api_target:` in %s", cfg.Path)
	}

	log := newLogger(cfg.LogLevel)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return runWatch(ctx, cfg.watchOptions(), apiTarget, sess.Token, log)
}
