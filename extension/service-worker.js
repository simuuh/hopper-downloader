// Hopper browser extension — MV3 service worker.
//
// Four independent jobs:
//  1. Primary CnL path: receive { type: "cnl" } messages relayed by
//     content-script.js (itself relaying from inject.js's MAIN-world
//     fetch/XMLHttpRequest override — see those files' header comments)
//     over a persistent chrome.runtime.connect port, and forward the
//     request to the real hopperd's CnL listener from here, in the
//     service worker's own execution context. A service worker's fetch()
//     is not subject to page-level Mixed-Content/Shields rules at all
//     (it's not rendering or scripting a page), so this works in Brave
//     and hardened configurations that block the old
//     declarativeNetRequest-only approach outright.
//     Deliberately a port, not a one-shot onMessage/sendMessage: MV3
//     service workers can go idle between events, and a plain sendMessage
//     only guarantees the worker wakes to *receive* the message, not that
//     it stays alive long enough for forwardCnl's awaited fetch() to
//     finish and post a response back — observed live as "message port
//     closed before a response was received", with the page already
//     showing content-script.js's fake 200 while the link silently never
//     reached hopperd. A connect()ed port keeps the worker alive for the
//     duration of the connection, which a bare message does not.
//  2. Fallback CnL path: the original declarativeNetRequest redirect
//     rules, kept for browsers/versions without MAIN-world content
//     script support and as a second line of defense if the content
//     script fails to inject (e.g. a page loaded before install/update).
//     Redirects https://127.0.0.1:9666 probe/submit endpoints to the
//     real hopperd's CnL listener — no auth needed, CnL is gated by
//     hopperd's trusted_cidrs, not JWT.
//  3. Intercept .dlc/.txt downloads and import them into hopperd's
//     REST API instead of saving them to disk. Unlike CnL, every
//     /api/v1/* route requires a JWT (see docs/ARCHITECTURE.md) — there is no
//     browser-side login flow here, so this only works once the user
//     pastes a token obtained elsewhere (see options.html). Missing/
//     rejected token: log and let the download proceed untouched, never
//     block it.
//  4. Renew that token while it is still valid (see renewApiToken).
//
// This file is loaded two different ways depending on the browser —
// manifest.json declares both background.service_worker and
// background.scripts pointing at this same file. Firefox has zero
// support for background.service_worker (confirmed against Mozilla's
// own compat data, not just undocumented — there's no version where it
// works), so it loads this as a plain background script (an "event
// page") instead; Chrome/Edge use the real service worker and ignore
// background.scripts. No code here is worker-only (no self./
// importScripts()/clients.*), so the exact same file behaves correctly
// either way with no branching needed — see MDN's background manifest
// key docs for this exact dual-declaration pattern.

const CNL_PORT = 9666;
const API_PORT = 9667;
const REDIRECT_RULE_IDS = [1, 2];

// One "Target URL" field drives both derived endpoints regardless of
// which port the user actually typed — see options.html's note. The host
// is kept and the port is overridden per purpose. The scheme is kept for
// the API only: hopperd serves TLS there, but its Click'n'Load listener
// speaks plain HTTP whatever the API uses.
function deriveTarget(targetUrl, port) {
  try {
    const u = new URL(targetUrl);
    const protocol = port === CNL_PORT ? 'http:' : u.protocol;
    return `${protocol}//${u.hostname}:${port}`;
  } catch {
    return null;
  }
}

async function getSyncSettings() {
  const { targetUrl, dlcInterceptionEnabled, txtInterceptionEnabled } = await chrome.storage.sync.get({
    targetUrl: 'http://localhost:9667',
    dlcInterceptionEnabled: true,
    txtInterceptionEnabled: false,
  });
  return { targetUrl, dlcInterceptionEnabled, txtInterceptionEnabled };
}

async function getApiToken() {
  const { apiToken } = await chrome.storage.local.get({ apiToken: '' });
  return apiToken;
}

// tokenLifetime reads issue and expiry time (ms) from a JWT without
// checking its signature, or returns null. Only hopperd can verify it; the
// times merely decide when to ask for a new token.
function tokenLifetime(token) {
  try {
    const payload = token.split('.')[1].replace(/-/g, '+').replace(/_/g, '/');
    const { iat, exp } = JSON.parse(atob(payload));
    return exp > iat ? { issued: iat * 1000, expires: exp * 1000 } : null;
  } catch {
    return null;
  }
}

// renewApiToken replaces the API token once half its lifetime is over:
// hopperd only extends a token that is still valid. It keeps working until
// hopperd ends the session (30 days after the login) or the browser stays
// closed until the token has expired; popup.js then asks for a new one.
async function renewApiToken() {
  const apiToken = await getApiToken();
  const life = tokenLifetime(apiToken);
  if (!life || Date.now() < (life.issued + life.expires) / 2 || Date.now() >= life.expires) {
    return;
  }
  const { targetUrl } = await getSyncSettings();
  const apiTarget = deriveTarget(targetUrl, API_PORT);
  if (!apiTarget) {
    return;
  }
  try {
    const resp = await fetch(`${apiTarget}/api/v1/auth/refresh`, {
      method: 'POST',
      headers: { Authorization: `Bearer ${apiToken}` },
    });
    if (!resp.ok) {
      throw new Error(`HTTP ${resp.status}`);
    }
    const { token } = await resp.json();
    // Not if the user saved another token in the meantime.
    if (token && (await getApiToken()) === apiToken) {
      await chrome.storage.local.set({ apiToken: token });
    }
  } catch (err) {
    console.warn('Hopper: could not renew the API token, trying again later:', err);
  }
}

// An alarm, not a timer: the browser stops an idle service worker and its
// timers with it. Checked on every start because browsers may drop alarms
// when they are restarted.
const RENEW_ALARM = 'renew-api-token';
const RENEW_CHECK_MINUTES = 30;

async function ensureRenewAlarm() {
  if (!(await chrome.alarms.get(RENEW_ALARM))) {
    await chrome.alarms.create(RENEW_ALARM, { periodInMinutes: RENEW_CHECK_MINUTES });
  }
}

chrome.alarms.onAlarm.addListener((alarm) => {
  if (alarm.name === RENEW_ALARM) {
    renewApiToken();
  }
});
chrome.runtime.onStartup.addListener(() => {
  renewApiToken();
});
ensureRenewAlarm();

// updateRedirectRules rebuilds the CnL declarativeNetRequest rules from
// the current targetUrl. Called on install and whenever options are
// saved (see the storage.onChanged listener below).
async function updateRedirectRules() {
  const { targetUrl } = await getSyncSettings();
  const cnlTarget = deriveTarget(targetUrl, CNL_PORT);

  await chrome.declarativeNetRequest.updateDynamicRules({ removeRuleIds: REDIRECT_RULE_IDS, addRules: [] });
  if (!cnlTarget) {
    return;
  }

  // cnlTarget goes into regexSubstitution as-is, deliberately NOT run
  // through a regex-escaping helper: regexSubstitution is a replacement
  // template, not a regex pattern, and its only special syntax is a
  // capture-group reference (\1) or an escaped literal backslash (\\) —
  // there's no such thing as "an escaped dot" in that mini-language. A
  // previous version of this file escaped cnlTarget with the same
  // function used for regexFilter below, which turned every "." in the
  // host (e.g. "192.168.0.10") into "\.", and Chrome's own validator
  // rejects "\." as an invalid escape sequence in regexSubstitution —
  // "Rule with id 1 specifies an incorrect value for
  // action.redirect.regexSubstitution", on every single rule update.
  // \\1 in this template literal is the two characters \1 in the actual
  // string — the capture-group reference regexFilter's (.*) captures,
  // not a doubly-escaped backslash.
  await chrome.declarativeNetRequest.updateDynamicRules({
    removeRuleIds: [],
    addRules: [
      {
        id: 1,
        priority: 1,
        action: {
          type: 'redirect',
          redirect: { regexSubstitution: `${cnlTarget}/flash/\\1` },
        },
        condition: {
          regexFilter: `^https://127\\.0\\.0\\.1:${CNL_PORT}/flash/(.*)$`,
          resourceTypes: ['main_frame', 'sub_frame', 'xmlhttprequest', 'image', 'other'],
        },
      },
      {
        id: 2,
        priority: 1,
        action: {
          type: 'redirect',
          redirect: { regexSubstitution: `${cnlTarget}/jdcheck.js` },
        },
        condition: {
          regexFilter: `^https://127\\.0\\.0\\.1:${CNL_PORT}/jdcheck\\.js$`,
          resourceTypes: ['script', 'xmlhttprequest', 'other'],
        },
      },
    ],
  });
}

chrome.runtime.onInstalled.addListener(() => {
  updateRedirectRules();
});

chrome.storage.onChanged.addListener((changes, areaName) => {
  if (areaName === 'sync' && changes.targetUrl) {
    updateRedirectRules();
  }
});

// countLinksFromBody best-effort-counts links in a /flash/add submission
// (urls=<CRLF-separated list>, form-encoded — see docs/ARCHITECTURE.md's CnL protocol
// notes). /flash/addcrypted2 bodies are AES-encrypted and not decrypted
// here (hopperd does that), so their link count is unknowable client-side;
// null lets the popup fall back to a countless "CnL import" label instead
// of reporting a wrong number.
function countLinksFromBody(path, body) {
  if (!path.startsWith('/flash/add') || path.startsWith('/flash/addcrypted2')) {
    return null;
  }
  try {
    const params = new URLSearchParams(body);
    const urls = params.get('urls') || '';
    return urls
      .split(/\r?\n/)
      .map((s) => s.trim())
      .filter(Boolean).length;
  } catch {
    return null;
  }
}

// The relayed request comes from the page (inject.js runs in its world),
// so only what a Click'n'Load button really sends is forwarded: one of
// the two add endpoints, with a form body. Anything else would let a page
// use the extension to POST arbitrary paths and bodies to hopperd.
const CNL_PATHS = new Set(['/flash/add', '/flash/addcrypted2']);
const CNL_CONTENT_TYPES = ['application/x-www-form-urlencoded', 'multipart/form-data'];

// cnlTargetPath returns the path (with query) to forward msg to, or null
// if msg isn't a Click'n'Load add request.
function cnlTargetPath(msg) {
  const raw = String(msg.path || '');
  if (!raw.startsWith('/') || raw.startsWith('//')) {
    return null;
  }
  let u;
  try {
    u = new URL(raw, 'http://localhost');
  } catch {
    return null;
  }
  const type = String(msg.contentType || CNL_CONTENT_TYPES[0]).toLowerCase();
  if (!CNL_PATHS.has(u.pathname) || !CNL_CONTENT_TYPES.some((t) => type.startsWith(t))) {
    return null;
  }
  return u.pathname + u.search;
}

// hopperd's 400 body for a submission that carried no links at all
// (internal/clicknload's emptyBody) — any other error is a failed import.
const EMPTY_CNL_BODY = 'no urls';

// The page was already told "success" by inject.js, so an empty container
// is only ever visible here: badge on the toolbar icon, details in the
// popup, which clears both when opened. Collected in a list rather than
// read from lastCnl because a page sending several containers in a row
// overwrites lastCnl with the next one right away.
const MAX_EMPTY_NAMES = 5;
let emptyNoticeQueue = Promise.resolve();

function noteEmptyContainer(name) {
  // Chained: concurrent submissions would otherwise lose each other's
  // read-modify-write of the stored notice.
  emptyNoticeQueue = emptyNoticeQueue
    .then(async () => {
      const { emptyCnl } = await chrome.storage.local.get({ emptyCnl: null });
      const count = (emptyCnl ? emptyCnl.count : 0) + 1;
      const names = emptyCnl ? emptyCnl.names : [];
      if (name && !names.includes(name) && names.length < MAX_EMPTY_NAMES) {
        names.push(name);
      }
      await chrome.storage.local.set({ emptyCnl: { count, names, timestamp: Date.now() } });
      await chrome.action.setBadgeBackgroundColor({ color: '#d8a94d' });
      await chrome.action.setBadgeText({ text: String(count) });
    })
    .catch((err) => console.warn('Hopper: could not show empty-container notice:', err));
  return emptyNoticeQueue;
}

// containerName is the package name a button sent along, if any.
function containerName(body) {
  return (new URLSearchParams(body || '').get('package') || '').trim().slice(0, 100);
}

// forwardCnl does the actual work: POST the relayed request to hopperd's
// real CnL listener and record it for the popup. Shared by the "cnl" port
// handler below — the sole path content-script.js uses (see this file's
// header comment, job 1, for why a port rather than onMessage).
async function forwardCnl(msg, sender) {
  const path = cnlTargetPath(msg);
  if (!path) {
    console.warn("Hopper: ignoring relayed request that is not a Click'n'Load add:", msg.path);
    return { ok: false, error: "not a Click'n'Load request" };
  }
  try {
    const { targetUrl } = await getSyncSettings();
    const cnlTarget = deriveTarget(targetUrl, CNL_PORT);
    if (!cnlTarget) {
      return { ok: false, error: 'invalid target url' };
    }

    const resp = await fetch(`${cnlTarget}${path}`, {
      method: 'POST',
      headers: { 'Content-Type': msg.contentType || 'application/x-www-form-urlencoded' },
      body: msg.body || '',
    });

    const empty = resp.status === 400 && (await resp.text()).trim() === EMPTY_CNL_BODY;

    let sourceHost = '';
    try {
      sourceHost = new URL(sender?.tab?.url || '').hostname;
    } catch {
      // sender.tab.url can be missing (e.g. extension-initiated calls); leave blank
    }

    await chrome.storage.local.set({
      lastCnl: {
        timestamp: Date.now(),
        source: sourceHost,
        path,
        linkCount: countLinksFromBody(path, msg.body),
        ok: resp.ok,
        empty,
      },
    });

    if (empty) {
      console.warn('Hopper: container contained no links:', containerName(msg.body) || sourceHost);
      await noteEmptyContainer(containerName(msg.body) || sourceHost);
    } else if (!resp.ok) {
      console.warn('Hopper: CnL forward returned non-OK status:', resp.status, path);
    }
    return { ok: resp.ok, status: resp.status };
  } catch (err) {
    console.warn('Hopper: CnL forward failed:', err);
    return { ok: false, error: String(err) };
  }
}

// Primary CnL path — see this file's header comment, job 1. Connecting the
// port itself wakes a sleeping service worker (same as any runtime event)
// and keeps it alive for as long as the port stays open, so the connection
// is what keeps forwardCnl's awaited fetch() from being torn down mid-flight.
chrome.runtime.onConnect.addListener((port) => {
  if (port.name !== 'cnl') {
    return; // not ours; let any other listener handle it
  }
  port.onMessage.addListener(async (msg) => {
    if (!msg || msg.type !== 'cnl') {
      return;
    }
    const result = await forwardCnl(msg, port.sender);
    try {
      port.postMessage(result);
    } catch {
      // Tab/port may already be gone by the time the forward finishes.
    }
  });
});

function basename(path) {
  return path.split(/[\\/]/).pop();
}

// .dlc files are always link containers. A .txt file is usually just a
// text file — a README, a log, notes — that happens to contain a URL, so
// taking it away from the user is opt-in (txtInterceptionEnabled).
function isImportCandidate(filename, txtInterceptionEnabled) {
  const lower = filename.toLowerCase();
  return lower.endsWith('.dlc') || (txtInterceptionEnabled && lower.endsWith('.txt'));
}

chrome.downloads.onCreated.addListener(async (item) => {
  const filename = basename(item.filename || '');
  const { targetUrl, dlcInterceptionEnabled, txtInterceptionEnabled } = await getSyncSettings();
  if (!dlcInterceptionEnabled || !isImportCandidate(filename, txtInterceptionEnabled)) {
    return;
  }

  const apiToken = await getApiToken();
  if (!apiToken) {
    console.warn('Hopper: no API token configured, letting download proceed:', filename);
    return;
  }

  const apiTarget = deriveTarget(targetUrl, API_PORT);
  if (!apiTarget) {
    console.warn('Hopper: invalid target URL, letting download proceed:', filename);
    return;
  }

  try {
    const sourceUrl = item.finalUrl || item.url;
    const fileResp = await fetch(sourceUrl);
    if (!fileResp.ok) {
      throw new Error(`fetch source failed: HTTP ${fileResp.status}`);
    }
    const blob = await fileResp.blob();

    const form = new FormData();
    form.append('file', blob, filename);

    const importResp = await fetch(`${apiTarget}/api/v1/import`, {
      method: 'POST',
      headers: { Authorization: `Bearer ${apiToken}` },
      body: form,
    });
    if (!importResp.ok) {
      throw new Error(`import failed: HTTP ${importResp.status}`);
    }

    await chrome.downloads.cancel(item.id);
    console.info('Hopper: imported and cancelled download:', filename);
  } catch (err) {
    console.warn('Hopper: import failed, letting download proceed:', filename, err);
  }
});
