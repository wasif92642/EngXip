#!/usr/bin/env bash
# Build a ready-to-install archive, so the server needs no Go toolchain:
#   dist/engxip-linux-<arch>.tar.gz
# Set GOARCH=arm64 for ARM servers.
set -euo pipefail
cd "$(dirname "$0")/.."
export PATH="$HOME/.local/go/bin:$PATH"
arch="${GOARCH:-amd64}"
name="engxip-linux-$arch"
stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT

mkdir -p "$stage/$name/bin" "$stage/$name/deploy" "$stage/$name/docs" dist
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -ldflags="-s -w" -o "$stage/$name/bin/engxip" ./cmd/engxip
cp deploy/install.sh deploy/engxip.service "$stage/$name/deploy/"
cp docs/*.md "$stage/$name/docs/"
cp engxip.example.yaml LICENSE README.md "$stage/$name/"
# Fixed owner and modes: a Windows checkout would otherwise ship 777 files.
find "$stage/$name" -type d -exec chmod 755 {} +
find "$stage/$name" -type f -exec chmod 644 {} +
chmod 755 "$stage/$name/bin/engxip" "$stage/$name/deploy/install.sh"
tar -C "$stage" --owner=0 --group=0 -czf "dist/$name.tar.gz" "$name"
(cd dist && sha256sum "$name.tar.gz")
