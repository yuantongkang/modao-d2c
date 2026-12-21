#!/usr/bin/env node

const { spawnSync } = require('node:child_process');
const { existsSync, realpathSync } = require('node:fs');
const path = require('node:path');

const PLATFORM_PACKAGES = {
  'darwin-arm64': { pkg: '@yuantongkang/modao-d2c-darwin-arm64', bin: 'modao-d2c' },
  'darwin-x64': { pkg: '@yuantongkang/modao-d2c-darwin-x64', bin: 'modao-d2c' },
  'linux-arm64': { pkg: '@yuantongkang/modao-d2c-linux-arm64', bin: 'modao-d2c' },
  'linux-x64': { pkg: '@yuantongkang/modao-d2c-linux-x64', bin: 'modao-d2c' },
  'win32-x64': { pkg: '@yuantongkang/modao-d2c-win32-x64', bin: 'modao-d2c.exe' },
};

function isRosetta2() {
  if (process.platform !== 'darwin' || process.arch !== 'x64') {
    return false;
  }
  try {
    const res = spawnSync('sysctl', ['-n', 'sysctl.proc_translated'], {
      stdio: 'pipe',
      encoding: 'utf-8',
    });
    return res.status === 0 && (res.stdout || '').trim() === '1';
  } catch {
    return false;
  }
}

function candidateTargets() {
  const nativeTarget = `${process.platform}-${process.arch}`;
  if (isRosetta2()) {
    return ['darwin-arm64', 'darwin-x64'];
  }
  return [nativeTarget];
}

const packageRoot = realpathSync(path.join(__dirname, '..'));

function resolveBinary(candidates) {
  for (const target of candidates) {
    const spec = PLATFORM_PACKAGES[target];
    if (!spec) {
      continue;
    }
    try {
      const pkgJsonPath = require.resolve(`${spec.pkg}/package.json`, {
        paths: [packageRoot, __dirname],
      });
      const pkgBinary = path.join(path.dirname(pkgJsonPath), 'bin', spec.bin);
      if (existsSync(pkgBinary)) {
        return { target, binary: pkgBinary };
      }
    } catch {
      // Fall through to local dist/ or next candidate.
    }
    const localBinary = path.join(packageRoot, 'dist', target, spec.bin);
    if (existsSync(localBinary)) {
      return { target, binary: localBinary };
    }
  }
  return null;
}

const candidates = candidateTargets();
const supportedCandidates = candidates.filter((t) => Boolean(PLATFORM_PACKAGES[t]));
if (supportedCandidates.length === 0) {
  console.error(`modao-d2c：npm 包不支持 ${candidates[0]}，请从源码构建。`);
  process.exit(1);
}

const resolved = resolveBinary(supportedCandidates);
if (!resolved) {
  const primary = supportedCandidates[0];
  const expectedPkg = PLATFORM_PACKAGES[primary].pkg;
  console.error(`modao-d2c：未找到当前平台（${primary}）的可执行文件。`);
  console.error(`预期可选依赖包：${expectedPkg}`);
  console.error('请确认安装时未使用 --no-optional，或重新执行：npm install -g @yuantongkang/modao-d2c');
  process.exit(1);
}

function isPnpmOwnedInstall(nodeModulesDir) {
  if (!existsSync(path.join(nodeModulesDir, '.modules.yaml'))) {
    return false;
  }
  try {
    return realpathSync(path.join(nodeModulesDir, '@yuantongkang', 'modao-d2c')) === packageRoot;
  } catch {
    return false;
  }
}

function detectPackageManager() {
  const startDirs = [packageRoot];
  if (process.argv[1]) {
    startDirs.push(path.dirname(path.resolve(process.argv[1])));
  }
  for (const startDir of new Set(startDirs)) {
    const fsRoot = path.parse(startDir).root;
    for (let current = startDir; current !== fsRoot; current = path.dirname(current)) {
      if (isPnpmOwnedInstall(path.join(current, 'node_modules'))) {
        return 'pnpm';
      }
    }
    if (isPnpmOwnedInstall(path.join(fsRoot, 'node_modules'))) {
      return 'pnpm';
    }
  }
  const userAgent = process.env.npm_config_user_agent || '';
  const execPath = process.env.npm_execpath || '';
  if (/\bbun\//.test(userAgent) || execPath.includes('bun') || __dirname.includes('.bun/install/global') || __dirname.includes('.bun\\install\\global')) {
    return 'bun';
  }
  return 'npm';
}

const manager = detectPackageManager();
const managerEnvKey =
  manager === 'pnpm'
    ? 'MODAO_MANAGED_BY_PNPM'
    : manager === 'bun'
      ? 'MODAO_MANAGED_BY_BUN'
      : 'MODAO_MANAGED_BY_NPM';

const env = { ...process.env, MODAO_MANAGED_PACKAGE_ROOT: packageRoot };
delete env.MODAO_MANAGED_BY_NPM;
delete env.MODAO_MANAGED_BY_PNPM;
delete env.MODAO_MANAGED_BY_BUN;
env[managerEnvKey] = '1';

const result = spawnSync(resolved.binary, process.argv.slice(2), { stdio: 'inherit', env });
if (result.error) {
  console.error(`modao-d2c：启动 ${resolved.target} 二进制失败（${result.error.code || '未知错误'}）。`);
}
process.exitCode = result.status ?? 1;
