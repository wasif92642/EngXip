#!/usr/bin/env bash
# Create test extensions 1001 and 1002 on a running development instance.
# These passwords are public: never use them on a real system.
set -euo pipefail
key="${ENGXIP_API_KEY:-dev-only-api-key-never-use-in-production}"
for n in 1001 1002; do
  curl -fsS -X PUT -H "Authorization: Bearer $key" "http://127.0.0.1:8080/api/v1/extensions/$n" \
    -d "{\"password\":\"dev-test-password-$n\",\"voicemail\":true}"
done
