#!/usr/bin/env bash
# Build dist/KeldurnPlusLoader.exe (Windows, no dependencies) and dist/keldurn-plus-loader (Linux, for testing).
# Usage: bash build.sh [--test]
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
source ./env.sh

ver=$(git describe --always --dirty 2>/dev/null || echo dev)
num=$(git rev-list --count HEAD 2>/dev/null || echo 0)
mkdir -p dist

go vet ./...
go test ./...

# Icon, version info and the manifest (visual styles, DPI awareness) go into a .syso resource object.
(cd cmd/keldurn-plus-loader && "$GOPATH/bin/go-winres" make --in winres/winres.json \
    --product-version "0.1.$num.0" --file-version "0.1.$num.0" --arch amd64)

flags=(-trimpath -buildvcs=false)
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build "${flags[@]}" \
    -ldflags "-H windowsgui -s -w -X main.version=$ver" -o dist/KeldurnPlusLoader.exe ./cmd/keldurn-plus-loader
CGO_ENABLED=0 go build "${flags[@]}" -ldflags "-s -w -X main.version=$ver" -o dist/keldurn-plus-loader ./cmd/keldurn-plus-loader
echo "$ver" > dist/KeldurnPlusLoader.version
ls -l dist
