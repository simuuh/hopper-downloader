---
name: project-review
description: Creates and maintains Hopper's full code reviews, the interactive HTML files in review/ (code-review-<date>.html). Two modes - "sync" compares every finding with the current code and records what is done, partly done or still open; "new" reviews the whole codebase and writes a new file. Use for "Reviews abgleichen", "Reviews prüfen", "Review-Punkte aktualisieren", "abhaken was erledigt ist", "neues Code-Review", "Review wiederholen". Not for reviewing a diff or PR (use /code-review) and not for a security-only audit (use the security-auditor agent).
---

# Project reviews

Reviews live in `review/` as one self-contained HTML file per review. The
folder is gitignored: there is no history, so copy a file to the scratchpad
before editing it. Text inside the files is German (Swiss spelling, "ss").

Mode: no review named or "abgleichen/aktualisieren/abhaken" means **sync**
over all files in `review/`; an explicit wish for a new review means **new**.

## Boundaries

- Change only files in `review/`. Fix code only if the user asks for fixes
  in the same request, and then only findings that need no decision from them.
- Never commit, push or switch branches as part of this skill.
- Other sessions work in the same checkout. Run `git status --short` at the
  start and the end, and report code changes that aren't yours.

## Sync

1. `git fetch`, then note the branch, HEAD and which fix branches are in
   `origin/main` (`git merge-base --is-ancestor`).
2. Read each review's `FINDINGS`, `TESTS`, `QUESTIONS` and `PRESETS`. Run the
   check script (below) for the status they currently produce.
3. Check every finding that isn't done **in the code**, not by commit
   message. Line numbers in `locs` are from the review's date: search for the
   function. Findings already done need a second look only if later commits
   touched that code or another review reports a remainder.
4. Decide:
   - `erledigt`: the described scenario can no longer happen.
   - `in Arbeit`: partly fixed. The note says which part is missing.
   - `offen`: unchanged. The note says so with the date, and whether the
     user has to decide something.
   - `verworfen`: only the user sets this.
5. Tick a test only if a test covers everything it lists; otherwise append
   what is missing to its text. Tick a question once it is answered and
   append the answer.
6. If a recommendation turns out to be wrong or risky, say so in the note.
7. Record the result as presets, update the "abgleichen" date and commit in
   the header line, and run the check script.

### Presets

The browser keeps status and notes in localStorage, so editing a finding
doesn't change what the user sees. Append entries to `PRESETS` instead. Each
one is applied once per browser. Never change or reuse an existing entry or
key: browsers that already applied it won't apply it again.

```js
{ key: '1225-r1', ids: ['R1'], note: 'Erledigt: <commit>, in main (PR #42). <was sich geändert hat>' },
{ key: '1225-r17', status: 'in Arbeit', ids: ['R17'], note: '…' },
{ key: '1225-m24', status: 'in Arbeit', reopen: true, ids: ['M24'], note: 'Wieder geöffnet: …' },
{ key: '1225-checks', checks: ['T1', 'Q1'] },
```

`status` defaults to `erledigt`. A finding already `erledigt` changes only
with `reopen: true`; `verworfen` is never overwritten. The key must be unique
within the file (date plus finding ID). When the same problem is in two
reviews, update both and name the other ID.

## New

1. Run a sync first, so the new review starts from verified remainders.
2. Read `docs/ARCHITECTURE.md` and the rules in `CLAUDE.md`. Deliberate
   decisions documented there or in a code comment are not findings.
3. Run the checks from `CLAUDE.md`, plus `go vet`, `go test -race` (needs
   gcc or a golang container), `govulncheck`, `go mod verify` and
   `npm audit --omit=dev`. Record the real result, including checks that
   didn't run.
4. Review by risk: file integrity and resume, queue concurrency and
   shutdown, data loss, auth and Click'n'Load, SSRF, extraction, secrets,
   then plugins, `hopperctl`, extension and Web UI.
5. Every finding needs a concrete scenario. Prove the important ones with a
   throwaway test outside the repo (`go test -overlay`) and put "(PoC)" in
   the title. Mark findings that were only read with `unv: true`. Don't
   contact hoster APIs, and use neutral placeholders in examples.
6. Copy `assets/template.html` to `review/code-review-<YYYY-MM-DD>.html` and
   replace `__COMMIT__`, `__DATE__` (YYYY-MM-DD), `__DATE_DE__`
   (DD.MM.YYYY) and `__REPO__` (absolute repo path with forward slashes, for
   the VS Code links). Don't overwrite an existing file; add a suffix to the file
   name and to `STORE_KEY`.
7. Fill in the data and the context tables. List honestly under "Nicht
   geprüft" what you didn't read or test. Run the check script.

```js
{ id: 'R1', sev: 'Hoch', cat: 'Integrität', prio: 1, quick: true, unv: false,
  title: '…', locs: ['internal/queue/manager.go:100'],
  problem: '…', scenario: '…', fix: '…', before: '…', after: '…' }
```

`sev` is `Hoch`, `Mittel` or `Niedrig`; a lower `prio` comes first. `scenario`,
`before`, `after`, `quick` and `unv` are optional. Pick an ID prefix no
other review uses. `TESTS` and `QUESTIONS` are lists of `['T1', 'text']`.

## Check script

```sh
node .claude/skills/project-review/scripts/check-review.js review/*.html
```

It must exit 0. It validates IDs, locations and presets, and prints the
status a fresh browser shows. Status and notes the user set by hand are only
in their browser; if they matter, ask for the "Status exportieren" file.

## Report

Answer in German: a table with the counts per review, what changed, what is
still open, and separately the questions only the user can decide. Say what
was not checked.
