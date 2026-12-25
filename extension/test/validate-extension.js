#!/usr/bin/env node
// Validates extension/inject.js's (and, for the empty-container notice,
// service-worker.js's and popup.js's) real, observable browser-facing
// behavior from plain Node — no browser, no new dependencies (only
// Node's own built-in `vm`/`fs`/`assert`/`path` modules, plus the
// fetch/Response/Headers/Event/CustomEvent/URL globals Node 18+ already
// provides). A minimal vm sandbox supplies just enough of window/
// document/location/MutationObserver/XMLHttpRequest for inject.js's
// actual IIFE to run *unmodified* and install its real overrides — this
// exercises the real shipped file byte-for-byte, not a reimplementation
// or a copy of its internal logic (which is private to the IIFE closure
// and has no exports to unit-test directly).
//
// Run: node extension/test/validate-extension.js
// Syntax-only check (no execution): node --check extension/test/validate-extension.js
//
// Requires Node 18+ (for global fetch/Response/Headers) — this repo's
// only other JS toolchain requirement (web/package.json) doesn't pin a
// Node version itself, so this is checked explicitly at startup instead
// of failing confusingly deep inside a sandboxed require.

'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

if (typeof fetch !== 'function' || typeof Response !== 'function' || typeof CustomEvent !== 'function') {
  console.error('This script requires Node 18+ (global fetch/Response) with CustomEvent support (Node 19+ for CustomEvent as a bare global).');
  process.exit(2);
}

const INJECT_JS_PATH = path.join(__dirname, '..', 'inject.js');
const source = fs.readFileSync(INJECT_JS_PATH, 'utf8');

// buildSandbox constructs a fresh, isolated vm context per check — state
// from one check (e.g. a MutationObserver instance, a relayed event)
// must never leak into another.
function buildSandbox() {
  const relayedEvents = [];
  let realFetchCalls = 0;
  let realSendCalls = 0;
  const observerInstances = [];

  // StubMutationObserver records every observe() call's (target,
  // options) instead of actually watching a DOM — there's no real DOM
  // here for it to watch, and the point of this check is purely "did
  // inject.js ask to observe the right thing with the right options".
  class StubMutationObserver {
    constructor(callback) {
      this.callback = callback;
      this.observeCalls = [];
      observerInstances.push(this);
    }
    observe(target, options) {
      this.observeCalls.push({ target, options });
    }
    disconnect() {}
  }

  // makeElement is a minimal stand-in for a DOM Element: just enough of
  // the attribute/child/textContent surface neutralizeJdcheckScript and
  // scanForJdcheckScript actually touch.
  function makeElement(tagName) {
    const attrs = {};
    let text = '';
    return {
      tagName: tagName.toUpperCase(),
      nodeType: 1, // Node.ELEMENT_NODE
      children: [],
      getAttribute(name) {
        return Object.prototype.hasOwnProperty.call(attrs, name) ? attrs[name] : null;
      },
      setAttribute(name, value) {
        attrs[name] = String(value);
      },
      removeAttribute(name) {
        delete attrs[name];
      },
      appendChild(child) {
        this.children.push(child);
        return child;
      },
      querySelectorAll() {
        return [];
      },
      set textContent(v) {
        text = v;
      },
      get textContent() {
        return text;
      },
    };
  }

  const documentStub = {
    head: makeElement('head'),
    documentElement: makeElement('html'),
    createElement: (tag) => makeElement(tag),
  };

  // StubXHR's open/send/setRequestHeader are what inject.js's real
  // fetch/XHR override patches (proto.open = function... etc., applied
  // to window.XMLHttpRequest.prototype) — send() here stands in for
  // "the request actually went to the network", so realSendCalls only
  // increments when inject.js's override decided NOT to intercept and
  // called the original through.
  class StubXHR {
    open(method, url) {
      this._method = method;
      this._url = url;
    }
    setRequestHeader() {}
    send() {
      realSendCalls++;
    }
    addEventListener() {}
    dispatchEvent() {
      return true;
    }
  }

  function realFetch(input, init) {
    realFetchCalls++;
    return Promise.resolve(new Response('real-network-response', { status: 200 }));
  }

  // StubForm stands in for an HTMLFormElement: attributes plus a list of
  // [name, value] fields that StubFormData reads. submit() here is the
  // "real navigation" — realSubmitCalls only increments when inject.js's
  // override passed the call through.
  let realSubmitCalls = 0;
  class StubForm {
    constructor(attrs, fields) {
      this.tagName = 'FORM';
      this._attrs = attrs || {};
      this._fields = fields || [];
    }
    getAttribute(name) {
      return Object.prototype.hasOwnProperty.call(this._attrs, name) ? this._attrs[name] : null;
    }
    submit() {
      realSubmitCalls++;
    }
  }
  class StubFormData {
    constructor(form) {
      this._fields = form ? form._fields.slice() : [];
    }
    [Symbol.iterator]() {
      return this._fields[Symbol.iterator]();
    }
  }
  const windowListeners = {};

  const sandbox = {
    console,
    setTimeout,
    URL,
    Headers,
    Response,
    Event,
    CustomEvent,
    Promise,
    URLSearchParams,
    FormData: StubFormData,
    HTMLFormElement: StubForm,
    Node: { ELEMENT_NODE: 1 },
    MutationObserver: StubMutationObserver,
    location: { href: 'https://example.com/some-cnl-button-page' },
    document: documentStub,
  };
  sandbox.window = sandbox;
  sandbox.window.fetch = realFetch;
  sandbox.window.XMLHttpRequest = StubXHR;
  sandbox.window.dispatchEvent = (event) => {
    relayedEvents.push(event);
    return true;
  };
  sandbox.window.addEventListener = (type, listener) => {
    (windowListeners[type] = windowListeners[type] || []).push(listener);
  };

  // fireSubmit runs the registered submit listeners the way a browser
  // dispatches a user/requestSubmit() submission and reports whether
  // the default action (the real navigation) was prevented.
  function fireSubmit(form, submitter) {
    const event = {
      type: 'submit',
      target: form,
      submitter: submitter || null,
      defaultPrevented: false,
      preventDefault() {
        this.defaultPrevented = true;
      },
    };
    (windowListeners.submit || []).forEach((l) => l(event));
    return event.defaultPrevented;
  }

  return {
    context: vm.createContext(sandbox),
    sandbox,
    relayedEvents,
    observerInstances,
    fireSubmit,
    counts: () => ({ realFetchCalls, realSendCalls, realSubmitCalls }),
  };
}

function loadInjectJS() {
  const env = buildSandbox();
  vm.runInContext(source, env.context, { filename: 'inject.js' });
  return env;
}

// loadExtensionScript runs service-worker.js or popup.js against a stubbed
// chrome API. store is the shared chrome.storage.local content.
function loadExtensionScript(file, { store, respond, sync = {} }) {
  const badge = { text: '' };
  const elements = {};
  const event = () => ({ addListener() {} });
  const alarms = {};
  let onAlarm;
  const get = async (defaults) => structuredClone({ ...defaults, ...store });
  let onConnect;
  const chrome = {
    storage: {
      sync: { get: async (defaults) => ({ ...defaults, ...sync }) },
      local: {
        get,
        set: async (values) => void Object.assign(store, structuredClone(values)),
        remove: async (key) => void delete store[key],
      },
      onChanged: event(),
    },
    runtime: {
      onInstalled: event(),
      onStartup: event(),
      onConnect: { addListener: (l) => (onConnect = l) },
      getManifest: () => ({ version: '0' }),
    },
    downloads: { onCreated: event() },
    alarms: {
      get: async (name) => alarms[name],
      create: async (name, info) => void (alarms[name] = info),
      onAlarm: { addListener: (l) => (onAlarm = l) },
    },
    action: {
      setBadgeText: async ({ text }) => void (badge.text = text),
      setBadgeBackgroundColor: async () => {},
    },
  };
  const document = {
    getElementById: (id) => (elements[id] = elements[id] || { dataset: {}, hidden: true, addEventListener() {} }),
  };
  const quiet = { ...console, warn() {} };
  const context = vm.createContext({
    chrome, document, URL, URLSearchParams, AbortController, atob, setTimeout, clearTimeout, console: quiet, fetch: respond,
  });
  vm.runInContext(fs.readFileSync(path.join(__dirname, '..', file), 'utf8'), context, { filename: file });

  // send submits one Click'n'Load body the way content-script.js does.
  const send = (body) =>
    new Promise((resolve) => {
      let onMessage;
      onConnect({
        name: 'cnl',
        sender: { tab: { url: 'https://links.example.org/cart' } },
        onMessage: { addListener: (l) => (onMessage = l) },
        postMessage: resolve,
      });
      onMessage({ type: 'cnl', path: '/flash/add', body });
    });
  // fireAlarms triggers every alarm the script has set and lets it finish.
  const fireAlarms = async () => {
    await new Promise((r) => setTimeout(r, 5));
    Object.keys(alarms).forEach((name) => onAlarm({ name }));
    await new Promise((r) => setTimeout(r, 20));
  };
  return { badge, elements, send, fireAlarms };
}

const results = [];

async function check(name, fn) {
  try {
    await fn();
    results.push({ name, ok: true });
    console.log(`ok - ${name}`);
  } catch (err) {
    results.push({ name, ok: false, err });
    console.error(`FAIL - ${name}`);
    console.error(`       ${err && err.message ? err.message : err}`);
  }
}

async function main() {
  // ---- jdcheckBody() exact content, via both interception paths ----
  await check('fetch(.../jdcheck.js) resolves to the exact jdownloader body', async () => {
    const env = loadInjectJS();
    const resp = await env.sandbox.window.fetch('http://127.0.0.1:9666/jdcheck.js');
    const text = await resp.text();
    assert.strictEqual(text, "jdownloader=true; var version='2.0';");
    assert.strictEqual(env.counts().realFetchCalls, 0, 'jdcheck.js must be answered without ever touching the real network');
  });

  await check('XHR to .../jdcheck.js resolves to the exact jdownloader body', async () => {
    const env = loadInjectJS();
    const xhr = new env.sandbox.window.XMLHttpRequest();
    xhr.open('GET', 'http://127.0.0.1:9666/jdcheck.js');
    xhr.send();
    await new Promise((r) => setTimeout(r, 20));
    assert.strictEqual(xhr.responseText, "jdownloader=true; var version='2.0';");
    assert.strictEqual(xhr.status, 200);
    assert.strictEqual(env.counts().realSendCalls, 0, 'jdcheck.js must be answered without ever touching the real network');
  });

  // ---- XHR override URL targeting: 127.0.0.1:9666/flash/* intercepted, everything else passed through ----
  await check('XHR to 127.0.0.1:9666/flash/add is intercepted (never reaches the real network)', async () => {
    const env = loadInjectJS();
    const xhr = new env.sandbox.window.XMLHttpRequest();
    xhr.open('POST', 'http://127.0.0.1:9666/flash/add');
    xhr.send('urls=https://example.com/file');
    await new Promise((r) => setTimeout(r, 20));
    assert.strictEqual(xhr.status, 200);
    assert.strictEqual(xhr.responseText, 'success');
    assert.strictEqual(env.counts().realSendCalls, 0, 'a matching flash/add request must not call through to the real XHR send()');
    assert.strictEqual(env.relayedEvents.length, 1, 'exactly one relay event should have been dispatched for content-script.js');
  });

  await check('XHR to an unrelated host is NOT intercepted (passes through to the real network)', async () => {
    const env = loadInjectJS();
    const xhr = new env.sandbox.window.XMLHttpRequest();
    xhr.open('POST', 'https://example.com/flash/add');
    xhr.send('urls=https://example.com/file');
    assert.strictEqual(env.counts().realSendCalls, 1, 'a non-127.0.0.1:9666 URL must fall through to the real XHR send()');
    assert.strictEqual(env.relayedEvents.length, 0);
  });

  await check('XHR to 127.0.0.1 on a different port is NOT intercepted', async () => {
    const env = loadInjectJS();
    const xhr = new env.sandbox.window.XMLHttpRequest();
    xhr.open('POST', 'http://127.0.0.1:9667/flash/add');
    xhr.send('urls=https://example.com/file');
    assert.strictEqual(env.counts().realSendCalls, 1, 'only port 9666 is a CnL target — 9667 (the API port) must pass through untouched');
  });

  await check('fetch() to 127.0.0.1:9666/flash/addcrypted2 is intercepted', async () => {
    const env = loadInjectJS();
    const resp = await env.sandbox.window.fetch('http://127.0.0.1:9666/flash/addcrypted2', {
      method: 'POST',
      body: 'crypted=abc123',
    });
    const text = await resp.text();
    assert.strictEqual(text, 'success');
    assert.strictEqual(resp.status, 200);
    assert.strictEqual(env.counts().realFetchCalls, 0);
    assert.strictEqual(env.relayedEvents.length, 1);
    const relayed = JSON.parse(env.relayedEvents[0].detail);
    assert.strictEqual(relayed.path, '/flash/addcrypted2');
    assert.strictEqual(relayed.body, 'crypted=abc123');
  });

  await check('fetch() to an unrelated URL is NOT intercepted (passes through to the real network)', async () => {
    const env = loadInjectJS();
    const resp = await env.sandbox.window.fetch('https://example.com/api/whatever');
    assert.strictEqual(env.counts().realFetchCalls, 1);
    const text = await resp.text();
    assert.strictEqual(text, 'real-network-response');
  });

  // ---- form submissions to 127.0.0.1:9666 (link-protector helper popups) ----
  const helperFields = [
    ['passwords', 'site.example'],
    ['source', 'site.example'],
    ['package', 'Example Package'],
    ['jk', "function f(){ return '31323334353637383930313233343536';}"],
    ['crypted', 'Q1JZUFRFRA=='],
  ];

  await check('form.submit() to 127.0.0.1:9666/flash/addcrypted2 is relayed, not navigated', async () => {
    const env = loadInjectJS();
    const form = new env.sandbox.HTMLFormElement(
      { action: 'http://127.0.0.1:9666/flash/addcrypted2', method: 'POST', target: 'hidden' },
      helperFields
    );
    form.submit();
    assert.strictEqual(env.counts().realSubmitCalls, 0, 'the real form navigation must not start');
    assert.strictEqual(env.relayedEvents.length, 1);
    const relayed = JSON.parse(env.relayedEvents[0].detail);
    assert.strictEqual(relayed.path, '/flash/addcrypted2');
    assert.strictEqual(relayed.contentType, 'application/x-www-form-urlencoded');
    const params = new URLSearchParams(relayed.body);
    assert.strictEqual(params.get('crypted'), 'Q1JZUFRFRA==');
    assert.strictEqual(params.get('jk'), "function f(){ return '31323334353637383930313233343536';}");
    assert.strictEqual(params.get('package'), 'Example Package');
  });

  await check('form.submit() to an unrelated action is NOT intercepted', async () => {
    const env = loadInjectJS();
    const form = new env.sandbox.HTMLFormElement({ action: 'https://example.com/search', method: 'POST' }, [['q', 'x']]);
    form.submit();
    assert.strictEqual(env.counts().realSubmitCalls, 1);
    assert.strictEqual(env.relayedEvents.length, 0);
  });

  await check('submit event for a 127.0.0.1:9666 form is relayed and its navigation prevented', async () => {
    const env = loadInjectJS();
    const form = new env.sandbox.HTMLFormElement({ action: 'http://127.0.0.1:9666/flash/add', method: 'POST' }, [
      ['urls', 'https://example.com/file'],
    ]);
    assert.strictEqual(env.fireSubmit(form), true, 'the default navigation must be prevented');
    assert.strictEqual(env.relayedEvents.length, 1);
    assert.strictEqual(JSON.parse(env.relayedEvents[0].detail).path, '/flash/add');
  });

  await check('submit event honours the submitter formaction over the form action', async () => {
    const env = loadInjectJS();
    const form = new env.sandbox.HTMLFormElement({ action: 'https://example.com/elsewhere' }, [['urls', 'x']]);
    const submitter = { getAttribute: (n) => (n === 'formaction' ? 'http://127.0.0.1:9666/flash/add' : null) };
    assert.strictEqual(env.fireSubmit(form, submitter), true);
    assert.strictEqual(env.relayedEvents.length, 1);
  });

  await check('submit event for an unrelated form is left alone', async () => {
    const env = loadInjectJS();
    const form = new env.sandbox.HTMLFormElement({ action: 'https://example.com/login' }, [['user', 'x']]);
    assert.strictEqual(env.fireSubmit(form), false);
    assert.strictEqual(env.relayedEvents.length, 0);
  });

  // ---- MutationObserver: watches the right target with the right options ----
  await check('MutationObserver watches document for childList+subtree+attributes(src)', async () => {
    const env = loadInjectJS();
    assert.strictEqual(env.observerInstances.length, 1, 'exactly one MutationObserver should be created');
    const observer = env.observerInstances[0];
    assert.strictEqual(observer.observeCalls.length, 1, 'observe() should be called exactly once');
    const { target, options } = observer.observeCalls[0];
    assert.strictEqual(target, env.sandbox.document, 'must observe the whole document, not just <head> or <body>');
    assert.strictEqual(options.childList, true);
    assert.strictEqual(options.subtree, true);
    assert.strictEqual(options.attributes, true);
    // Array.from(...), not a direct deepStrictEqual against the sandbox's
    // own array: options.attributeFilter was created inside the vm
    // context, so it's an instance of *that* realm's Array — a different
    // constructor from this file's own Array even when the contents are
    // identical, which deepStrictEqual (correctly) treats as unequal.
    assert.deepStrictEqual(Array.from(options.attributeFilter), ['src'], 'must be scoped to the src attribute only, not every attribute mutation');
  });

  // ---- empty-container notice (service-worker.js + popup.js) ----
  await check('empty containers are counted, survive a later success, and clear once the popup shows them', async () => {
    const store = {};
    const sw = loadExtensionScript('service-worker.js', {
      store,
      respond: async (_url, init) =>
        new URLSearchParams(init.body).get('urls')
          ? new Response('success', { status: 200 })
          : new Response('no urls\n', { status: 400 }),
    });
    await Promise.all([sw.send('package=First.Example'), sw.send('package=Second.Example')]);
    await sw.send('package=Third.Example&urls=https://example.com/file');
    assert.strictEqual(store.lastCnl.ok, true);
    assert.strictEqual(store.emptyCnl.count, 2);
    assert.strictEqual(sw.badge.text, '2');

    const popup = loadExtensionScript('popup.js', { store, respond: async () => new Response('{}', { status: 200 }) });
    await new Promise((r) => setTimeout(r, 20));
    assert.strictEqual(popup.elements['empty-cnl'].hidden, false);
    assert.strictEqual(
      popup.elements['empty-cnl'].textContent,
      '2 containers contained no links (just now): First.Example, Second.Example'
    );
    assert.strictEqual(store.emptyCnl, undefined, 'the notice is seen once the popup opened');
  });

  await check('a rejected import is a failure, not an empty container', async () => {
    const store = {};
    const sw = loadExtensionScript('service-worker.js', {
      store,
      respond: async () => new Response('bad request\n', { status: 400 }),
    });
    await sw.send('package=Example');
    assert.strictEqual(store.lastCnl.ok, false);
    assert.strictEqual(store.lastCnl.empty, false);
    assert.strictEqual(store.emptyCnl, undefined);
    assert.strictEqual(sw.badge.text, '');
  });

  await check("Click'n'Load goes to hopperd's plain-HTTP port even when the Web UI uses https", async () => {
    const urls = [];
    const sw = loadExtensionScript('service-worker.js', {
      store: {},
      sync: { targetUrl: 'https://nas.example:8443' },
      respond: async (url) => {
        urls.push(url);
        return new Response('success', { status: 200 });
      },
    });
    await sw.send('urls=https://example.com/file');
    assert.deepStrictEqual(urls, ['http://nas.example:9666/flash/add']);
  });

  // ---- API token renewal (service-worker.js + popup.js) ----
  const HOUR = 3600;
  const jwt = (issuedAgo, expiresIn) => {
    const now = Math.floor(Date.now() / 1000);
    const payload = Buffer.from(JSON.stringify({ iat: now - issuedAgo, exp: now + expiresIn }));
    return `h.${payload.toString('base64url')}.s`;
  };
  // renew runs one alarm and returns the requests made.
  const renew = async (store, answer = () => new Response('{"token":"renewed"}', { status: 200 })) => {
    const calls = [];
    const sw = loadExtensionScript('service-worker.js', {
      store,
      sync: { targetUrl: 'https://nas.example' },
      respond: async (url, init) => {
        calls.push([init.method, url, init.headers.Authorization]);
        return answer();
      },
    });
    await sw.fireAlarms();
    return calls;
  };

  await check('the API token is renewed once half its lifetime is over', async () => {
    const old = jwt(13 * HOUR, 11 * HOUR);
    const store = { apiToken: old };
    assert.deepStrictEqual(await renew(store), [
      ['POST', 'https://nas.example:9667/api/v1/auth/refresh', `Bearer ${old}`],
    ]);
    assert.strictEqual(store.apiToken, 'renewed');
  });

  await check('a young, expired, missing or unreadable API token is left alone', async () => {
    for (const apiToken of [jwt(1 * HOUR, 23 * HOUR), jwt(25 * HOUR, -1 * HOUR), '', 'not-a-jwt']) {
      const store = { apiToken };
      assert.deepStrictEqual(await renew(store), []);
      assert.strictEqual(store.apiToken, apiToken);
    }
  });

  await check('a failed renewal keeps the token, and a newly saved token wins', async () => {
    const old = jwt(13 * HOUR, 11 * HOUR);
    const store = { apiToken: old };
    await renew(store, () => new Response('', { status: 503 }));
    assert.strictEqual(store.apiToken, old);
    await renew(store, () => {
      store.apiToken = 'saved-by-user';
      return new Response('{"token":"renewed"}', { status: 200 });
    });
    assert.strictEqual(store.apiToken, 'saved-by-user');
  });

  await check('the popup says when the API token has expired', async () => {
    for (const [apiToken, hidden] of [[jwt(25 * HOUR, -1 * HOUR), false], [jwt(1 * HOUR, 23 * HOUR), true], ['', true]]) {
      const popup = loadExtensionScript('popup.js', { store: { apiToken }, respond: async () => new Response('{}') });
      await new Promise((r) => setTimeout(r, 20));
      assert.strictEqual((popup.elements['token-notice'] || { hidden: true }).hidden, hidden);
    }
  });

  const failed = results.filter((r) => !r.ok);
  console.log(`\n${results.length - failed.length}/${results.length} checks passed.`);
  if (failed.length > 0) {
    process.exit(1);
  }
}

main().catch((err) => {
  console.error('validate-extension.js crashed:', err);
  process.exit(1);
});
