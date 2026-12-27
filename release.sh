#!/usr/bin/env bash
# release.sh <version> — cross-compile release archives into dist/
# e.g. ./release.sh 0.1.0  →  dist/raidcal_0.1.0_linux_amd64.tar.gz etc.
set -euo pipefail
cd "$(dirname "$0")"

V="${1:?usage: ./release.sh <version>  (e.g. 0.1.0)}"
OUT="dist/raidcal_${V}"

targets=(
  "linux amd64 raidcal tar.gz"
  "linux arm64 raidcal tar.gz"
  "windows amd64 raidcal.exe zip"
)

rm -rf "$OUT"
mkdir -p "$OUT"

for t in "${targets[@]}"; do
  read -r goos goarch bin ext <<<"$t"
  dir="${OUT}/raidcal_${V}_${goos}_${goarch}"
  mkdir -p "$dir"
  echo ">> ${goos}/${goarch}"
  GOOS=$goos GOARCH=$goarch CGO_ENABLED=0 \
    go build -trimpath -ldflags="-s -w" -o "$dir/$bin" ./cmd/raidcal
  cp LICENSE INSTALL.md README.md README.de.md config.example.yaml "$dir/"
  (cd "$OUT" && { [ "$ext" = "zip" ] \
    && { zip -q "raidcal_${V}_${goos}_${goarch}.zip" -r "raidcal_${V}_${goos}_${goarch}" 2>/dev/null \
         || python -m zipfile -c "raidcal_${V}_${goos}_${goarch}.zip" "raidcal_${V}_${goos}_${goarch}"; } \
    || tar czf "raidcal_${V}_${goos}_${goarch}.tar.gz" "raidcal_${V}_${goos}_${goarch}"; })
  rm -rf "$dir"
done

echo "==> dist/:"
ls -la "$OUT"
