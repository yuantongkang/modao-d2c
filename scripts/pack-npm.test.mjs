import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import {
  chmodSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

import { PLATFORMS, buildPlatformManifest, packAll, platformPackageName, validateRootManifest } from './pack-npm.mjs';

const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');

test('root package.json conforms to platform-split optionalDependencies contract', () => {
  const rootPkg = JSON.parse(readFileSync(path.join(repoRoot, 'package.json'), 'utf-8'));
  assert.doesNotThrow(() => validateRootManifest(rootPkg));
  for (const spec of PLATFORMS) {
    const manifest = buildPlatformManifest(rootPkg, spec);
    assert.equal(manifest.name, platformPackageName(spec.target));
    assert.deepEqual(manifest.os, [spec.os]);
    assert.deepEqual(manifest.cpu, [spec.cpu]);
    assert.equal(manifest.version, rootPkg.version);
  }
});

test('packAll builds 5 platform tarballs, 1 thin main tarball, and SHA256SUMS', async () => {
  const workDir = mkdtempSync(path.join(os.tmpdir(), 'modao-d2c-pack-test-'));
  try {
    const fakeRepo = path.join(workDir, 'repo');
    const outDir = path.join(workDir, 'out');
    mkdirSync(path.join(fakeRepo, 'bin'), { recursive: true });

    const rootPkg = JSON.parse(readFileSync(path.join(repoRoot, 'package.json'), 'utf-8'));
    writeFileSync(path.join(fakeRepo, 'package.json'), `${JSON.stringify(rootPkg, null, 2)}\n`);
    writeFileSync(path.join(fakeRepo, 'LICENSE'), 'MIT\n');
    writeFileSync(path.join(fakeRepo, 'GUIDE.md'), '# Guide\n');
    writeFileSync(path.join(fakeRepo, 'KNOWN_GAPS.md'), '# Known Gaps\n');
    writeFileSync(path.join(fakeRepo, 'SERVER.md'), '# Server\n');
    writeFileSync(path.join(fakeRepo, 'bin', 'modao-d2c.cjs'), readFileSync(path.join(repoRoot, 'bin', 'modao-d2c.cjs')));

    for (const spec of PLATFORMS) {
      const targetDir = path.join(fakeRepo, 'dist', spec.target);
      mkdirSync(targetDir, { recursive: true });
      const binPath = path.join(targetDir, spec.bin);
      writeFileSync(binPath, '#!/bin/sh\necho ok\n');
      if (spec.os !== 'win32') {
        chmodSync(binPath, 0o755);
      }
      if (spec.hasNativeGL) {
        const glDir = path.join(targetDir, 'native-gl');
        mkdirSync(glDir, { recursive: true });
        writeFileSync(path.join(glDir, 'modao_gl.node'), 'stub-addon');
        writeFileSync(path.join(glDir, 'render_worker.mjs'), 'export default 1;\n');
      }
    }

    const result = await packAll({ repoRoot: fakeRepo, outDir });
    assert.equal(result.files.length, PLATFORMS.length + 1);
    assert.ok(existsSync(path.join(outDir, 'SHA256SUMS')));

    const mainTgz = path.join(outDir, `yuantongkang-modao-d2c-${rootPkg.version}.tgz`);
    const mainEntries = execFileSync('tar', ['-tzf', mainTgz], { encoding: 'utf-8' }).split('\n').filter(Boolean);
    assert.ok(mainEntries.includes('package/bin/modao-d2c.cjs'));
    assert.ok(!mainEntries.some((entry) => entry.startsWith('package/dist/')));

    const darwinEntries = execFileSync(
      'tar',
      ['-tzf', path.join(outDir, `yuantongkang-modao-d2c-darwin-arm64-${rootPkg.version}.tgz`)],
      { encoding: 'utf-8' },
    )
      .split('\n')
      .filter(Boolean);
    assert.ok(darwinEntries.includes('package/bin/modao-d2c'));
    assert.ok(darwinEntries.includes('package/native-gl/modao_gl.node'));
    assert.ok(darwinEntries.includes('package/native-gl/render_worker.mjs'));
  } finally {
    rmSync(workDir, { recursive: true, force: true });
  }
});

test('launcher resolves binary from installed optional platform package', () => {
  const currentTarget = `${process.platform}-${process.arch}`;
  const currentSpec = PLATFORMS.find((p) => p.target === currentTarget);
  if (!currentSpec || process.platform === 'win32') {
    return;
  }

  const workDir = mkdtempSync(path.join(os.tmpdir(), 'modao-d2c-launcher-test-'));
  try {
    const mainDir = path.join(workDir, 'node_modules', '@yuantongkang', 'modao-d2c');
    const platDir = path.join(workDir, 'node_modules', '@yuantongkang', `modao-d2c-${currentTarget}`);
    mkdirSync(path.join(mainDir, 'bin'), { recursive: true });
    mkdirSync(path.join(platDir, 'bin'), { recursive: true });

    writeFileSync(path.join(mainDir, 'package.json'), JSON.stringify({ name: '@yuantongkang/modao-d2c', version: '0.18.0' }));
    writeFileSync(path.join(platDir, 'package.json'), JSON.stringify({ name: platformPackageName(currentTarget), version: '0.18.0' }));

    const launcherPath = path.join(mainDir, 'bin', 'modao-d2c.cjs');
    writeFileSync(launcherPath, readFileSync(path.join(repoRoot, 'bin', 'modao-d2c.cjs')));
    chmodSync(launcherPath, 0o755);

    const fakeBin = path.join(platDir, 'bin', currentSpec.bin);
    writeFileSync(fakeBin, '#!/bin/sh\necho "PLATFORM_OK:$MODAO_MANAGED_BY_NPM:$*"\n');
    chmodSync(fakeBin, 0o755);

    const out = execFileSync(process.execPath, [launcherPath, 'version'], { encoding: 'utf-8' }).trim();
    assert.equal(out, 'PLATFORM_OK:1:version');
  } finally {
    rmSync(workDir, { recursive: true, force: true });
  }
});
