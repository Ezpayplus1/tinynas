#!/bin/bash
# pebble.sh ผลลัพธ์ : บิลด์ Pebble (CA ทดสอบของ Let's Encrypt)
# Pebble 2.10 ไม่ส่ง Location ตอบคำขอ finalize ขณะที่ Let's Encrypt จริง (Boulder) ส่ง และไคลเอนต์ของ Tailscale ต้องใช้ จึงเติมให้เหมือนของจริง
set -euo pipefail
V=v2.10.3 OUT=$(readlink -f "$(dirname "$1")")/$(basename "$1") W=$(mktemp -d); trap 'rm -rf "$W"' EXIT
cd "$W"; go mod init pebbletest 2>/dev/null; go get "github.com/letsencrypt/pebble/v2/cmd/pebble@$V" 2>/dev/null
D=$(go list -m -f '{{.Dir}}' github.com/letsencrypt/pebble/v2)
cp -r "$D" src; chmod -R u+w src
sed -i '/^\t\/\/ Perform asynchronous finalization$/i\	response.Header().Set("Location", wfe.relativeEndpoint(request, orderPath+existingOrder.ID))' src/wfe/wfe.go
grep -q 'orderPath+existingOrder.ID' src/wfe/wfe.go
go mod edit -replace "github.com/letsencrypt/pebble/v2=$W/src"
CGO_ENABLED=0 go build -trimpath -mod=mod -o "$OUT" github.com/letsencrypt/pebble/v2/cmd/pebble
