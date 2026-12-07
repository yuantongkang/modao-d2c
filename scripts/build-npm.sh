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
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath \
    -ldflags "-s -w -X github.com/yuantongkang/modao-d2c/internal/version.Version=$version" \
    -o "dist/$target/$name" ./cmd/modao-d2c
done
