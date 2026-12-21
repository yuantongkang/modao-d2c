#!/usr/bin/env node

import { execFile } from 'node:child_process';
import { createHash } from 'node:crypto';
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

export const PLATFORMS = [
  { target: 'darwin-arm64', os: 'darwin', cpu: 'arm64', bin: 'modao-d2c', hasNativeGL: true },
  { target: 'darwin-x64', os: 'darwin', cpu: 'x64', bin: 'modao-d2c', hasNativeGL: true },
  { target: 'linux-arm64', os: 'linux', cpu: 'arm64', bin: 'modao-d2c', hasNativeGL: false },
  { target: 'linux-x64', os: 'linux', cpu: 'x64', bin: 'modao-d2c', hasNativeGL: false },
  { target: 'win32-x64', os: 'win32', cpu: 'x64', bin: 'modao-d2c.exe', hasNativeGL: false },
];

export function platformPackageName(target) {
  return `@yuantongkang/modao-d2c-${target}`;
}

export function validateRootManifest(rootPkg) {
  const version = rootPkg.version;
  if (!version) {
    throw new Error('package.json 缺少 version');
  }
  const optDeps = rootPkg.optionalDependencies || {};
  for (const spec of PLATFORMS) {
    const pkgName = platformPackageName(spec.target);
    if (optDeps[pkgName] !== version) {
      throw new Error(
        `package.json 的 optionalDependencies["${pkgName}"] 为 ${JSON.stringify(optDeps[pkgName])}，与主包版本 ${version} 不一致`,
      );
    }
  }
  if ((rootPkg.files || []).some((entry) => entry.startsWith('dist/'))) {
    throw new Error('主包 package.json 的 files 不应再包含 dist/* 二进制');
  }
}

export function buildPlatformManifest(rootPkg, spec) {
  const files = [`bin/${spec.bin}`];
  if (spec.hasNativeGL) {
    files.push('native-gl/modao_gl.node', 'native-gl/render_worker.mjs');
  }
  return {
    name: platformPackageName(spec.target),
    version: rootPkg.version,
    description: `${rootPkg.name} 平台二进制包（${spec.target}）`,
    license: rootPkg.license,
    homepage: rootPkg.homepage,
    bugs: rootPkg.bugs,
    repository: rootPkg.repository,
    os: [spec.os],
    cpu: [spec.cpu],
    files,
    publishConfig: rootPkg.publishConfig,
  };
}

function sha256File(filePath) {
  return createHash('sha256').update(readFileSync(filePath)).digest('hex');
}

function runNpmPack(cwd, destDir) {
  return new Promise((resolve, reject) => {
    execFile(
      'npm',
      ['pack', '--ignore-scripts', '--pack-destination', destDir],
      { cwd, encoding: 'utf-8', maxBuffer: 16 << 20 },
      (error, stdout, stderr) => {
        if (error) {
          if (stderr) {
            process.stderr.write(stderr);
          }
          reject(error);
          return;
        }
        const filename = String(stdout)
          .trim()
          .split(/\r?\n/)
          .map((line) => line.trim())
          .filter(Boolean)
          .pop();
        if (!filename) {
          reject(new Error(`npm pack 未返回产物文件名（cwd=${cwd}）`));
          return;
        }
        resolve(filename);
      },
    );
  });
}

export async function packAll({ repoRoot, outDir }) {
  const rootPkgPath = path.join(repoRoot, 'package.json');
  const rootPkg = JSON.parse(readFileSync(rootPkgPath, 'utf-8'));
  validateRootManifest(rootPkg);

  mkdirSync(outDir, { recursive: true });
  const stageRoot = mkdtempSync(path.join(os.tmpdir(), 'modao-d2c-pack-'));
  const stageDirs = [];

  try {
    for (const spec of PLATFORMS) {
      const srcBin = path.join(repoRoot, 'dist', spec.target, spec.bin);
      if (!existsSync(srcBin) || statSync(srcBin).size === 0) {
        throw new Error(`缺少构建产物：${srcBin}，请先执行 scripts/build-npm.sh`);
      }

      const stageDir = path.join(stageRoot, spec.target);
      const binDir = path.join(stageDir, 'bin');
      mkdirSync(binDir, { recursive: true });

      const dstBin = path.join(binDir, spec.bin);
      copyFileSync(srcBin, dstBin);
      if (spec.os !== 'win32') {
        chmodSync(dstBin, 0o755);
      }

      if (spec.hasNativeGL) {
        const srcGLDir = path.join(repoRoot, 'dist', spec.target, 'native-gl');
        const dstGLDir = path.join(stageDir, 'native-gl');
        mkdirSync(dstGLDir, { recursive: true });
        for (const asset of ['modao_gl.node', 'render_worker.mjs']) {
          const srcAsset = path.join(srcGLDir, asset);
          if (!existsSync(srcAsset) || statSync(srcAsset).size === 0) {
            throw new Error(`缺少 macOS native-gl 产物：${srcAsset}`);
          }
          copyFileSync(srcAsset, path.join(dstGLDir, asset));
        }
      }

      const licensePath = path.join(repoRoot, 'LICENSE');
      if (existsSync(licensePath)) {
        copyFileSync(licensePath, path.join(stageDir, 'LICENSE'));
      }
      writeFileSync(
        path.join(stageDir, 'README.md'),
        `# ${platformPackageName(spec.target)}\n\n\`${rootPkg.name}\` 的 ${spec.target} 平台预编译二进制包，请通过安装主包 \`${rootPkg.name}\` 使用。\n`,
      );
      writeFileSync(
        path.join(stageDir, 'package.json'),
        `${JSON.stringify(buildPlatformManifest(rootPkg, spec), null, 2)}\n`,
      );
      stageDirs.push(stageDir);
    }

    const packedFiles = await Promise.all([
      ...stageDirs.map((stageDir) => runNpmPack(stageDir, outDir)),
      runNpmPack(repoRoot, outDir),
    ]);

    const checksumLines = packedFiles.map((name) => `${sha256File(path.join(outDir, name))}  ${name}`);
    writeFileSync(path.join(outDir, 'SHA256SUMS'), `${checksumLines.join('\n')}\n`);
    return { version: rootPkg.version, files: packedFiles };
  } finally {
    rmSync(stageRoot, { recursive: true, force: true });
  }
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (isMain) {
  const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
  const outArgIndex = process.argv.indexOf('--out-dir');
  const outDir =
    outArgIndex >= 0 && process.argv[outArgIndex + 1]
      ? path.resolve(process.argv[outArgIndex + 1])
      : path.join(repoRoot, 'dist', 'npm-tarballs');
  const result = await packAll({ repoRoot, outDir });
  console.log(JSON.stringify({ outDir, ...result }, null, 2));
}
