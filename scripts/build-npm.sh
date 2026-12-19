#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
version=$(node -p 'require("./package.json").version')
for target in darwin-arm64 darwin-x64 linux-arm64 linux-x64 win32-x64; do
  os=${target%-*}
  arch=${target##*-}
  name=modao-d2c
  if [[ $os == win32 ]]; then
    os=windows
    name+=.exe
  fi
  if [[ $arch == x64 ]]; then
    arch=amd64
  fi
  mkdir -p "dist/$target"
  if [[ "${SKIP_EXISTING_BINS:-0}" == "1" && -s "dist/$target/$name" ]]; then
    # actions/upload-artifact 下载后会丢失可执行位，跳过编译时也必须显式恢复。
    if [[ "$os" != "win32" ]]; then
      chmod +x "dist/$target/$name"
    fi
    continue
  fi
  cgo=0
  if [[ "$os" == "darwin" && "$(uname -s)" == "Darwin" ]] && command -v clang >/dev/null 2>&1; then
    # Compile macOS binaries with CGO enabled so pure-Go rendering ships with native Metal GPU acceleration.
    cgo=1
  fi
  CGO_ENABLED="$cgo" GOOS="$os" GOARCH="$arch" go build -trimpath \
    -ldflags "-s -w -X github.com/yuantongkang/modao-d2c/internal/version.Version=$version" \
    -o "dist/$target/$name" ./cmd/modao-d2c
done

# When building locally on macOS (or via macOS CI job), bundle the MIT-licensed
# native Metal-GL addon + render worker alongside both darwin binaries so macOS
# npm users get zero-browser GPU rendering out of the box.
if [[ $(uname -s) == Darwin ]] && command -v clang >/dev/null 2>&1; then
  node_inc=$(node -p 'const path=require("node:path"); path.join(path.dirname(process.execPath), "..", "include", "node")')
  if [[ -f "$node_inc/node_api.h" ]]; then
    for pair in "darwin-arm64:arm64" "darwin-x64:x86_64"; do
      target=${pair%%:*}
      arch=${pair##*:}
      mkdir -p "dist/$target/native-gl"
      clang -O3 -arch "$arch" -shared -undefined dynamic_lookup \
        -DNODE_GYP_MODULE_NAME=modao_gl -I"$node_inc" \
        -o "dist/$target/native-gl/modao_gl.node" \
        experimental/nativegl/modao_gl.c \
        -framework OpenGL -framework CoreFoundation -framework CoreGraphics -framework ImageIO -lz
      cp experimental/nativegl/render_worker.mjs "dist/$target/native-gl/render_worker.mjs"
    done
  fi
fi
