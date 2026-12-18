#!/bin/sh
# Build an unpacked-extension ZIP for Chrome/Edge and a Firefox-loadable ZIP.
# This does NOT publish to any store.
set -eu
ROOT="$(cd -- "$(dirname -- "$0")/../.." && pwd)"
OUT="${1:-$ROOT/dist}"
mkdir -p "$OUT"
VER=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["version"])' "$ROOT/extension/manifest.json")
ZIP="$OUT/gemini-web2api-extension-$VER.zip"
( cd "$ROOT/extension" && zip -qr "$ZIP" . -x 'README.md' 'SETUP.txt' )
cp "$ZIP" "$OUT/gemini-web2api-extension-$VER.xpi"
echo "built $ZIP"
echo "built $OUT/gemini-web2api-extension-$VER.xpi"
echo "Install ZIP via chrome://extensions -> Load unpacked after extracting; Firefox needs signing or Developer Edition."
