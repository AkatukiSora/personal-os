#!/usr/bin/env node
import { createHash } from 'node:crypto';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { mkdtemp, readFile, readdir, rm, mkdir, writeFile } from 'node:fs/promises';
import http from 'node:http';
import net from 'node:net';
import path from 'node:path';
import { pathToFileURL } from 'node:url';

export function screenshotClips(width, height) {
  if (!Number.isInteger(width) || width < 1 || !Number.isInteger(height) || height < 1) throw new Error('screenshot dimensions must be positive integers');
  const whole = { x: 0, y: 0, width, height, scale: 1 };
  const chunks = [];
  if (height > 16000) {
    for (let y = 0; y < height;) {
      const chunkHeight = Math.min(12000, height - y);
      chunks.push({ x: 0, y, width, height: chunkHeight, scale: 1 });
      if (y + chunkHeight >= height) break;
      y += chunkHeight - 200;
    }
  }
  return { whole, chunks };
}

function pngDimensions(image) {
  if (image.length < 24 || image.toString('hex', 0, 8) !== '89504e470d0a1a0a') throw new Error('captured screenshot is not a PNG');
  return { width: image.readUInt32BE(16), height: image.readUInt32BE(20) };
}

function parseArgs(argv) {
  const options = { widths: [360, 768, 1024, 1440], scheme: 'light', textScale: 1, reducedMotion: false };
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === '--reduced-motion') {
      options.reducedMotion = true;
    } else if (arg === '--fixtures' || arg === '--widths' || arg === '--chrome' || arg === '--axe' || arg === '--lane' || arg === '--text-scale' || arg === '--scheme' || arg === '--tags') {
      const value = argv[++i];
      if (!value) throw new Error(`${arg} requires a value`);
      if (arg === '--fixtures') options.fixtures = path.resolve(value);
      if (arg === '--widths') options.widths = value.split(',').map((width) => Number(width));
      if (arg === '--chrome') options.chrome = path.resolve(value);
      if (arg === '--axe') options.axe = path.resolve(value);
      if (arg === '--lane') options.lane = value;
      if (arg === '--text-scale') options.textScale = Number(value);
      if (arg === '--scheme') options.scheme = value;
      if (arg === '--tags') options.tags = value.split(',');
    } else {
      throw new Error(`unknown argument: ${arg}`);
    }
  }
  if (!options.fixtures || !options.chrome || !options.axe) throw new Error('--fixtures, --chrome, and --axe are required');
  if (!options.widths.length || options.widths.some((width) => !Number.isInteger(width) || width < 240 || width > 4096)) throw new Error('--widths must be comma-separated viewport widths from 240 to 4096');
  if (!Number.isFinite(options.textScale) || options.textScale < 1 || options.textScale > 3) throw new Error('--text-scale must be between 1 and 3');
  if (!['light', 'dark'].includes(options.scheme)) throw new Error('--scheme must be light or dark');
  options.tags ??= ['wcag2a', 'wcag2aa', 'wcag21aa'];
  if (!options.tags.length || options.tags.some((tag) => !/^wcag(?:2|21)[a-z]+$/.test(tag))) throw new Error('--tags must be comma-separated axe WCAG tags');
  if (options.axe && !path.isAbsolute(options.axe)) throw new Error('--axe must be an absolute path');
  if (options.lane && !/^[a-z][a-z0-9_]*$/.test(options.lane)) throw new Error('--lane must be a lowercase lane key');
  return options;
}

class CDP {
  constructor(socket) {
    this.socket = socket;
    this.nextID = 0;
    this.pending = new Map();
    this.listeners = new Map();
    socket.addEventListener('message', ({ data }) => {
      const message = JSON.parse(data);
      if (message.id !== undefined) {
        const pending = this.pending.get(message.id);
        if (!pending) return;
        this.pending.delete(message.id);
        if (message.error) pending.reject(new Error(`${pending.method}: ${message.error.message}`));
        else pending.resolve(message.result);
        return;
      }
      const listeners = this.listeners.get(message.method) ?? [];
      for (const listener of [...listeners]) listener(message.params);
    });
  }

  send(method, params = {}) {
    const id = ++this.nextID;
    return new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject, method });
      this.socket.send(JSON.stringify({ id, method, params }));
    });
  }

  once(method, timeout = 15000) {
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.off(method, listener);
        reject(new Error(`timed out waiting for ${method}`));
      }, timeout);
      const listener = (params) => {
        clearTimeout(timer);
        this.off(method, listener);
        resolve(params);
      };
      this.on(method, listener);
    });
  }

  on(method, listener) {
    const listeners = this.listeners.get(method) ?? [];
    listeners.push(listener);
    this.listeners.set(method, listeners);
  }

  off(method, listener) {
    const listeners = this.listeners.get(method) ?? [];
    this.listeners.set(method, listeners.filter((current) => current !== listener));
  }
}

async function freePort() {
  const server = net.createServer();
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const { port } = server.address();
  await new Promise((resolve, reject) => server.close((error) => error ? reject(error) : resolve()));
  return port;
}

async function startChrome(binary) {
  const port = await freePort();
  const profile = await mkdtemp(path.join('/opt/data/cache/scratch', 'personal-os-ui-chrome-'));
  const child = spawn(binary, [
    '--headless=new', '--no-sandbox', '--disable-gpu', '--disable-dev-shm-usage',
    `--remote-debugging-port=${port}`, `--user-data-dir=${profile}`, '--no-first-run', '--no-default-browser-check', 'about:blank',
  ], { detached: true, stdio: 'ignore' });
  child.on('error', (error) => { throw error; });
  const endpoint = `http://127.0.0.1:${port}`;
  const deadline = Date.now() + 20000;
  while (Date.now() < deadline) {
    if (child.exitCode !== null) throw new Error(`Chrome exited before CDP became ready (${child.exitCode})`);
    try {
      const response = await fetch(`${endpoint}/json/version`);
      if (response.ok) {
        const targetResponse = await fetch(`${endpoint}/json/new?about:blank`, { method: 'PUT' });
        if (!targetResponse.ok) throw new Error(`Chrome target creation returned ${targetResponse.status}`);
        const target = await targetResponse.json();
        return { child, endpoint, profile, target };
      }
    } catch (error) {
      if (error instanceof Error && error.message.startsWith('Chrome target')) throw error;
    }
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
  process.kill(-child.pid, 'SIGTERM');
  await once(child, 'exit');
  await rm(profile, { recursive: true, force: true });
  throw new Error('Chrome CDP endpoint did not become ready in 20 seconds');
}

function resolveFixturePath(root, relative, label) {
  if (typeof relative !== 'string' || relative.length === 0 || path.isAbsolute(relative)) throw new Error(`${label}: expected a relative fixture path`);
  const resolved = path.resolve(root, relative);
  const fromRoot = path.relative(root, resolved);
  if (fromRoot === '..' || fromRoot.startsWith(`..${path.sep}`) || path.isAbsolute(fromRoot)) throw new Error(`${label}: path escapes the fixture root`);
  return resolved;
}

async function loadFixture(fixtures, lane) {
  const assetsManifest = JSON.parse(await readFile(path.join(fixtures, 'assets.json'), 'utf8'));
  if (assetsManifest.version !== 2 || !Array.isArray(assetsManifest.assets)) throw new Error('unsupported UI assets manifest');
  const assets = new Map();
  for (const asset of assetsManifest.assets) {
    const bytes = await readFile(resolveFixturePath(fixtures, asset.path, `asset ${asset.url}`));
    const hash = createHash('sha256').update(bytes).digest('hex');
    const urlHash = path.basename(asset.url).match(/\.([0-9a-f]{64})\.css$/)?.[1];
    if (!urlHash || hash !== urlHash || asset.etag !== `"${hash}"` || bytes.length !== asset.bytes || assets.has(asset.url)) throw new Error(`fixture asset integrity mismatch: ${asset.url}`);
    assets.set(asset.url, { ...asset, bytes });
  }
  const manifestDir = path.join(fixtures, 'manifests');
  const manifestNames = (await readdir(manifestDir)).filter((name) => name.endsWith('.json')).sort();
  const lanes = new Map();
  for (const name of manifestNames) {
    const manifest = JSON.parse(await readFile(path.join(manifestDir, name), 'utf8'));
    if (manifest.version !== 2 || typeof manifest.lane !== 'string' || !Array.isArray(manifest.pages) || lanes.has(manifest.lane)) throw new Error(`unsupported or duplicate UI lane manifest: ${name}`);
    lanes.set(manifest.lane, manifest);
  }
  if (lane && !lanes.has(lane)) throw new Error(`UI lane manifest not found: ${lane}`);
  const pages = [];
  const selectedManifests = lane ? [[lane, lanes.get(lane)]] : [...lanes.entries()];
  const seenPaths = new Set();
  for (const [laneName, manifest] of selectedManifests) {
    for (const page of manifest.pages) {
      if (typeof page.name !== 'string' || !page.name || !Array.isArray(page.asset_urls) || !Array.isArray(page.states)) throw new Error(`${laneName}: invalid page record`);
      if (seenPaths.has(page.path)) throw new Error(`${laneName}/${page.name}: duplicate page path`);
      seenPaths.add(page.path);
      const html = await readFile(resolveFixturePath(fixtures, page.path, `${laneName}/${page.name}`), 'utf8');
      const links = [...html.matchAll(/<link\s+rel="stylesheet"\s+href="([^"]+)"/g)].map((match) => match[1]);
      if (JSON.stringify(links) !== JSON.stringify(page.asset_urls)) throw new Error(`${laneName}/${page.name}: exported stylesheet list differs from the HTML`);
      if (links.some((url) => !assets.has(url))) throw new Error(`${laneName}/${page.name}: stylesheet URL is not present in the manifest`);
      if (/<style\b/i.test(html) || /\sstyle\s*=/i.test(html)) throw new Error(`${laneName}/${page.name}: inline style found`);
      pages.push({ ...page, lane: laneName, html });
    }
  }
  if (pages.length === 0) throw new Error('no fixture pages selected');
  return { pages, assets };
}

function startFixtureServer(pages, assets) {
  const pageMap = new Map(pages.map((page) => [`/${page.path}`, page]));
  const server = http.createServer((request, response) => {
    const url = new URL(request.url, 'http://127.0.0.1');
    if (request.method !== 'GET' && request.method !== 'HEAD') {
      response.writeHead(405, { Allow: 'GET, HEAD', 'Cache-Control': 'no-store' });
      response.end();
      return;
    }
    const asset = assets.get(url.pathname);
    if (asset) {
      response.writeHead(200, {
        'Content-Type': asset.content_type,
        'Content-Length': String(asset.bytes.length),
        'Cache-Control': asset.cache_control,
        ETag: asset.etag,
        'X-Content-Type-Options': 'nosniff',
      });
      response.end(request.method === 'HEAD' ? undefined : asset.bytes);
      return;
    }
    const page = pageMap.get(url.pathname);
    if (page) {
      const html = Buffer.from(page.html);
      response.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Content-Length': String(html.length), 'Cache-Control': 'no-store' });
      response.end(request.method === 'HEAD' ? undefined : html);
      return;
    }
    response.writeHead(404, { 'Cache-Control': 'no-store' });
    response.end('not found');
  });
  return server;
}

async function verifyNotificationTabFocus(cdp, pageURL, textScale) {
  const loaded = cdp.once('Page.loadEventFired');
  await cdp.send('Page.navigate', { url: pageURL });
  await loaded;
  await cdp.send('Runtime.evaluate', { awaitPromise: true, returnByValue: true, expression: `(async () => {
    await document.fonts.ready;
    const elements = [...document.querySelectorAll('*')];
    const fontSizes = elements.map((element) => [element, Number.parseFloat(getComputedStyle(element).fontSize)]);
    for (const [element, fontSize] of fontSizes) {
      if (Number.isFinite(fontSize) && fontSize > 0) element.style.setProperty('font-size', String(fontSize * ${textScale}) + 'px', 'important');
    }
    await document.fonts.ready;
    await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  })()` });
  const tab = async () => {
    await cdp.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9 });
    await cdp.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9 });
    const result = await cdp.send('Runtime.evaluate', { returnByValue: true, expression: `(() => {
      const element = document.activeElement;
      const style = getComputedStyle(element);
      const rect = element.getBoundingClientRect();
      return { skipLink: element.matches('.ui-skip-link'), seenButton: element.matches('.notification-action-list button') && element.textContent.trim() === '見た',
        label: element.textContent.trim(), outlineStyle: style.outlineStyle, outlineWidth: style.outlineWidth,
        visible: rect.width > 0 && rect.height > 0 };
    })()` });
    return result.result.value;
  };
  const first = await tab();
  if (!first.skipLink || first.outlineStyle === 'none' || Number.parseFloat(first.outlineWidth) < 2 || !first.visible) {
    throw new Error(`first real Tab did not focus the visible skip link: ${JSON.stringify(first)}`);
  }
  for (let index = 0; index < 100; index += 1) {
    const current = await tab();
    if (current.seenButton) {
      if (current.outlineStyle === 'none' || Number.parseFloat(current.outlineWidth) < 2 || !current.visible) {
        throw new Error(`real Tab focused the seen button without a visible focus indicator: ${JSON.stringify(current)}`);
      }
      return { skipLink: first, seenButton: current, tabSteps: index + 2 };
    }
  }
  throw new Error('real Tab did not reach the first notification seen button within 100 steps');
}

async function main() {
  const options = parseArgs(process.argv.slice(2));
  if (options.axe && !path.isAbsolute(options.axe)) throw new Error('--axe must be an absolute path');
  const axeSource = options.axe ? await readFile(options.axe, 'utf8') : null;
  const { pages, assets } = await loadFixture(options.fixtures, options.lane);
  const fixtureServer = startFixtureServer(pages, assets);
  fixtureServer.listen(0, '127.0.0.1');
  await once(fixtureServer, 'listening');
  const origin = `http://127.0.0.1:${fixtureServer.address().port}`;
  const chrome = await startChrome(options.chrome);
  let socket;
  try {
    socket = new WebSocket(chrome.target.webSocketDebuggerUrl);
    await new Promise((resolve, reject) => {
      socket.addEventListener('open', resolve, { once: true });
      socket.addEventListener('error', reject, { once: true });
    });
    const cdp = new CDP(socket);
    await cdp.send('Page.enable');
    await cdp.send('Runtime.enable');
    await cdp.send('Network.enable');
    const requests = [];
    const responses = [];
    const cachedRequestIDs = new Set();
    const previouslyLoadedAssets = new Set();
    const cachedAssets = new Set();
    cdp.on('Network.requestWillBeSent', (event) => requests.push(event.request.url));
    cdp.on('Network.requestServedFromCache', (event) => cachedRequestIDs.add(event.requestId));
    cdp.on('Network.responseReceived', (event) => {
      const fromCache = event.response.fromDiskCache || cachedRequestIDs.has(event.requestId);
      responses.push({ url: event.response.url, status: event.response.status, fromCache });
      if (fromCache) cachedAssets.add(event.response.url);
    });
    if (axeSource) await cdp.send('Page.addScriptToEvaluateOnNewDocument', { source: axeSource });

    const screenshotDir = path.join(options.fixtures, 'screenshots');
    await mkdir(screenshotDir, { recursive: true });
    let screenshotCount = 0;
    let axeCount = 0;
    const measurements = [];
    for (const page of pages) {
      for (const width of options.widths) {
        requests.length = 0;
        responses.length = 0;
        cachedAssets.clear();
        await cdp.send('Emulation.setDeviceMetricsOverride', { width, height: 900, deviceScaleFactor: 1, mobile: false });
        await cdp.send('Emulation.setEmulatedMedia', { features: [
          { name: 'prefers-color-scheme', value: options.scheme },
          { name: 'prefers-reduced-motion', value: options.reducedMotion ? 'reduce' : 'no-preference' },
        ] });
        const loaded = cdp.once('Page.loadEventFired');
        await cdp.send('Page.navigate', { url: `${origin}/${page.path}` });
        await loaded;
        const inspection = await cdp.send('Runtime.evaluate', { awaitPromise: true, returnByValue: true, expression: `(async () => {
          await document.fonts.ready;
          const links = [...document.querySelectorAll('link[rel="stylesheet"]')];
          const root = document.documentElement;
          const inlineStyleCount = document.querySelectorAll('style, [style]').length;
          const elements = [...document.querySelectorAll('*')];
          const originalFontSizes = elements.map((element) => [element, Number.parseFloat(getComputedStyle(element).fontSize)]);
          const scale = ${options.textScale};
          if (scale > 1) {
            for (const [element, fontSize] of originalFontSizes) {
              if (Number.isFinite(fontSize) && fontSize > 0) element.style.setProperty('font-size', String(fontSize * scale) + 'px', 'important');
            }
            await document.fonts.ready;
            await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
          }
          const clipping = elements.flatMap((element) => {
            const style = getComputedStyle(element);
            const textInputViewport = element instanceof HTMLInputElement && element.type === 'text';
            const horizontal = !textInputViewport && element.scrollWidth > element.clientWidth + 1;
            const vertical = element.scrollHeight > element.clientHeight + 1 && ['hidden', 'clip'].includes(style.overflowY);
            if (!horizontal && !vertical) return [];
            const selector = element.id ? '#' + CSS.escape(element.id) : element.tagName.toLowerCase() + (element.classList.length ? '.' + [...element.classList].map((name) => CSS.escape(name)).join('.') : '');
            return [{ selector, horizontal, vertical, overflowX: style.overflowX, overflowY: style.overflowY,
              scrollWidth: element.scrollWidth, clientWidth: element.clientWidth, scrollHeight: element.scrollHeight, clientHeight: element.clientHeight }];
          });
          const navigation = [...document.querySelectorAll('nav.ui-nav')].map((nav) => {
            const style = getComputedStyle(nav);
            const links = [...nav.querySelectorAll('a')].map((link) => {
              const rect = link.getBoundingClientRect();
              return { label: link.textContent.trim(), width: rect.width, height: rect.height, current: link.getAttribute('aria-current') };
            });
            return { id: nav.id, label: nav.getAttribute('aria-label'), display: style.display,
              columns: style.display === 'grid' ? style.gridTemplateColumns.split(/\\s+/).length : 0,
              gap: Number.parseFloat(style.columnGap), links };
          });
          const finalFontSizes = elements.map((element) => Number.parseFloat(getComputedStyle(element).fontSize));
          const main = document.querySelector('.ui-main');
          const footer = document.querySelector('.ui-footer');
          return { title: document.title, innerWidth, clientWidth: root.clientWidth, scrollWidth: root.scrollWidth,
            inlineStyles: inlineStyleCount,
            stylesheets: links.map((link) => ({ href: link.href, loaded: Boolean(link.sheet) })),
            focusTarget: Boolean(document.querySelector('.ui-skip-link')),
            rootFontSize: Number.parseFloat(getComputedStyle(root).fontSize),
            footerPosition: footer ? getComputedStyle(footer).position : null,
            mainBottom: main ? main.getBoundingClientRect().bottom : null,
            footerTop: footer ? footer.getBoundingClientRect().top : null,
            scrollHeight: root.scrollHeight,
            scale, scaledElements: scale > 1 ? originalFontSizes.length : 0,
            fontSizeBeforeMin: originalFontSizes.reduce((min, [, value]) => Math.min(min, value), Infinity),
            fontSizeBeforeMax: originalFontSizes.reduce((max, [, value]) => Math.max(max, value), 0),
            fontSizeAfterMin: finalFontSizes.reduce((min, value) => Math.min(min, value), Infinity),
            fontSizeAfterMax: finalFontSizes.reduce((max, value) => Math.max(max, value), 0),
            navigation, clipping, mediaQuery48Rem: matchMedia('(min-width: 48rem)').matches };
        })()` });
        const result = inspection.result.value;
        const topNavigation = result.navigation.find((item) => item.id === 'navigation-top');
        const endNavigation = result.navigation.find((item) => item.id === 'navigation-end');
        const expectedEndDisplay = result.mediaQuery48Rem ? 'none' : 'grid';
        if (result.navigation.length !== 2 || !topNavigation || !endNavigation || topNavigation.label !== 'メイン（上部）' || endNavigation.label !== 'メイン（末尾）') throw new Error(`${page.name} at ${width}px is missing distinct navigation landmarks: ${JSON.stringify(result.navigation)}`);
        if (endNavigation.display !== expectedEndDisplay || result.footerPosition !== 'static' || result.footerTop + 1 < result.mainBottom) throw new Error(`${page.name} at ${width}px has misplaced end navigation: ${JSON.stringify(result)}`);
        if (topNavigation.links.length !== endNavigation.links.length || topNavigation.links.some((link) => link.width < 48 || link.height < 48)) throw new Error(`${page.name} at ${width}px has inconsistent or undersized navigation targets: ${JSON.stringify(result.navigation)}`);
        if (expectedEndDisplay === 'grid' && (endNavigation.columns !== 2 || endNavigation.gap < 8 || endNavigation.links.some((link) => link.width < 48 || link.height < 48))) throw new Error(`${page.name} at ${width}px violates the end-navigation target grid: ${JSON.stringify(endNavigation)}`);
        if (result.innerWidth !== width || result.scrollWidth > result.clientWidth || result.inlineStyles !== 0 || !result.focusTarget || result.clipping.length) throw new Error(`${page.name} at ${width}px scale ${options.textScale} failed DOM/layout checks: ${JSON.stringify(result)}`);
        if (result.stylesheets.length !== page.asset_urls.length || result.stylesheets.some((sheet, index) => !sheet.loaded || sheet.href !== `${origin}${page.asset_urls[index]}`)) throw new Error(`${page.name} at ${width}px has missing or out-of-order CSS: ${JSON.stringify(result.stylesheets)}`);
        const foreignRequests = requests.filter((url) => new URL(url).origin !== origin);
        if (foreignRequests.length) throw new Error(`${page.name} made external requests: ${foreignRequests.join(', ')}`);
        const missingAssetResponses = page.asset_urls.filter((url) => !responses.some((response) => response.url === `${origin}${url}` && response.status === 200));
        if (missingAssetResponses.length) throw new Error(`${page.name} has CSS responses without HTTP 200: ${missingAssetResponses.join(', ')}`);
        const reusedCandidates = page.asset_urls.filter((url) => previouslyLoadedAssets.has(url));
        if (reusedCandidates.length && !reusedCandidates.some((url) => cachedAssets.has(`${origin}${url}`))) throw new Error(`${page.name} did not reuse any fresh immutable CSS response from browser cache`);
        if (responses.some((response) => page.asset_urls.includes(new URL(response.url).pathname) && response.status === 304)) throw new Error(`${page.name} revalidated a fresh immutable CSS response instead of reusing it`);
        page.asset_urls.forEach((url) => previouslyLoadedAssets.add(url));
        const layout = await cdp.send('Page.getLayoutMetrics');
        const contentWidth = Math.ceil(layout.cssContentSize.width);
        const cssContentHeight = Math.ceil(layout.cssContentSize.height);
        const contentHeight = cssContentHeight;
        const clipSet = screenshotClips(contentWidth, contentHeight);
        const wholeImage = Buffer.from((await cdp.send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: true, clip: clipSet.whole })).data, 'base64');
        const wholeDimensions = pngDimensions(wholeImage);
        if (wholeDimensions.width !== contentWidth || wholeDimensions.height !== contentHeight) {
          throw new Error(`${page.name} at ${width}px full PNG dimensions ${wholeDimensions.width}x${wholeDimensions.height} differ from ${contentWidth}x${contentHeight}`);
        }
        const screenshotBase = `${page.lane}-${page.name}-${options.scheme}-${width}px-text-${options.textScale}x`;
        const wholeFile = `${screenshotBase}-full.png`;
        await writeFile(path.join(screenshotDir, wholeFile), wholeImage);
        screenshotCount += 1;
        const chunkReports = [];
        let coverEnd = 0;
        for (const [index, clip] of clipSet.chunks.entries()) {
          if (clip.y > coverEnd) throw new Error(`${page.name} at ${width}px screenshot chunks have a gap before y=${clip.y}`);
          const image = Buffer.from((await cdp.send('Page.captureScreenshot', { format: 'png', captureBeyondViewport: true, clip })).data, 'base64');
          const dimensions = pngDimensions(image);
          if (dimensions.width !== clip.width || dimensions.height !== clip.height) {
            throw new Error(`${page.name} at ${width}px chunk ${index + 1} PNG dimensions ${dimensions.width}x${dimensions.height} differ from ${clip.width}x${clip.height}`);
          }
          const file = `${screenshotBase}-part-${String(index + 1).padStart(3, '0')}.png`;
          await writeFile(path.join(screenshotDir, file), image);
          screenshotCount += 1;
          chunkReports.push({ clip, png: dimensions, file });
          coverEnd = Math.max(coverEnd, clip.y + clip.height);
        }
        if (clipSet.chunks.length && coverEnd < contentHeight) throw new Error(`${page.name} at ${width}px screenshot chunks end at ${coverEnd}, before document end ${contentHeight}`);
        const screenshotCoverage = {
          document: { width: contentWidth, height: contentHeight, cssContentSize: { width: contentWidth, height: cssContentHeight }, domScrollHeight: result.scrollHeight },
          whole: { clip: clipSet.whole, png: wholeDimensions, file: wholeFile },
          chunks: chunkReports,
          coverEnd: clipSet.chunks.length ? coverEnd : contentHeight,
          chunkCoverageComplete: clipSet.chunks.length === 0 || coverEnd >= contentHeight,
        };
        measurements.push({ page: page.name, lane: page.lane, width, ...result, screenshotCoverage });
        if (axeSource) {
          const audit = await cdp.send('Runtime.evaluate', { awaitPromise: true, returnByValue: true, expression: `axe.run(document, { runOnly: { type: 'tag', values: ${JSON.stringify(options.tags)} } }).then((result) => ({ violations: result.violations.map((item) => ({ id: item.id, impact: item.impact, nodes: item.nodes.map((node) => node.target) })), incomplete: result.incomplete.map((item) => ({ id: item.id, nodes: item.nodes.map((node) => node.target) })) }))` });
          const report = audit.result.value;
          if (report.violations.length || report.incomplete.length) throw new Error(`${page.name} at ${width}px axe requires follow-up: ${JSON.stringify(report)}`);
          axeCount += 1;
        }
      }
    }
    const notificationPage = pages.find((page) => page.lane === 'notifications' && page.name === 'mixed-20-with-next');
    let tabFocus = null;
    if (notificationPage) {
      await cdp.send('Emulation.setDeviceMetricsOverride', { width: options.widths[0], height: 900, deviceScaleFactor: 1, mobile: false });
      tabFocus = await verifyNotificationTabFocus(cdp, `${origin}/${notificationPage.path}`, options.textScale);
    }
    const expectedAxeRuns = pages.length * options.widths.length;
    if (axeCount !== expectedAxeRuns) throw new Error(`axe coverage mismatch: completed ${axeCount} runs, expected ${expectedAxeRuns}`);
    console.log(JSON.stringify({ pages: pages.length, widths: options.widths, screenshots: screenshotCount, axeRuns: axeCount,
      expectedAxeRuns, tabFocusChecks: tabFocus ? 2 : 0, tabFocus, tags: options.tags, scheme: options.scheme,
      reducedMotion: options.reducedMotion, textScale: options.textScale, measurements }, null, 2));
  } finally {
    if (socket && socket.readyState === WebSocket.OPEN) socket.close();
    if (chrome.child.exitCode === null) {
      const stopped = once(chrome.child, 'exit');
      process.kill(-chrome.child.pid, 'SIGTERM');
      await stopped;
    }
    await new Promise((resolve, reject) => fixtureServer.close((error) => error ? reject(error) : resolve()));
    await rm(chrome.profile, { recursive: true, force: true });
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(path.resolve(process.argv[1])).href) {
  main().catch((error) => {
    console.error(error instanceof Error ? error.stack : error);
    process.exitCode = 1;
  });
}
