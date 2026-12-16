// Browser driver for the Pocket ID interoperability run.
//
// It runs inside the pinned Playwright image, joined to the Pocket ID network namespace, and does three things:
// 1. drives Pocket ID's own setup, client and sign-in screens with a virtual passkey,
// 2. starts the RP test binary as a child process and answers its browser requests over stdin/stdout,
// 3. writes one allowlisted result file. Nothing is printed: raw output stays in the private exchange directory.
import { chromium } from 'playwright';
import { captureCallback } from './callback-capture.mjs';
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import readline from 'node:readline';

const POCKET = 'https://localhost:1411';
const RP = 'https://localhost:8443';
const RP_CALLBACK = `${RP}/callback`;
const RP_COOKIE = '__Host-personal_os_session';
const EXCHANGE = '/exchange';
const SPKI = process.env.IDENTITY_REALIDP_SPKI ?? '';

class StepError extends Error {
  constructor(reason) {
    super(reason);
    this.reason = reason;
  }
}

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const items = [];
const record = (id, startedAt, reason, httpStatus = null) =>
  items.push({ id, status: reason ? 'fail' : 'pass', reason: reason || 'ok', http_status: httpStatus, elapsed_ms: Date.now() - startedAt });

// A step either completes or throws a StepError carrying one of the fixed reason codes.
async function observe(id, step) {
  const startedAt = Date.now();
  try {
    await step();
    record(id, startedAt, '');
    return true;
  } catch (error) {
    record(id, startedAt, error instanceof StepError ? error.reason : 'ui_step_failed');
    return false;
  }
}

// Stage handshake with the orchestrator, which checks every listener in the shared network namespace before it acknowledges.
async function stage(name) {
  fs.writeFileSync(`${EXCHANGE}/stage-${name}`, '');
  const deadline = Date.now() + 120_000;
  while (Date.now() < deadline) {
    if (fs.existsSync(`${EXCHANGE}/abort`)) break;
    if (fs.existsSync(`${EXCHANGE}/ack-${name}`)) return;
    await sleep(500);
  }
  throw new StepError('handshake_rejected');
}

if (!/^[A-Za-z0-9+/]{43}=$/.test(SPKI)) {
  throw new Error('harness input is missing');
}
setTimeout(() => process.exit(2), 15 * 60_000).unref();

// Only the CI leaf's public key is trusted without a chain; every other certificate error still fails.
const browser = await chromium.launch({
  headless: true,
  args: [`--ignore-certificate-errors-spki-list=${SPKI}`, '--host-resolver-rules=MAP localhost 127.0.0.1'],
});
let blockedRequests = 0;
let captureFailed = false;

async function newContext() {
  const context = await browser.newContext();
  await context.route('**/*', (route) => {
    const target = new URL(route.request().url());
    if (target.origin === POCKET || target.origin === RP) {
      return route.continue();
    }
    blockedRequests += 1;
    return route.abort();
  });
  return context;
}

const context = await newContext();
const page = await context.newPage();
const cdp = await context.newCDPSession(page);
let credentialsAdded = 0;
let credentialsAsserted = 0;
cdp.on('WebAuthn.credentialAdded', () => (credentialsAdded += 1));
cdp.on('WebAuthn.credentialAsserted', () => (credentialsAsserted += 1));
await cdp.send('WebAuthn.enable', { enableUI: false });
await cdp.send('WebAuthn.addVirtualAuthenticator', {
  options: {
    protocol: 'ctap2',
    ctap2Version: 'ctap2_1',
    transport: 'internal',
    hasResidentKey: true,
    hasUserVerification: true,
    isUserVerified: true,
    automaticPresenceSimulation: true,
  },
});

const visible = (locator) => locator.first().isVisible().catch(() => false);

// The buttons Pocket ID shows while it signs a user in or asks for consent, and its re-confirmation dialog.
const idpActions = [
  () => page.getByRole('button', { name: 'Sign in with passkey' }),
  () => page.getByRole('button', { name: /Don.t stay signed in/ }),
  () => page.getByRole('button', { name: /^Continue to / }),
  () => page.getByRole('button', { name: 'Continue with passkey' }),
];

async function advanceIdp(done, timeoutMs = 60_000, signal) {
  const deadline = Date.now() + timeoutMs;
  while (!signal?.aborted && Date.now() < deadline) {
    if (done()) return true;
    if (new URL(page.url()).origin === POCKET) {
      for (const action of idpActions) {
        const button = action();
        if (await visible(button)) {
          await button.first().click({ timeout: 5_000 }).catch(() => {});
          break;
        }
      }
    }
    await sleep(300);
  }
  return !signal?.aborted && done();
}

// Waits for a UI condition; Pocket ID's re-confirmation dialog is answered with the virtual passkey while waiting.
async function until(condition, timeoutMs = 30_000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (await Promise.resolve(condition()).catch(() => false)) return;
    const confirm = page.getByRole('button', { name: 'Continue with passkey' });
    if (await visible(confirm)) await confirm.first().click({ timeout: 5_000 }).catch(() => {});
    await sleep(300);
  }
  throw new StepError('ui_step_failed');
}

const atPath = (origin, pattern) => () => {
  const url = new URL(page.url());
  return url.origin === origin && pattern.test(url.pathname);
};

async function idpLogout() {
  await page.goto(`${POCKET}/logout`, { waitUntil: 'commit' });
  const signOut = page.getByRole('button', { name: 'Sign out' });
  await until(() => visible(signOut));
  await signOut.first().click();
  await until(() => visible(page.getByText('Signed out', { exact: true })));
}

// The control that sits in the same settings row as a piece of descriptive text.
const rowControl = (text, control) =>
  page.locator(`xpath=//*[text()[contains(., "${text}")]]/ancestor::*[.//${control}][1]//${control}`).first();
const SWITCH = 'button[@role="switch"]';
const SELECT = 'button[@role="combobox" or @aria-haspopup]';
const PKCE_ROW = 'Protects the sign-in against intercepted authorization codes';
const ALGORITHM_ROW = 'Signs the ID tokens';

// Setup, passkey registration, client creation, configuration read-back and a second sign-in with the same passkey.
async function bootstrap() {
  let clientID = '';
  let clientSecret = '';
  const ready = await observe('bootstrap_passkey_registration', async () => {
    const deadline = Date.now() + 150_000;
    for (;;) {
      const response = await page.goto(`${POCKET}/.well-known/openid-configuration`, { waitUntil: 'commit' }).catch(() => null);
      if (response && response.status() === 200) break;
      if (Date.now() > deadline) throw new StepError('timeout');
      await sleep(2_000);
    }
    await page.goto(`${POCKET}/signup/setup`);
    await page.getByLabel('First name').fill('Harness');
    await page.getByLabel('Username').fill('harness');
    await page.getByLabel('Email address').fill('harness@localhost.test');
    await page.getByRole('button', { name: 'Create admin account' }).click();
    await until(atPath(POCKET, /^\/signup\/welcome$/));
    await page.getByRole('button', { name: 'Continue' }).click();
    const addPasskey = page.getByRole('button', { name: 'Add passkey' });
    await until(() => visible(addPasskey), 60_000);
    await addPasskey.first().click();
    await until(atPath(POCKET, /^\/settings\/account/), 60_000);
    if (credentialsAdded !== 1) throw new StepError('ui_step_failed');
  });
  if (!ready) return null;

  const configured = await observe('bootstrap_client_configured', async () => {
    await page.goto(`${POCKET}/settings/admin/clients`);
    await page.getByRole('button', { name: 'Add client' }).first().click();
    await page.getByLabel('Name', { exact: true }).fill('identity-realidp-harness');
    const confidential = page.getByRole('radio', { name: /^Confidential/ });
    if ((await confidential.getAttribute('aria-checked')) !== 'true') throw new StepError('ui_step_failed');
    await page.getByLabel('Callback URL').fill(RP_CALLBACK);
    await page.getByRole('button', { name: 'Create client' }).click();
    await until(atPath(POCKET, /^\/settings\/admin\/clients\/[^/]+$/));
    clientID = decodeURIComponent(new URL(page.url()).pathname.split('/').pop());
    const created = page.getByTestId('created-client-secret');
    await until(() => visible(created));
    clientSecret = ((await created.textContent()) ?? '').trim();
    if (!clientID || !clientSecret) throw new StepError('ui_step_failed');

    const pkce = rowControl(PKCE_ROW, SWITCH);
    if ((await pkce.getAttribute('aria-checked')) !== 'true') await pkce.click();
    await page.getByText('Sign-out URLs, consent, PAR and token lifetimes').first().click();
    await rowControl(ALGORITHM_ROW, SELECT).click();
    await page.getByRole('option', { name: /^RS256/ }).or(page.getByText('RS256', { exact: true })).first().click();
    await page.getByRole('button', { name: 'Save' }).first().click();
    await until(async () => !(await visible(page.getByText(/unsaved change/))));

    await page.getByRole('tab', { name: /^Access/ }).click();
    await page.getByRole('radio', { name: /^All users/ }).click();
    await page.getByRole('button', { name: 'Allow all users' }).click();
    await until(() => visible(page.getByText('Sign-in access updated')));

    // Read back what the server stored, not what the form still shows.
    await page.reload();
    await page.getByRole('tab', { name: /^General/ }).click();
    const callbacks = page.locator('[data-testid^="callback-url-"]:not([data-testid$="-input"])');
    if ((await callbacks.count()) !== 1 || ((await callbacks.first().textContent()) ?? '').trim() !== RP_CALLBACK) throw new StepError('ui_step_failed');
    if ((await rowControl(PKCE_ROW, SWITCH).getAttribute('aria-checked')) !== 'true') throw new StepError('ui_step_failed');
    await page.getByText('Sign-out URLs, consent, PAR and token lifetimes').first().click();
    const stored = (await rowControl(ALGORITHM_ROW, SELECT).textContent()) ?? '';
    if (!stored.includes('RS256')) throw new StepError('ui_step_failed');
    fs.writeFileSync(`${EXCHANGE}/client-id`, clientID, { mode: 0o600 });
    fs.writeFileSync(`${EXCHANGE}/client-secret`, clientSecret, { mode: 0o600 });
    fs.chmodSync(`${EXCHANGE}/client-secret`, 0o600);
  });

  await observe('bootstrap_relogin_assertion', async () => {
    const before = credentialsAsserted;
    await idpLogout();
    await page.goto(`${POCKET}/login`, { waitUntil: 'commit' });
    const signedIn = await advanceIdp(() => new URL(page.url()).origin === POCKET && new URL(page.url()).pathname !== '/login');
    if (!signedIn || credentialsAsserted <= before) throw new StepError('ui_step_failed');
  });
  return configured ? { clientID } : null;
}

const snapshots = new Map();

function collectRpResponses() {
  const seen = [];
  const onResponse = (response) => {
    const url = new URL(response.url());
    if (url.origin === RP && response.request().resourceType() === 'document') seen.push({ path: url.pathname, status: response.status() });
  };
  page.on('response', onResponse);
  return { seen, stop: () => page.off('response', onResponse) };
}

function checkedURL(raw) {
  const url = new URL(raw);
  if (url.origin !== POCKET && url.origin !== RP) throw new StepError('unexpected_response');
  return url.toString();
}

// Diagnostics for a callback capture that did not complete. Every value is a fixed word, a boolean or a small number;
// nothing the page controls (query, fragment, cookie, code, button name, user name) is copied into them.
const diagnostics = [];
const DIAGNOSTIC_PATHS = new Set(['/', '/authorize', '/interaction', '/interaction/error', '/login', '/logout', '/callback', '/protected', '/csrf']);
const place = (raw) => {
  const url = new URL(raw);
  return { origin: url.origin === POCKET ? 'pocket' : url.origin === RP ? 'rp' : 'other', path: DIAGNOSTIC_PATHS.has(url.pathname) ? url.pathname : 'other' };
};
const gotoOutcome = (error) => {
  const message = String(error?.message);
  return message.includes('net::ERR_ABORTED') ? 'aborted' : message.includes('net::ERR_FAILED') ? 'failed' : 'other';
};

const handlers = {
  async rp_ready() {
    await stage('rp_up');
    return {};
  },
  async reset_rp_session() {
    await context.clearCookies({ name: RP_COOKIE });
    await context.clearCookies({ name: '_gorilla_csrf' });
    return {};
  },
  async login_rp() {
    const collector = collectRpResponses();
    try {
      await page.goto(`${RP}/login`, { waitUntil: 'commit' }).catch(() => {});
      const reachedProtected = atPath(RP, /^\/protected$/);
      // The page may still show an earlier /protected, so a callback response must have been seen on this run.
      if (!(await advanceIdp(() => reachedProtected() && collector.seen.some((entry) => entry.path === '/callback')))) {
        throw new StepError('ui_step_failed');
      }
      await sleep(300);
      return { responses: collector.seen };
    } finally {
      collector.stop();
    }
  },
  async capture_callback({ url }) {
    const capture = { url: null, routeHit: false };
    let goto = 'none';
    const chain = [];
    const mainNavigation = (request) => request.isNavigationRequest() && request.frame() === page.mainFrame();
    const note = (phase, request, status) => {
      if (mainNavigation(request) && chain.length < 10) chain.push({ phase, ...place(request.url()), status });
    };
    const onRequest = (request) => note('request', request, null);
    const onResponse = (response) => note('response', response.request(), response.status());
    const onFailed = (request) => note('failed', request, null);
    page.on('request', onRequest);
    page.on('response', onResponse);
    page.on('requestfailed', onFailed);
    try {
      const target = new URL(checkedURL(url));
      try {
        await captureCallback({
          cdp,
          callbackURL: RP_CALLBACK,
          capture,
          timeoutMs: 120_000,
          drive: async (signal) => {
            await page.goto(target.toString(), { waitUntil: 'commit' }).catch((error) => {
              goto = gotoOutcome(error);
            });
            if (signal.aborted) return;
            if (!(await advanceIdp(() => capture.url !== null, 60_000, signal))) throw new StepError('ui_step_failed');
          },
        });
      } catch (error) {
        captureFailed = true;
        const call = target.pathname === '/authorize' ? 'authorize' : target.pathname === '/login' ? 'rp_login' : null;
        if (!error.protocolFailure && call && diagnostics.length < 8) {
          const final = place(page.url());
          diagnostics.push({
            call,
            goto,
            route_hit: capture.routeHit,
            chain,
            final,
            visible: await Promise.all(idpActions.map((action) => visible(action()))),
            buttons: final.origin === 'pocket' ? Math.min(await page.getByRole('button').count().catch(() => 0), 20) : 0,
          });
        }
        throw new StepError(error instanceof StepError ? error.reason : 'ui_step_failed');
      }
      return { callback_url: capture.url };
    } finally {
      page.off('request', onRequest);
      page.off('response', onResponse);
      page.off('requestfailed', onFailed);
    }
  },
  async fresh_get({ urls }) {
    const other = await newContext();
    try {
      const tab = await other.newPage();
      const statuses = [];
      for (const target of urls) {
        const response = await tab.goto(checkedURL(target), { waitUntil: 'commit' });
        statuses.push(response ? response.status() : 0);
      }
      return { statuses };
    } finally {
      await other.close();
    }
  },
  async goto_main({ url }) {
    const response = await page.goto(checkedURL(url), { waitUntil: 'commit' });
    return { status: response ? response.status() : 0 };
  },
  async get_main({ path }) {
    const response = await page.goto(checkedURL(`${RP}${path}`), { waitUntil: 'commit' });
    return { status: response ? response.status() : 0 };
  },
  async snapshot_cookie({ name }) {
    const cookie = (await context.cookies(RP)).find((entry) => entry.name === RP_COOKIE);
    if (!cookie) throw new StepError('ui_step_failed');
    snapshots.set(name, cookie);
    return {};
  },
  async get_with_snapshot({ name, path }) {
    const cookie = snapshots.get(name);
    if (!cookie) throw new StepError('ui_step_failed');
    const other = await newContext();
    try {
      await other.addCookies([cookie]);
      const response = await (await other.newPage()).goto(checkedURL(`${RP}${path}`), { waitUntil: 'commit' });
      return { status: response ? response.status() : 0 };
    } finally {
      await other.close();
    }
  },
  async rp_logout() {
    const response = await page.goto(`${RP}/csrf`, { waitUntil: 'commit' });
    if (!response || response.status() !== 200) throw new StepError('unexpected_status');
    const token = (await response.text()).trim();
    const status = await page.evaluate(
      async (value) => (await fetch('/logout', { method: 'POST', headers: { 'X-CSRF-Token': value }, credentials: 'same-origin' })).status,
      token,
    );
    return { status };
  },
  async idp_logout() {
    await idpLogout();
    return {};
  },
  // After the IdP sign-out, a new authorization request must ask for authentication instead of completing by itself.
  async idp_reauth_probe() {
    await page.goto(`${RP}/login`, { waitUntil: 'commit' }).catch(() => {});
    const prompt = page.getByRole('button', { name: 'Sign in with passkey' });
    const deadline = Date.now() + 20_000;
    while (Date.now() < deadline) {
      if (new URL(page.url()).origin === RP && new URL(page.url()).pathname !== '/login') return { signin_prompt: false };
      if (await visible(prompt)) return { signin_prompt: true };
      await sleep(300);
    }
    return { signin_prompt: false };
  },
};

let goItems = [];
const bootstrapped = await bootstrap();
let exitCode = 0;
if (bootstrapped) {
  await stage('bootstrap_done');
  const child = spawn('/rp/rp-driver.test', ['-test.run=^TestRealIDPDriver$', '-test.timeout=10m'], {
    env: {
      IDENTITY_REALIDP_CLIENT_ID: bootstrapped.clientID,
      IDENTITY_REALIDP_CLIENT_SECRET_FILE: `${EXCHANGE}/client-secret`,
      IDENTITY_REALIDP_CSRF_KEY_FILE: '/secrets/csrf.key',
      IDENTITY_REALIDP_CA_FILE: '/tls/ca.pem',
      IDENTITY_REALIDP_TLS_CERT_FILE: '/tls/leaf.pem',
      IDENTITY_REALIDP_TLS_KEY_FILE: '/tls/leaf.key',
    },
    stdio: ['pipe', 'pipe', fs.openSync(`${EXCHANGE}/rp-stderr.log`, 'w', 0o600)],
  });
  const exited = new Promise((resolve) => child.on('exit', resolve));
  child.stdin.on('error', () => {});
  for await (const line of readline.createInterface({ input: child.stdout })) {
    let message;
    try {
      message = JSON.parse(line);
    } catch {
      continue;
    }
    if (!Number.isInteger(message.rpc) || typeof message.cmd !== 'string') continue;
    let reply;
    try {
      if (captureFailed && message.cmd !== 'result') {
        reply = { rpc: message.rpc, ok: false, code: 'ui_step_failed' };
      } else if (message.cmd === 'result') {
        goItems = Array.isArray(message.args?.items) ? message.args.items : [];
        reply = { rpc: message.rpc, ok: true, result: {} };
      } else if (Object.hasOwn(handlers, message.cmd)) {
        reply = { rpc: message.rpc, ok: true, result: await handlers[message.cmd](message.args ?? {}) };
      } else {
        reply = { rpc: message.rpc, ok: false, code: 'unexpected_response' };
      }
    } catch (error) {
      reply = { rpc: message.rpc, ok: false, code: error instanceof StepError ? error.reason : 'ui_step_failed' };
    }
    child.stdin.write(`${JSON.stringify(reply)}\n`);
  }
  exitCode = (await exited) ?? 1;
}

record('browser_origin_allowlist', Date.now(), blockedRequests === 0 ? '' : 'unexpected_response');
fs.writeFileSync(`${EXCHANGE}/result.json`, JSON.stringify({ items: [...items, ...goItems], rp_exit_code: exitCode, diagnostics }), { mode: 0o600 });
await browser.close();
