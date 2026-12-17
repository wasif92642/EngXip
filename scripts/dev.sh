#!/usr/bin/env bash
# Run a development instance: web phone and API on http://localhost:8080.
set -euo pipefail
cd "$(dirname "$0")/.."
export PATH="$HOME/.local/go/bin:$PATH"
export ENGXIP_API_KEY="${ENGXIP_API_KEY:-dev-only-api-key-never-use-in-production}"
exec go run ./cmd/engxip -config deploy/engxip.dev.yaml -debug
