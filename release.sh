#!/usr/bin/env bash
# release.sh <version> — build the Windows release archive into dist/
# e.g. ./release.sh 0.1.0  →  dist/suite_0.1.0_windows_amd64.zip
# (Suite is Windows-only for now — no linux targets by design.)
set -euo pipefail
cd "$(dirname "$0")"

V="${1:?usage: ./release.sh <version>  (e.g. 0.1.0)}"
OUT="dist/suite_${V}"

rm -rf "$OUT"
mkdir -p "$OUT"

dir="${OUT}/suite_${V}_windows_amd64"
mkdir -p "$dir"
echo ">> windows/amd64"
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 \
  go build -trimpath -ldflags="-s -w" -o "$dir/suite.exe" ./cmd/suite
cp LICENSE INSTALL.md README.md config.example.yaml "$dir/"
(cd "$OUT" && { zip -q "suite_${V}_windows_amd64.zip" -r "suite_${V}_windows_amd64" 2>/dev/null \
  || python -m zipfile -c "suite_${V}_windows_amd64.zip" "suite_${V}_windows_amd64"; })
rm -rf "$dir"

echo "==> dist/:"
ls -la "$OUT"
