import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { spawnSync } from 'node:child_process';
import { mkdtemp, mkdir, rm, writeFile } from 'node:fs/promises';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { screenshotClips } from './check.mjs';

const repositoryRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
const checker = path.join(repositoryRoot, 'scripts/ui/check.mjs');
const chrome = '/opt/hermes/tools/chromium-1254/chrome-linux64/chrome';

test('full-page screenshot clips preserve exact tall-page coverage boundaries', () => {
  for (const [height, chunkCount] of [[15999, 0], [16000, 0], [16001, 2], [48000, 5]]) {
    const { whole, chunks } = screenshotClips(320, height);
    assert.deepEqual(whole, { x: 0, y: 0, width: 320, height, scale: 1 });
    assert.equal(chunks.length, chunkCount, `${height}px chunk count`);
    let coverEnd = 0;
    for (const clip of chunks) {
      assert.equal(clip.x, 0);
      assert.equal(clip.width, 320);
      assert.ok(clip.height > 0 && clip.height <= 12000);
      assert.ok(clip.y <= coverEnd, `gap before y=${clip.y}`);
      coverEnd = Math.max(coverEnd, clip.y + clip.height);
    }
    assert.equal(chunks.length ? coverEnd : height, height, `${height}px coverage end`);
  }
});

test('CLI detects an overflow introduced only by 200% text scaling', async () => {
  assert.ok(process.env.AXE_SOURCE, 'AXE_SOURCE must point to the pinned axe-core file');
  const fixtures = await mkdtemp('/opt/data/cache/scratch/personal-os-ui-scale-test-');
  try {
    await mkdir(path.join(fixtures, 'pages/synthetic'), { recursive: true });
    await mkdir(path.join(fixtures, 'manifests'), { recursive: true });
    await mkdir(path.join(fixtures, 'assets'), { recursive: true });

    const css = Buffer.from('.ui-nav-end{display:grid;grid-template-columns:repeat(2,minmax(48px,1fr));gap:8px}.ui-nav a{display:inline-flex;box-sizing:border-box;min-width:48px;min-height:48px;align-items:center;padding:8px;color:#111;background:#fff}.scale-sensitive{box-sizing:border-box;width:192px;height:48px;overflow:hidden;white-space:nowrap;font-size:16px;color:#111;background:#fff}');
    const hash = createHash('sha256').update(css).digest('hex');
    const assetURL = `/assets/ui.${hash}.css`;
    const assetPath = `assets/ui.${hash}.css`;
    const html = `<!doctype html><html lang="ja"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>文字拡大検証</title><link rel="stylesheet" href="${assetURL}"></head><body><a class="ui-skip-link" href="#main">本文へ移動</a><nav id="navigation-top" class="ui-nav ui-nav-top" aria-label="メイン（上部）"><a href="#main">本文</a><a href="#main">設定</a></nav><main id="main" class="ui-main"><p class="scale-sensitive">日本語テキスト</p></main><footer class="ui-footer"><nav id="navigation-end" class="ui-nav ui-nav-end" aria-label="メイン（末尾）"><a href="#main">本文</a><a href="#main">設定</a></nav></footer></body></html>`;
    await writeFile(path.join(fixtures, assetPath), css);
    await writeFile(path.join(fixtures, 'pages/synthetic/overflow.html'), html);
    await writeFile(path.join(fixtures, 'assets.json'), JSON.stringify({
      version: 2,
      assets: [{ url: assetURL, path: assetPath, etag: `"${hash}"`, bytes: css.length, content_type: 'text/css; charset=utf-8', cache_control: 'public, max-age=31536000, immutable' }],
    }));
    await writeFile(path.join(fixtures, 'manifests/synthetic.json'), JSON.stringify({
      version: 2,
      lane: 'synthetic',
      pages: [{ name: 'scale-overflow', path: 'pages/synthetic/overflow.html', asset_urls: [assetURL], states: ['text-scale-overflow'] }],
    }));

    const run = (scale) => spawnSync(process.execPath, [checker, '--fixtures', fixtures, '--widths', '360', '--text-scale', String(scale), '--axe', process.env.AXE_SOURCE, '--chrome', chrome], {
      cwd: repositoryRoot,
      encoding: 'utf8',
      timeout: 120_000,
    });
    const baseline = run(1);
    assert.equal(baseline.status, 0, `baseline failed:\n${baseline.stderr}\n${baseline.stdout}`);
    const baselineSummary = JSON.parse(baseline.stdout);
    const endNavigation = baselineSummary.measurements[0].navigation.find((item) => item.id === 'navigation-end');
    assert.equal(endNavigation.display, 'grid');
    assert.equal(endNavigation.columns, 2);
    assert.ok(endNavigation.gap >= 8);
    assert.ok(endNavigation.links.every((link) => link.width >= 48 && link.height >= 48));
    const scaled = run(2);
    assert.notEqual(scaled.status, 0, `200% text overflow was not detected:\n${scaled.stdout}`);
    assert.match(`${scaled.stdout}\n${scaled.stderr}`, /scale 2.*DOM\/layout checks/);
    assert.match(`${scaled.stdout}\n${scaled.stderr}`, /p\.scale-sensitive/);
  } finally {
    await rm(fixtures, { recursive: true, force: true });
  }
});

async function writeBreakpointFixture(fixtures, css) {
  await mkdir(path.join(fixtures, 'pages/synthetic'), { recursive: true });
  await mkdir(path.join(fixtures, 'manifests'), { recursive: true });
  await mkdir(path.join(fixtures, 'assets'), { recursive: true });

  const hash = createHash('sha256').update(css).digest('hex');
  const assetURL = `/assets/ui.${hash}.css`;
  const assetPath = `assets/ui.${hash}.css`;
  const html = `<!doctype html><html lang="ja"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>breakpoint検証</title><link rel="stylesheet" href="${assetURL}"></head><body><a class="ui-skip-link" href="#main">本文へ移動</a><nav id="navigation-top" class="ui-nav ui-nav-top" aria-label="メイン（上部）"><a href="#main">本文</a><a href="#main">設定</a></nav><main id="main" class="ui-main"><p class="scale-sensitive">日本語テキスト</p></main><footer class="ui-footer"><nav id="navigation-end" class="ui-nav ui-nav-end" aria-label="メイン（末尾）"><a href="#main">本文</a><a href="#main">設定</a></nav></footer></body></html>`;
  await writeFile(path.join(fixtures, assetPath), css);
  await writeFile(path.join(fixtures, 'pages/synthetic/breakpoint.html'), html);
  await writeFile(path.join(fixtures, 'assets.json'), JSON.stringify({
    version: 2,
    assets: [{ url: assetURL, path: assetPath, etag: `"${hash}"`, bytes: Buffer.byteLength(css), content_type: 'text/css; charset=utf-8', cache_control: 'public, max-age=31536000, immutable' }],
  }));
  await writeFile(path.join(fixtures, 'manifests/synthetic.json'), JSON.stringify({
    version: 2,
    lane: 'synthetic',
    pages: [{ name: 'breakpoint', path: 'pages/synthetic/breakpoint.html', asset_urls: [assetURL], states: ['media-query-breakpoint'] }],
  }));
}

// Media-query rem uses the initial font size, not the text-scaled root size.
test('checker follows the 48rem media query at 767px and 768px for both text scales', async () => {
  assert.ok(process.env.AXE_SOURCE, 'AXE_SOURCE must point to the pinned axe-core file');
  const fixtures = await mkdtemp('/opt/data/cache/scratch/personal-os-ui-breakpoint-test-');
  try {
    const run = (width, scale) => spawnSync(process.execPath, [checker, '--fixtures', fixtures, '--widths', String(width), '--text-scale', String(scale), '--axe', process.env.AXE_SOURCE, '--chrome', chrome], {
      cwd: repositoryRoot,
      encoding: 'utf8',
      timeout: 120_000,
    });
    const commonCSS = '.ui-nav{display:grid;grid-template-columns:repeat(2,minmax(48px,1fr));gap:8px}.ui-nav a{display:inline-flex;box-sizing:border-box;min-width:48px;min-height:48px;align-items:center;padding:8px;color:#111;background:#fff}.ui-nav-end{display:grid}';
    const correctCSS = `${commonCSS}@media (min-width:48rem){.ui-nav-end{display:none}}`;
    await writeBreakpointFixture(fixtures, correctCSS);

    for (const width of [767, 768]) {
      for (const scale of [1, 2]) {
        const checked = run(width, scale);
        assert.equal(checked.status, 0, `${width}px scale ${scale} failed:\n${checked.stderr}\n${checked.stdout}`);
        const summary = JSON.parse(checked.stdout);
        const endNavigation = summary.measurements[0].navigation.find((item) => item.id === 'navigation-end');
        assert.equal(endNavigation.display, width < 768 ? 'grid' : 'none');
      }
    }

    const wrongDisplayCSS = `${correctCSS}.ui-nav-end{display:grid}`;
    await writeBreakpointFixture(fixtures, wrongDisplayCSS);
    const wrongDisplay = run(768, 2);
    assert.notEqual(wrongDisplay.status, 0, `wrong end-navigation display was accepted:\n${wrongDisplay.stdout}`);
    assert.match(`${wrongDisplay.stderr}\n${wrongDisplay.stdout}`, /has misplaced end navigation/);

    const clippingCSS = `${correctCSS}.scale-sensitive{box-sizing:border-box;width:192px;height:48px;overflow:hidden;white-space:nowrap;font-size:16px;color:#111;background:#fff}`;
    await writeBreakpointFixture(fixtures, clippingCSS);
    const clipping = run(768, 2);
    assert.notEqual(clipping.status, 0, `200% clipping was accepted:\n${clipping.stdout}`);
    assert.match(`${clipping.stderr}\n${clipping.stdout}`, /scale 2.*DOM\/layout checks/);
    assert.match(`${clipping.stderr}\n${clipping.stdout}`, /p\.scale-sensitive/);
  } finally {
    await rm(fixtures, { recursive: true, force: true });
  }
});
