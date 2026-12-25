# Changelog

Notable changes to Hopper, newest first. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/). Before v1.0,
minor releases can change behavior; anything that needs action from you is
listed under **Upgrade notes**.

## [Unreleased]

## [0.16.0] - 2026-12-25

### Upgrade notes

- `hopperctl watch`, `run` and the installed service no longer import `.txt`
  files unless you set `import_txt: true` in `hopperctl.yaml` or pass
  `-import-txt`. `.dlc` import is unchanged. The installed Windows service
  reads `%ProgramData%\hopper\hopperctl.yaml`.
- If you use `hopperctl` as a Windows service, run `hopperctl login`,
  `service uninstall` and `service install` once with the new version, in an
  administrator terminal. Otherwise the old version keeps running.

### Added

- 7z archives are extracted, including split ones (`.7z.001`), encrypted
  ones and the password list. The Docker image includes 7-Zip; other
  installs need `7zz`, `7z` or `7za` (or `extract.sevenzip_path`).
- A [template for Unraid](docs/UNRAID.md).
- [Live tests](docs/LIVE_TESTS.md) that check the debrid plugins against the
  real services with your own account.
- [Privacy policy](docs/EXTENSION_PRIVACY.md) for the browser extension.

### Changed

- Browser extension 1.4.0 requires Firefox 140 or later. Firefox now shows at
  installation which data the extension passes on to your Hopper server.

### Security

- Built with Go 1.26.12, which fixes seven vulnerabilities in Go's standard
  library that Hopper's code can reach. CI now checks for known
  vulnerabilities.

### Fixed

- `hopperctl` no longer deletes `.txt` files from the watched folder. Until
  now it imported any new text file containing a link, by default from your
  download folder, and then deleted it.
- Two downloads with the same file name no longer write to the same file,
  which could mix their contents or replace a finished file. A different
  file gets a numbered name (`movie (2).mkv`); a second mirror of the same
  file waits for the first and takes over if that one fails.
- `hopperctl watch` retries an import when Hopper can't be reached or is
  restarting. Until now it tried each file once and then ignored it.
- `hopperctl watch` renews its login while it runs, so imports no longer stop
  after 24 hours. A new `hopperctl login` is needed after 30 days, or after a
  longer break than `server.token_ttl`; it takes effect without a restart.
- The folder watch works in the installed Windows service, which could not
  read your login before. `service install` now copies it; to log in later,
  run `hopperctl login -service` in an administrator terminal.
- `hopperctl run` and the service start the folder watch after your first
  login without a restart.
- Browser extension: the API token is renewed while the browser runs, so
  `.dlc` import no longer stops after 24 hours. The popup says when you need
  to paste a new one. This needs the `alarms` permission.
- Browser extension: Click'n'Load works when the Web UI address starts with
  `https://`.
- When the service that unlocks `.dlc` files can't be reached, Hopper says so
  instead of calling the file unreadable.
- Debrid-Link and Premiumize no longer reuse a direct link fetched with
  another account after you switch accounts.
- An internal error while extracting an archive fails that archive instead
  of stopping Hopper.
- The Docker container no longer shows as unhealthy when Hopper serves HTTPS
  itself (`server.tls_cert_file`).

## [0.15.0] - 2026-12-21

### Added

- Browser extension 1.3.0 shows a notice when a Click'n'Load container had
  no links: a count on the icon and the container's name in the popup.
- `hopperctl` logs what became of each relayed submission: accepted, empty
  or rejected, with source and package.

### Changed

- hopperd recognizes Click'n'Load submissions without links, logs their
  source and package and answers `400` (`no urls`).
- `hopperctl` folder imports report duplicates.

### Fixed

- The `hopperctl` Windows service honors `log_level` and logs TLS errors.
- `hopperctl` logs a proxy that fails to start (for example because the port
  is taken) right away, and an unreadable watch directory only once.

## [0.14.2] - 2026-12-13

### Fixed

- A Click'n'Load submission with several releases is split into one package
  and folder per release, also when the links carry only file IDs.
- Extraction waits for parts whose file names aren't known yet instead of
  starting on an incomplete archive.

## [0.14.1] - 2026-12-13

### Fixed

- Click'n'Load packages are named after the release instead of a random
  link ID sent by the site.
- Real-Debrid: exhausted free traffic is recognized by the documented error
  code.
- AllDebrid: the premium expiry date is accepted as text or number.

## [0.14.0] - 2026-12-03

### Added

- Extraction progress in percent, per file and per package.

### Fixed

- Browser extension 1.2.1 relays Click'n'Load sent as a form submission, as
  filecrypt.cc does. Pop-ups must be allowed for filecrypt.cc.
- Optional fields in the account form line up with their neighbors.

## [0.13.0] - 2026-11-14

### Upgrade notes

- **Hoster accounts are re-encrypted on the first start.** Older versions
  can't read them afterwards. Back up your `/config` folder first if you
  might want to go back.
- **Windows service:** `hopperctl service install` now copies hopperctl to
  `C:\Program Files\Hopper` and runs it from there. To move an existing
  service, run `hopperctl service uninstall` and then
  `hopperctl service install` with the new binary, from an administrator
  terminal.

### Changed

- Hopper logs an error at startup if it can't decrypt a hoster account
  instead of acting as if none were configured.
- 1fichier requests are spaced out.
- Updated dependencies and base images.

### Fixed

- Password lists work with the unrar in the Docker image; Hopper no longer
  stops at the first wrong password.
- Archive passwords with umlauts and other non-ASCII characters work in the
  Docker image.
- Pausing, cancelling or stopping Hopper interrupts a slow hoster request
  right away.
- A download larger than the free disk space fails right away with a clear
  message instead of filling the disk.
- 1fichier: only a clear "file not found" fails a download for good; other
  errors are retried.
- hide.cx: Hopper retries later when the debrid service behind a container
  is unavailable, instead of downloading the hide.cx web page.

### Security

- The key for hoster credentials is derived properly, and each stored secret
  is tied to its account.
- Downloads no longer follow redirects from https to plain http.
- Archive passwords no longer appear on the command line on Linux and macOS.
- The Windows service no longer runs from a folder the user can write to.

## [0.12.0] - 2026-10-25

### Upgrade notes

- **Log in once more after updating.** Tokens from older versions are
  rejected.
- **Renew API tokens** pasted into the browser extension or `hopperctl`.
- **Browser extension 1.2.0** imports `.txt` downloads only when "Also
  import .txt downloads" is switched on in its options.
- Archives that aren't in a package are extracted into a folder named after
  the archive.

### Added

- `server.trusted_proxies` (`HOPPER_TRUSTED_PROXIES`): behind a reverse
  proxy, rate limits and login logs use the real client address.

### Changed

- Extractions interrupted by a shutdown resume on the next start.
- Downloads that can't succeed aren't retried, and a hoster's `Retry-After`
  is respected.
- The download path can't be set to a folder that contains Hopper's own data.
- Large queues are dispatched faster.

### Deprecated

- Logging in to the WebSocket with `?token=`.

### Fixed

- `server.tls_cert_file` and `server.tls_key_file` were ignored; they now
  enable HTTPS.
- The Web UI no longer misses queue updates or shows outdated ones.
- Waiting for the bandwidth limiter no longer counts as a stalled download.
- DDownload links are handed to a debrid service instead of failing when a
  DDownload account is configured; the native plugin can't download itself.
- Account, queue, settings and stats changes are written to the database
  before they take effect.
- Downloads can't overwrite another download's work files.

### Security

- Sessions end 30 days after login, or after `token_ttl` if that is longer.
  Changing the admin password revokes all tokens.
- Direct-link tokens, webhook secrets and DLC container keys no longer
  appear in error messages, and the API no longer returns internal error
  text.
- Container links to local and private network addresses are dropped.
- API requests have a read deadline.
- The browser extension forwards only real Click'n'Load requests.
- Captcha images are loaded only over https.
- File and folder names are cleaned more strictly.

## [0.11.0] - 2026-10-24

### Added

- "Clear all" button. It and "Clear done" ask for confirmation first.
- In-app dialogs replace the browser's own.

### Changed

- Archives are extracted one after the other; waiting ones are shown as such.
- An archive counts as finished only once it is extracted, and a failed
  extraction counts as an error.
- An archive can't be removed while it is being extracted
  (`DELETE /api/v1/queue/{id}` answers `409`).

### Fixed

- Pausing and resuming a stuck download no longer starts it twice.
- Restarting Hopper no longer counts running downloads as failed attempts.
- A crash in a hoster plugin fails only that download, not all of Hopper.
- A damaged queue entry is set aside and logged instead of preventing the
  start.

### Security

- ZIP and tar extraction stops at decompression bombs.

## [0.10.0] - 2026-10-19

### Added

- Update check, off by default: a badge next to the version and
  Settings → Updates with "Check now".

### Fixed

- All queue filter tabs count packages; some counted files.
- Release versions are shown with a single `v`.

## [0.9.0] - 2026-10-18

### Added

- Web UI for phones: finger-sized controls, a compact queue and content that
  keeps clear of the notch and the gesture bar.
- The current tab is part of the URL: Back switches tabs, and a reload stays
  on the tab.
- Installed as an app: adaptive icon, status bar in the page's color and
  shortcuts to Queue, Stats, Accounts and Settings.

### Changed

- Long file names are shortened in the middle, so part number and extension
  stay readable.
- Finished packages are listed below the ones in progress.

### Fixed

- Package progress counts parts that haven't started yet; their size is
  estimated and marked with `~`.
- The Web UI reconnects at once when it returns from the background.
- Phone keyboards no longer capitalize or autocorrect links, paths and
  passwords.
- The setting for starting imports immediately no longer claims to cover
  Click'n'Load.

## [0.8.0] - 2026-10-18

### Added

- **Extract now** for archives that finished while auto-extract was off, also
  through `POST /api/v1/queue/{id}/extract`.
- hopperd logs why a finished archive wasn't extracted.

### Fixed

- Two extraction requests at the same time no longer extract an archive
  twice.

## [0.7.0] - 2026-10-17

### Changed

- Click'n'Load links always arrive paused and start only when you start them
  in the Web UI.

### Fixed

- Resuming a download no longer mixes two versions of a file that changed on
  the server.
- Leftover partial data no longer ends up in a fresh download.
- Incomplete files are no longer marked as finished, and hoster responses
  with the wrong byte range are rejected.

## [0.6.0] - 2026-10-16

First public release.

### Added

- Click'n'Load 2 and `.dlc` / `.txt` import, with a browser extension and
  `hopperctl` for relaying links to a server.
- Debrid services (Real-Debrid, AllDebrid, Debrid-Link, Premiumize.me) with a
  priority order, and native plugins for Rapidgator, 1fichier and Katfile.
- Several accounts per hoster with automatic rotation.
- Parallel, chunked, resumable downloads with retries and bandwidth limits.
- Links grouped into one package per release; duplicates and mirrors are
  skipped.
- Automatic extraction of RAR (multi-part, password lists), ZIP and tar.
- Notifications through webhook and ntfy.
- Web UI with dark and light theme, REST API with OpenAPI spec, Docker image.

[Unreleased]: https://github.com/simuuh/hopper-downloader/compare/v0.16.0...HEAD
[0.16.0]: https://github.com/simuuh/hopper-downloader/compare/v0.15.0...v0.16.0
[0.15.0]: https://github.com/simuuh/hopper-downloader/compare/v0.14.2...v0.15.0
[0.14.2]: https://github.com/simuuh/hopper-downloader/compare/v0.14.1...v0.14.2
[0.14.1]: https://github.com/simuuh/hopper-downloader/compare/v0.14.0...v0.14.1
[0.14.0]: https://github.com/simuuh/hopper-downloader/compare/v0.13.0...v0.14.0
[0.13.0]: https://github.com/simuuh/hopper-downloader/compare/v0.12.0...v0.13.0
[0.12.0]: https://github.com/simuuh/hopper-downloader/compare/v0.11.0...v0.12.0
[0.11.0]: https://github.com/simuuh/hopper-downloader/compare/v0.10.0...v0.11.0
[0.10.0]: https://github.com/simuuh/hopper-downloader/compare/v0.9.0...v0.10.0
[0.9.0]: https://github.com/simuuh/hopper-downloader/compare/v0.8.0...v0.9.0
[0.8.0]: https://github.com/simuuh/hopper-downloader/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/simuuh/hopper-downloader/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/simuuh/hopper-downloader/releases/tag/v0.6.0
