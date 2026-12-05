# Source or prefix: keeps Go's caches inside this project.
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
if [[ -n ${GOROOT_BIN:-} ]]; then
    export PATH="$GOROOT_BIN:$PATH"
fi
export GOPATH="$root/.build/gopath" GOMODCACHE="$root/.build/gopath/pkg/mod" GOCACHE="$root/.build/gocache" GOTMPDIR="$root/.build/tmp" GOTOOLCHAIN=local GOFLAGS=-modcacherw
export GOBIN="$GOPATH/bin" GOENV=off XDG_CONFIG_HOME="$root/.build/config"
mkdir -p "$GOTMPDIR" "$XDG_CONFIG_HOME"
