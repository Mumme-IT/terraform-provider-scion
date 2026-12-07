#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 1 ]]; then
    echo "Usage: $0 /path/to/local/scion-checkout" >&2
    exit 2
fi

readonly pin=8333e761f381d4baa0ea8019712aa76ec97ea03d
readonly toolchain=go1.26.11
fixture=$(cd -- "$(dirname -- "$0")" && pwd -P)
scratch=$(mktemp -d "${TMPDIR:-/tmp}/scion-ingress.XXXXXXXX")
trap 'rm -rf -- "$scratch"' EXIT

export GOENV=off GOWORK=off GOPROXY=off
go_bin=$(command -v go)
go_cache=$(GOTOOLCHAIN=local "$go_bin" env GOCACHE)
go_modules=$(GOTOOLCHAIN=local "$go_bin" env GOMODCACHE)

mkdir "$scratch/src" "$scratch/home" "$scratch/tmp"
GIT_NO_LAZY_FETCH=1 git -C "$1" archive "$pin" | tar -xf - -C "$scratch/src"
cp -- "$fixture/fixture_test.go" "$scratch/fixture_test.go"
python3 - "$scratch" <<'PY'
import json
import pathlib
import sys

scratch = pathlib.Path(sys.argv[1]).resolve()
target = scratch / "src/pkg/hub/scion_t06_ingress_test.go"
source = scratch / "fixture_test.go"
(scratch / "overlay.json").write_text(json.dumps({"Replace": {str(target): str(source)}}))
PY

echo "Scion baseline: $pin"
cd -- "$scratch/src"
# Abort if a private network namespace or loopback cannot be configured.
unshare --user --map-root-user --net -- \
    env -i PATH="$PATH" HOME="$scratch/home" TMPDIR="$scratch/tmp" \
    GOENV=off GOWORK=off GOPROXY=off GOTOOLCHAIN="$toolchain" \
    GOCACHE="$go_cache" GOMODCACHE="$go_modules" \
    sh -ec '
        ip link set lo up
        goroot=$("$1" env GOROOT)
        shift
        export GOTOOLCHAIN=local GOSUMDB=off
        "$goroot/bin/go" version
        exec "$goroot/bin/go" "$@"
    ' ingress \
    "$go_bin" test -mod=readonly -p 2 -count=1 -timeout=90s -v \
    -overlay "$scratch/overlay.json" -tags=scion_ingress_fixture \
    -run '^TestScionT06Ingress$' ./pkg/hub
