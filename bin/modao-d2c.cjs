#!/usr/bin/env node

const { spawnSync } = require('node:child_process');
const { join } = require('node:path');

const target = `${process.platform}-${process.arch}`;
const supported = new Set(['darwin-arm64', 'darwin-x64', 'linux-arm64', 'linux-x64', 'win32-x64']);

if (!supported.has(target)) {
  console.error(`modao-d2c：npm 包不支持 ${target}，请从源码构建。`);
  process.exit(1);
}

const binary = join(__dirname, '..', 'dist', target, process.platform === 'win32' ? 'modao-d2c.exe' : 'modao-d2c');
const result = spawnSync(binary, process.argv.slice(2), { stdio: 'inherit' });
if (result.error) {
  console.error(`modao-d2c：启动 ${target} 二进制失败（${result.error.code || '未知错误'}）。`);
}
process.exitCode = result.status ?? 1;
