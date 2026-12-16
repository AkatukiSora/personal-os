const protocolFailure = (cause) => Object.assign(new Error('callback capture failed', { cause }), { protocolFailure: true });

const send = async (cdp, method, params) => {
  try {
    return await cdp.send(method, params);
  } catch (error) {
    throw protocolFailure(error);
  }
};

export async function captureCallback({ cdp, callbackURL, capture, drive, timeoutMs = 120_000 }) {
  capture.url = null;
  capture.routeHit = false;

  const { frameTree } = await send(cdp, 'Page.getFrameTree');
  const mainFrameId = frameTree.frame.id;
  const callback = new URL(callbackURL);
  const handlers = new Set();
  const controller = new AbortController();
  let timedOut = false;
  let timer;
  let resolveCaptured;
  const captured = new Promise((resolve) => {
    resolveCaptured = resolve;
  });
  let resolveFailure;
  const failed = new Promise((resolve) => {
    resolveFailure = resolve;
  });
  let failure;
  let driveTask;

  const fail = (error) => {
    if (failure === undefined) {
      failure = error;
      resolveFailure();
    }
  };
  const onRequestPaused = (event) => {
    const task = (async () => {
      let url;
      try {
        url = new URL(event.request.url);
      } catch (error) {
        capture.routeHit = true;
        await send(cdp, 'Fetch.failRequest', { requestId: event.requestId, errorReason: 'Aborted' });
        throw protocolFailure(error);
      }
      const target =
        event.frameId === mainFrameId &&
        event.request.method === 'GET' &&
        event.resourceType === 'Document' &&
        url.origin === callback.origin &&
        url.pathname === callback.pathname;
      if (!target) {
        await send(cdp, 'Fetch.continueRequest', { requestId: event.requestId });
        return;
      }
      capture.routeHit = true;
      await send(cdp, 'Fetch.failRequest', { requestId: event.requestId, errorReason: 'Aborted' });
      if (capture.url === null) {
        capture.url = event.request.url;
        resolveCaptured();
      }
    })();
    handlers.add(task);
    void task.then(
      () => handlers.delete(task),
      (error) => {
        handlers.delete(task);
        fail(error);
      },
    );
  };

  cdp.on('Fetch.requestPaused', onRequestPaused);
  try {
    await send(cdp, 'Fetch.enable', {
      patterns: [{ urlPattern: `${callbackURL}*`, resourceType: 'Document', requestStage: 'Request' }],
      handleAuthRequests: false,
    });
    const timeout = new Promise((resolve) => {
      timer = setTimeout(() => {
        timedOut = true;
        resolve('timeout');
      }, timeoutMs);
    });
    driveTask = Promise.resolve().then(() => drive(controller.signal));
    const outcome = await Promise.race([
      captured.then(() => 'captured'),
      driveTask.then(() => 'drive-finished'),
      failed.then(() => 'failed'),
      timeout,
    ]);

    if (outcome === 'timeout' || outcome === 'failed') {
      controller.abort();
      await driveTask.catch(() => {});
      throw failure ?? protocolFailure(new Error('callback capture timed out'));
    }
    await driveTask;
    while (handlers.size > 0) await Promise.allSettled([...handlers]);
    if (failure) throw failure;
    if (timedOut || capture.url === null) throw protocolFailure(new Error('callback capture did not complete'));
    return capture.url;
  } finally {
    controller.abort();
    clearTimeout(timer);
    if (driveTask) await driveTask.catch(() => {});
    while (handlers.size > 0) await Promise.allSettled([...handlers]);
    try {
      await send(cdp, 'Fetch.disable');
    } finally {
      cdp.off('Fetch.requestPaused', onRequestPaused);
    }
  }
}
