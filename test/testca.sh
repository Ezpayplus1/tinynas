#!/bin/bash
# testca.sh ซอร์สtailscale โฟลเดอร์ผลลัพธ์ : พิมพ์ที่อยู่ไฟล์ overlay ของ go build สำหรับชุดทดสอบ "app" และ "funnel"
# Headscale ไม่ได้ออกชื่อใบรับรองหรือเขียน DNS ให้ จึงแทนที่สามจุด: CA เป็น Pebble, ชื่อใบ = ชื่อเครื่อง, ข้ามการเขียน DNS
# และไม่รองรับ Funnel จึงแทนที่อีกสองจุด: ให้สิทธิ์ Funnel เมื่อเครื่องได้ attribute randomize-client-port และยอมให้ทุกเครื่องเป็นรีเลย์ขาเข้า
set -euo pipefail
S=$1 D=$2; mkdir -p "$D"
CA='"https://10.0.2.2:14000/dir"'
sed -e "s#envknob.String(\"TS_DEBUG_ACME_DIRECTORY_URL\"),#$CA, HTTPClient: \&http.Client{Transport: \&http.Transport{TLSClientConfig: \&tls.Config{InsecureSkipVerify: true}}},#" \
    -e "s#acmeURL := envknob.String(\"TS_DEBUG_ACME_DIRECTORY_URL\")#acmeURL := $CA#" -e '0,/^import (/s//import (\n\t"net\/http"/' "$S/feature/acme/certstore.go" > "$D/certstore.go"
echo 'var _ = envknob.String' >> "$D/certstore.go"
sed -e '0,/^import (/s//import (\n\t"strings"/' -e '/^\tif DevKnob.ForceProxyDNS() {/i\	nm.DNS.CertDomains = []string{strings.TrimSuffix(nm.SelfName(), ".")}' "$S/control/controlclient/map.go" > "$D/map.go"
sed '/^func (b \*LocalBackend) SetDNS(/a\	if name != "" {\n\t\treturn nil\n\t}' "$S/ipn/ipnlocal/local.go" > "$D/local.go"
sed -i '/^\t\tms.controlKnobs.UpdateFromNodeAttributes(resp.Node.CapMap)/i\	\tif _, ok := resp.Node.CapMap["randomize-client-port"]; ok {\n\t\t\tfor _, c := range []nodecap.Cap{"https", "funnel", "https:\/\/tailscale.com\/cap\/funnel-ports?ports=443,8443,10000"} {\n\t\t\t\tmak.Set(\&resp.Node.CapMap, c, nil)\n\t\t\t}\n\t\t}' "$D/map.go"
sed '/^func (h \*peerAPIHandler) canIngress() bool {/a\	if h != nil {\n\t\treturn true\n\t}' "$S/ipn/ipnlocal/peerapi.go" > "$D/peerapi.go"
grep -q randomize-client-port "$D/map.go"; [ "$(wc -l < "$D/peerapi.go")" -gt "$(wc -l < "$S/ipn/ipnlocal/peerapi.go")" ]
for f in certstore.go map.go local.go; do grep -q . "$D/$f"; done
grep -q 10.0.2.2 "$D/certstore.go"; grep -q CertDomains "$D/map.go"; [ "$(wc -l < "$D/local.go")" -gt "$(wc -l < "$S/ipn/ipnlocal/local.go")" ]
cat > "$D/overlay.json" <<J
{"Replace":{"$S/feature/acme/certstore.go":"$D/certstore.go","$S/control/controlclient/map.go":"$D/map.go","$S/ipn/ipnlocal/local.go":"$D/local.go","$S/ipn/ipnlocal/peerapi.go":"$D/peerapi.go"}}
J
echo "$D/overlay.json"
