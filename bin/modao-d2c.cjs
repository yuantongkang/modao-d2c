#!/usr/bin/env node

const { spawnSync } = require('node:child_process');
const { existsSync, realpathSync } = require('node:fs');
const path = require('node:path');

const target = `${process.platform}-${process.arch}`;
const supported = new Set(['darwin-arm64', 'darwin-x64', 'linux-arm64', 'linux-x64', 'win32-x64']);

if (!supported.has(target)) {
  console.error(`modao-d2c：npm 包不支持 ${target}，请从源码构建。`);
  process.exit(1);
}

const packageRoot = realpathSync(path.join(__dirname, '..'));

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

const binary = path.join(__dirname, '..', 'dist', target, process.platform === 'win32' ? 'modao-d2c.exe' : 'modao-d2c');
const result = spawnSync(binary, process.argv.slice(2), { stdio: 'inherit', env });
if (result.error) {
  console.error(`modao-d2c：启动 ${target} 二进制失败（${result.error.code || '未知错误'}）。`);
}
process.exitCode = result.status ?? 1;
