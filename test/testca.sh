#!/bin/bash
# testca.sh TAILSCALE_SOURCE OUTPUT_FOLDER : prints the path of a go build overlay file for the test suites "app" and "funnel"
# Headscale doesn't issue certificate names or write DNS, so three places are replaced: the CA is Pebble, the certificate name = the machine name, and writing DNS is skipped
# It doesn't support Funnel either, so two more places are replaced: Funnel is allowed when the machine has the randomize-client-port attribute, and any machine may act as an ingress relay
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
