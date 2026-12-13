#!/usr/bin/env bash
# Regenerate the checked-in guest for the SDK contract test.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
wasm-tools parse guest.wat -o guest.wasm
