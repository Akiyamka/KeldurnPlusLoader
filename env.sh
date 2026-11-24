# Source or prefix: keeps Go's caches inside this project.
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
export GOROOT_BIN=/home/player/.local/share/mise/installs/go/1.26.3/bin
export PATH="$GOROOT_BIN:$PATH"
export GOPATH="$root/.build/gopath" GOMODCACHE="$root/.build/gopath/pkg/mod" GOCACHE="$root/.build/gocache" GOTMPDIR="$root/.build/tmp" GOTOOLCHAIN=local GOFLAGS=-modcacherw
mkdir -p "$GOTMPDIR"
