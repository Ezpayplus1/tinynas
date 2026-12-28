#!/bin/bash
# pebble.sh OUTPUT : builds Pebble (the test CA of Let's Encrypt)
# Pebble 2.10 doesn't send Location when it answers finalize, while the real Let's Encrypt (Boulder) does, and Tailscale's client needs it, so it is added to match the real one
set -euo pipefail
V=v2.10.3 OUT=$(readlink -f "$(dirname "$1")")/$(basename "$1") W=$(mktemp -d); trap 'rm -rf "$W"' EXIT
cd "$W"; go mod init pebbletest 2>/dev/null; go get "github.com/letsencrypt/pebble/v2/cmd/pebble@$V" 2>/dev/null
D=$(go list -m -f '{{.Dir}}' github.com/letsencrypt/pebble/v2)
cp -r "$D" src; chmod -R u+w src
sed -i '/^\t\/\/ Perform asynchronous finalization$/i\	response.Header().Set("Location", wfe.relativeEndpoint(request, orderPath+existingOrder.ID))' src/wfe/wfe.go
grep -q 'orderPath+existingOrder.ID' src/wfe/wfe.go
go mod edit -replace "github.com/letsencrypt/pebble/v2=$W/src"
CGO_ENABLED=0 go build -trimpath -mod=mod -o "$OUT" github.com/letsencrypt/pebble/v2/cmd/pebble
