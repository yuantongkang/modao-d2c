#!/usr/bin/env bash
set -euo pipefail

REPO="yuantongkang/modao-d2c"
INSTALL_ROOT="${MODAO_INSTALL_DIR:-$HOME/.modao-d2c-cli}"
BIN_DIR="$INSTALL_ROOT/bin"
VERSION="${MODAO_VERSION:-latest}"

detect_target() {
  local os arch
  os="$(uname -s)"
  arch="$(uname -m)"

  case "$os" in
    Darwin)
      os="darwin"
      if [[ "$arch" == "x86_64" ]] && [[ "$(sysctl -n sysctl.proc_translated 2>/dev/null || echo 0)" == "1" ]]; then
        arch="arm64"
      fi
      ;;
    Linux)
      os="linux"
      ;;
    *)
      echo "modao-d2c: 不支持的操作系统 $os" >&2
      exit 1
      ;;
  esac

  case "$arch" in
    arm64|aarch64) arch="arm64" ;;
    x86_64|amd64) arch="x64" ;;
    *)
      echo "modao-d2c: 不支持的 CPU 架构 $arch" >&2
      exit 1
      ;;
  esac

  echo "${os}-${arch}"
}

resolve_version() {
  if [[ "$VERSION" != "latest" ]]; then
    echo "${VERSION#v}"
    return
  fi
  local tag
  tag="$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" | sed -n 's/.*"tag_name":[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)"
  if [[ -z "$tag" ]]; then
    echo "modao-d2c: 无法从 GitHub Releases 获取最新版本号" >&2
    exit 1
  fi
  echo "${tag#v}"
}

sha256_file() {
  if command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  elif command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    echo "modao-d2c: 缺少 shasum 或 sha256sum，无法校验安装包" >&2
    exit 1
  fi
}

main() {
  local target version tag base_url asset sums_file tgz_file tmp_dir expected actual
  target="$(detect_target)"
  version="$(resolve_version)"
  tag="v${version}"
  base_url="https://github.com/${REPO}/releases/download/${tag}"
  asset="yuantongkang-modao-d2c-${target}-${version}.tgz"

  tmp_dir="$(mktemp -d)"
  trap 'rm -rf "$tmp_dir"' EXIT

  sums_file="$tmp_dir/SHA256SUMS"
  tgz_file="$tmp_dir/$asset"

  echo "正在下载 modao-d2c ${tag} (${target})..."
  curl -fsSL "${base_url}/SHA256SUMS" -o "$sums_file"
  curl -fsSL "${base_url}/${asset}" -o "$tgz_file"

  expected="$(awk -v name="$asset" '$2 == name || $2 == ("*" name) {print $1; exit}' "$sums_file")"
  if [[ -z "$expected" ]]; then
    echo "modao-d2c: SHA256SUMS 中未找到 ${asset}" >&2
    exit 1
  fi
  actual="$(sha256_file "$tgz_file")"
  if [[ "$actual" != "$expected" ]]; then
    echo "modao-d2c: SHA-256 校验失败（预期 ${expected}，实际 ${actual}）" >&2
    exit 1
  fi

  tar -xzf "$tgz_file" -C "$tmp_dir"
  mkdir -p "$BIN_DIR"
  install -m 0755 "$tmp_dir/package/bin/modao-d2c" "$BIN_DIR/modao-d2c"

  if [[ -d "$tmp_dir/package/native-gl" ]]; then
    mkdir -p "$INSTALL_ROOT/native-gl"
    cp -f "$tmp_dir/package/native-gl/modao_gl.node" "$INSTALL_ROOT/native-gl/modao_gl.node"
    cp -f "$tmp_dir/package/native-gl/render_worker.mjs" "$INSTALL_ROOT/native-gl/render_worker.mjs"
  fi

  echo "已安装 modao-d2c ${tag} 到 ${BIN_DIR}/modao-d2c"
  if [[ ":$PATH:" != *":$BIN_DIR:"* ]]; then
    echo "请将 ${BIN_DIR} 加入 PATH："
    echo "  fish: fish_add_path ${BIN_DIR}"
    echo "  zsh/bash: export PATH=\"${BIN_DIR}:\$PATH\""
  fi
}

main "$@"
