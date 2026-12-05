#!/usr/bin/env bash
# Build dist/KeldurnPlusLoader.exe (Windows, no dependencies) and dist/keldurn-plus-loader (Linux, for testing).
# Usage: KELDURN_RELEASE_UPDATE_URL=https://updates.example.org/keldurn/ bash build.sh
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
source ./env.sh

ver=$(git describe --always --dirty 2>/dev/null || echo dev)
num=$(git rev-list --count HEAD 2>/dev/null || echo 0)
mkdir -p dist

go vet ./...
go test ./...

if [[ ! -x "$GOBIN/go-winres" ]]; then
    go install github.com/tc-hib/go-winres@v0.3.3
fi

# Icon, version info and the manifest (visual styles, DPI awareness) go into a .syso resource object.
(cd cmd/keldurn-plus-loader && "$GOBIN/go-winres" make --in winres/winres.json \
    --product-version "0.1.$num.0" --file-version "0.1.$num.0" --arch amd64)

flags=(-trimpath -buildvcs=false)
ldflags="-s -w -X main.version=$ver"
if [[ -n ${KELDURN_RELEASE_UPDATE_URL:-} ]]; then
    ldflags+=" -X main.defaultBaseURL=$KELDURN_RELEASE_UPDATE_URL"
fi
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build "${flags[@]}" \
    -ldflags "-H windowsgui $ldflags" -o dist/KeldurnPlusLoader.exe ./cmd/keldurn-plus-loader
CGO_ENABLED=0 go build "${flags[@]}" -ldflags "$ldflags" -o dist/keldurn-plus-loader ./cmd/keldurn-plus-loader
echo "$ver" > dist/KeldurnPlusLoader.version
ls -l dist
