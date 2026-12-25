package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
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

// Retry delays after an import failed for a reason that can pass, such as
// a server that is restarting: doubled each time up to the maximum.
const (
	retryBase = 5 * time.Second
	retryMax  = 5 * time.Minute
)

// fileState is what the watcher knows about a file it has come across.
type fileState struct {
	done     bool
	failures int
	retryAt  time.Time
	// refusedToken is the login token hopperd rejected for this file. The
	// file waits for a different one instead of retrying on a timer.
	refusedToken string
}

// watcher imports new files from one directory into hopperd.
type watcher struct {
	opts      watchOptions
	apiTarget string
	client    *http.Client
	log       *slog.Logger
	keeper    *tokenKeeper
	files     map[string]*fileState
	settle    time.Duration
}

func newWatcher(opts watchOptions, apiTarget string, log *slog.Logger) *watcher {
	client := &http.Client{Timeout: importTimeout}
	return &watcher{
		opts:      opts,
		apiTarget: apiTarget,
		client:    client,
		log:       log,
		keeper:    &tokenKeeper{apiTarget: apiTarget, client: client, log: log},
		files:     make(map[string]*fileState),
		settle:    settleDelay,
	}
}

// seed records every candidate file already present without importing
// it, so a (re)started watcher never re-floods hopperd with files a prior
// run already handled.
func (w *watcher) seed() {
	if entries, err := os.ReadDir(w.opts.dir); err == nil {
		for _, e := range entries {
			if !e.IsDir() && isImportCandidate(e.Name(), w.opts.importTxt) {
				w.files[e.Name()] = &fileState{done: true}
			}
		}
	}
}

// sessionPollInterval is how often waitForSession looks for a login.
const sessionPollInterval = 5 * time.Second

// waitForSession blocks until a login session exists and reports false if
// ctx is cancelled first. A service has often been started before the first
// login, and shouldn't need a restart after it.
func waitForSession(ctx context.Context, poll time.Duration, log *slog.Logger) bool {
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for logged := false; ; logged = true {
		_, err := loadSession()
		if err == nil {
			return true
		}
		if !logged {
			log.Warn("hopperctl: no login session, the folder watch starts once there is one", "run", loginCommand(), "error", err)
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

// runWatch polls opts.dir for new .dlc (and, if enabled, .txt) files until
// ctx is cancelled, importing each one against apiTarget (hopperd's REST
// API base URL — see Config.ResolvedAPITarget, NOT the CnL proxy target).
// The endpoint is JWT-authenticated, unlike the CnL proxy which needs no
// auth beyond trusted_cidrs; the token comes from the saved login session,
// which is kept renewed (see tokenKeeper). Files already present at startup
// are recorded but not imported, see seed.
func runWatch(ctx context.Context, opts watchOptions, apiTarget string, log *slog.Logger) error {
	w := newWatcher(opts, apiTarget, log)
	w.seed()

	log.Info("hopperctl: watching directory", "dir", opts.dir, "api_target", apiTarget, "delete_after", opts.deleteAfter, "import_txt", opts.importTxt)
	ticker := time.NewTicker(watchPollInterval)
	defer ticker.Stop()

	unreadable := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			w.keeper.maintain(ctx, time.Now())
			// Logged on change only: at one scan per second, a missing
			// directory would otherwise flood the log.
			err := w.scan(ctx, time.Now())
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

// scan imports every candidate file that is new or due for a retry. The
// returned error is only about reading the directory; a failed import is
// logged and recorded in the file's state.
func (w *watcher) scan(ctx context.Context, now time.Time) error {
	entries, err := os.ReadDir(w.opts.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if ctx.Err() != nil {
			return nil
		}
		name := e.Name()
		if e.IsDir() || !isImportCandidate(name, w.opts.importTxt) {
			continue
		}
		st, known := w.files[name]
		if !known {
			st = &fileState{}
			w.files[name] = st
			time.Sleep(w.settle)
		}
		if st.done || now.Before(st.retryAt) {
			continue
		}
		token, err := w.keeper.token()
		if err != nil {
			w.importFailed(ctx, name, st, "", err, now)
			continue
		}
		if st.refusedToken != "" && token == st.refusedToken {
			continue
		}
		w.importOne(ctx, name, st, token, now)
	}
	return nil
}

// importOne imports one file. An imported .txt is never deleted: hopperd
// accepts any text containing a URL, so a successful import doesn't prove
// the file was only a link list.
func (w *watcher) importOne(ctx context.Context, name string, st *fileState, token string, now time.Time) {
	path := filepath.Join(w.opts.dir, name)
	res, err := importFile(ctx, w.apiTarget, token, w.client, path)
	if err != nil {
		w.importFailed(ctx, name, st, token, err, now)
		return
	}
	st.done = true
	w.log.Info("hopperctl: imported file", "file", name, "items", len(res.Items), "duplicates", len(res.Duplicates))

	if w.opts.deleteAfter && !isTxt(name) {
		if err := os.Remove(path); err != nil {
			w.log.Warn("hopperctl: failed to delete imported file", "file", name, "error", err)
			return
		}
		// The name is free again, so the next download may well reuse it.
		delete(w.files, name)
	}
}

// importFailed decides what happens to a file after a failed import: wait
// for a new login, retry later, or give up because hopperd refused the
// file itself. A retry is safe even if hopperd did import the file and only
// the answer got lost: it reports the links as duplicates.
func (w *watcher) importFailed(ctx context.Context, name string, st *fileState, token string, err error, now time.Time) {
	switch {
	case ctx.Err() != nil:
		return // shutting down, not a failure
	case isUnauthorized(err):
		st.refusedToken = token
		w.log.Warn("hopperctl: import waits for a new login", "run", loginCommand(), "file", name, "error", err)
	case !isTemporary(err):
		st.done = true
		w.log.Warn("hopperctl: import failed, giving up on this file", "file", name, "error", err)
	default:
		delay := retryDelay(st.failures)
		st.failures++
		st.retryAt = now.Add(delay)
		level := slog.LevelWarn
		if st.failures > 1 {
			level = slog.LevelDebug // said once; an outage can last for days
		}
		w.log.Log(ctx, level, "hopperctl: import failed, will retry", "file", name, "retry_in", delay, "error", err)
	}
}

func retryDelay(failures int) time.Duration {
	delay := retryBase
	for range failures {
		if delay *= 2; delay >= retryMax {
			return retryMax
		}
	}
	return delay
}

// isTemporary reports whether an import may succeed later. Only a 4xx
// answer is about the file or the request itself; 408 and 429 are the
// exceptions. Everything that isn't an answer from hopperd (no connection,
// a file still locked by the browser) can pass.
func isTemporary(err error) bool {
	var he *httpError
	if !errors.As(err, &he) {
		return true
	}
	return he.status >= 500 || he.status == http.StatusRequestTimeout || he.status == http.StatusTooManyRequests
}

type importResult struct {
	Items      []json.RawMessage `json:"items"`
	Duplicates []string          `json:"duplicates"`
}

// importFile POSTs path as a multipart "file" field to apiTarget's
// /api/v1/import, the same endpoint the Web UI's dropzone uses,
// authenticated with token (from the saved login session).
func importFile(ctx context.Context, apiTarget, token string, client *http.Client, path string) (*importResult, error) {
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

	var result importResult
	if err := postAPI(ctx, client, strings.TrimRight(apiTarget, "/")+"/api/v1/import", token, mw.FormDataContentType(), buf.Bytes(), &result); err != nil {
		return nil, err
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

	if _, err := loadSession(); err != nil {
		return fmt.Errorf("watch needs a logged-in session to call /api/v1/import: %w", err)
	}

	apiTarget := cfg.ResolvedAPITarget()
	if apiTarget == "" {
		return fmt.Errorf("no api_target (or target to derive it from) configured: set `target:`/`api_target:` in %s", cfg.Path)
	}

	log := newLogger(cfg.LogLevel)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return runWatch(ctx, cfg.watchOptions(), apiTarget, log)
}
