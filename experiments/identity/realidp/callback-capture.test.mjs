import assert from 'node:assert/strict';
import { EventEmitter } from 'node:events';
import { test } from 'node:test';
import { captureCallback } from './callback-capture.mjs';

const CALLBACK_URL = 'https://localhost:8443/callback';

class FakeCDP extends EventEmitter {
  calls = [];
  enabled = false;

  constructor(rejectMethod = null, failRequestAck = null) {
    super();
    this.rejectMethod = rejectMethod;
    this.failRequestAck = failRequestAck;
  }

  async send(method, params) {
    this.calls.push({ method, params });
    if (method === this.rejectMethod) throw new Error('synthetic CDP failure');
    if (method === 'Page.getFrameTree') return { frameTree: { frame: { id: 'main-frame' } } };
    if (method === 'Fetch.enable') this.enabled = true;
    if (method === 'Fetch.failRequest' && this.failRequestAck) return this.failRequestAck(params);
    return {};
  }
}

function pausedRequest(requestId, url, changes = {}) {
  return {
    requestId,
    frameId: 'main-frame',
    resourceType: 'Document',
    request: { url, method: 'GET' },
    ...changes,
  };
}

// Why: callback が RP に届く前に止まったことを、Fetch の応答確認より先に成功扱いしない。
// Risk: code/state を含む callback が RP に到達し、後続の PKCE・再利用・別 browser 検査を無効にする。
// Contract: POC-013 / callback_capture_before_rp。redirect 先と直接遷移を failRequest し、ack 後だけ URL を返す。
test('redirect and direct callback requests are aborted before capture succeeds', async () => {
  for (const redirected of [false, true]) {
    const cdp = new FakeCDP();
    const capture = { url: 'stale value', routeHit: true };
    let releaseAck;
    let resolveFailCall;
    const ack = new Promise((resolve) => {
      releaseAck = resolve;
    });
    const failCall = new Promise((resolve) => {
      resolveFailCall = resolve;
    });
    cdp.failRequestAck = (params) => {
      resolveFailCall(params);
      return ack;
    };
    const callback = `${CALLBACK_URL}?code=synthetic&state=synthetic`;
    const operation = captureCallback({
      cdp,
      callbackURL: CALLBACK_URL,
      capture,
      timeoutMs: 1_000,
      drive: async () => {
        assert.ok(cdp.enabled, 'navigation must wait for Fetch.enable');
        cdp.emit('Fetch.requestPaused', pausedRequest('request-target', callback, redirected ? { redirectedRequestId: 'redirect-source' } : {}));
      },
    });

    const params = await failCall;
    assert.ok(capture.routeHit && capture.url === null, 'capture URL must remain unset until failRequest is acknowledged');
    assert.ok(params.requestId === 'request-target' && params.errorReason === 'Aborted', 'the paused request must be aborted');
    releaseAck();
    const result = await operation;
    assert.ok(result === callback && capture.url === result, 'the callback URL must be returned after the abort acknowledgement');
    assert.ok(!cdp.calls.some(({ method }) => method === 'Fetch.continueRequest'), 'a callback must not be continued');
    assert.ok(cdp.listenerCount('Fetch.requestPaused') === 0, 'the listener must be removed after capture');
  }
});

// Why: broad CDP prefilter hits must not capture callback lookalikes or another frame's navigation.
// Risk: ordinary navigation is aborted, or an unrelated request becomes the private callback URL.
// Contract: POC-013 / callback_capture_before_rp。完全一致する main-frame GET Document だけを捕捉する。
test('nonmatching paused requests continue and only the main-frame callback is captured', async () => {
  const cdp = new FakeCDP();
  const capture = { url: null, routeHit: false };
  const callback = `${CALLBACK_URL}?code=synthetic&state=synthetic`;
  await captureCallback({
    cdp,
    callbackURL: CALLBACK_URL,
    capture,
    drive: async () => {
      assert.ok(cdp.enabled, 'navigation must wait for Fetch.enable');
      cdp.emit('Fetch.requestPaused', pausedRequest('suffix', `${CALLBACK_URL}-extra`));
      cdp.emit('Fetch.requestPaused', pausedRequest('subframe', callback, { frameId: 'child-frame' }));
      cdp.emit('Fetch.requestPaused', pausedRequest('post', callback, { request: { url: callback, method: 'POST' } }));
      cdp.emit('Fetch.requestPaused', pausedRequest('target', callback));
    },
  });

  const continued = cdp.calls.filter(({ method }) => method === 'Fetch.continueRequest').map(({ params }) => params.requestId);
  const failed = cdp.calls.filter(({ method }) => method === 'Fetch.failRequest').map(({ params }) => params.requestId);
  assert.ok(continued.length === 3 && ['suffix', 'subframe', 'post'].every((id) => continued.includes(id)), 'all prefilter false positives must continue');
  assert.ok(failed.length === 1 && failed[0] === 'target' && capture.url === callback, 'only the exact main-frame callback must be captured');
});

// Why: CDP errors and timeout must fail closed and cannot leave a stale callback or listener for a later attempt.
// Risk: a rejected enable/continue/fail/disable or timeout is reported as success, or a prior code is reused.
// Contract: POC-013 / callback_capture_before_rp。protocol failure・timeout は失敗し、再試行は新しい capture state を使う。
test('CDP failures and timeout reject capture and a retry cannot reuse a prior URL', async () => {
  const callback = `${CALLBACK_URL}?code=synthetic&state=synthetic`;
  const cases = [
    { method: 'Fetch.enable', routeHit: false, emit: () => {} },
    { method: 'Fetch.continueRequest', routeHit: false, emit: (cdp) => cdp.emit('Fetch.requestPaused', pausedRequest('ordinary', `${CALLBACK_URL}-extra`)) },
    { method: 'Fetch.failRequest', routeHit: true, emit: (cdp) => cdp.emit('Fetch.requestPaused', pausedRequest('target', callback)) },
    { method: 'Fetch.disable', routeHit: true, emit: (cdp) => cdp.emit('Fetch.requestPaused', pausedRequest('target', callback)) },
  ];
  for (const entry of cases) {
    const cdp = new FakeCDP(entry.method);
    const capture = { url: 'stale value', routeHit: true };
    await assert.rejects(
      captureCallback({
        cdp,
        callbackURL: CALLBACK_URL,
        capture,
        drive: async () => {
          entry.emit(cdp);
        },
      }),
      () => true,
    );
    assert.ok(capture.routeHit === entry.routeHit, 'failed capture must retain only whether a target was observed');
    assert.ok(cdp.listenerCount('Fetch.requestPaused') === 0, 'failed capture must remove its listener');
  }

  const timed = new FakeCDP();
  const timedCapture = { url: 'stale value', routeHit: true };
  await assert.rejects(
    captureCallback({
      cdp: timed,
      callbackURL: CALLBACK_URL,
      capture: timedCapture,
      timeoutMs: 1,
      drive: (signal) => new Promise((resolve) => signal.addEventListener('abort', resolve, { once: true })),
    }),
    () => true,
  );
  assert.ok(timedCapture.url === null && !timedCapture.routeHit, 'timeout must not return a stale callback URL');

  const retried = new FakeCDP();
  const retryResult = await captureCallback({
    cdp: retried,
    callbackURL: CALLBACK_URL,
    capture: timedCapture,
    drive: async () => retried.emit('Fetch.requestPaused', pausedRequest('new-target', callback)),
  });
  assert.ok(retryResult === callback, 'a later capture must return only its own URL');
});
