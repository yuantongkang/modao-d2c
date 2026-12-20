#!/bin/sh
# WorkBuddy 包内本脚本与六个 Go 文件同放在 source/ 下。
set -eu
src=$(cd "$(dirname "$0")" && pwd)
dir=$(mktemp -d)
if [ -f "$src/../../../cmd/modao-d2c/comments.go" ] && [ ! -f "$src/modao_comments.go" ]; then
    cd "$src/../../.."
    go build -mod=readonly -o "$dir/modao-d2c" ./cmd/modao-d2c
    printf '%s\n' "$dir"
    exit 0
fi
git clone -q --no-checkout https://github.com/yuantongkang/modao-d2c.git "$dir/repo"
cd "$dir/repo"
git checkout -q --detach 3ebd426ed54fa0ad3bd97b5420177ba3a74499a2
cp "$src/main.go" "$src/auth.go" "$src/comments.go" cmd/modao-d2c/
cp "$src/modao_auth.go" internal/modao/auth.go
cp "$src/modao_comments.go" internal/modao/comments.go
cp "$src/freshness.go" internal/modao/
go build -mod=readonly -o "$dir/modao-d2c" ./cmd/modao-d2c
printf '%s\n' "$dir"
