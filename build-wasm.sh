#!/usr/bin/env sh
# Builds the browser (WASM) version into ./web
set -e
cd "$(dirname "$0")"
GOROOT="$(go env GOROOT)"
EXEC="$GOROOT/lib/wasm/wasm_exec.js"
[ -f "$EXEC" ] || EXEC="$GOROOT/misc/wasm/wasm_exec.js"   # Go < 1.24
cp "$EXEC" web/wasm_exec.js
GOOS=js GOARCH=wasm go build -trimpath -ldflags="-s -w" -o web/ps2mc.wasm ./wasm
echo "Built web/ps2mc.wasm — serve ./web with any static server, e.g.: python -m http.server -d web 8080"
