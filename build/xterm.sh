#!/bin/bash
# Builds nasd/web/xterm.js.gz from npm: xterm.js (MIT) + the fit addon + CSS in one module. Only run it when changing versions
set -euo pipefail
HERE=$(cd "$(dirname "$0")/.." && pwd) T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
get() { # package version sha512
  curl -fsSL "https://registry.npmjs.org/@xterm/$1/-/$1-$2.tgz" -o "$T/$1.tgz"
  [ "$(openssl dgst -sha512 -binary "$T/$1.tgz" | base64 -w0)" = "$3" ] || { echo "the hash of $1 is wrong"; exit 1; }
  mkdir "$T/$1"; tar xzf "$T/$1.tgz" -C "$T/$1" --strip-components=1
}
get xterm 6.0.0 TQwDdQGtwwDt+2cgKDLn0IRaSxYu1tSUjgKarSDkUM0ZNiSRXFpjxEsvc/Zgc5kq5omJ+V0a8/kIM2WD3sMOYg==
get addon-fit 0.11.0 jYcgT6xtVYhnhgxh3QgYDnnNMYTcf8ElbxxFzX0IZo+vabQqSPAjC3c1wJrKB5E19VwQei89QCiZZP86DCPF7g==
python3 -I - "$T" > "$T/out.js" <<'P'
import json, re, sys
r = lambda p: open(f"{sys.argv[1]}/{p}", encoding="utf-8").read()
clean = lambda s: re.sub(r"\n//# sourceMappingURL=.*", "", s).rstrip()
fit, n = re.subn(r"export\{(\w+) as FitAddon\};?$", r"return \1", clean(r("addon-fit/lib/addon-fit.mjs")))
assert n == 1
css = re.sub(r"\s+", " ", re.sub(r"/\*.*?\*/", "", r("xterm/css/xterm.css"), flags=re.S)).strip()
print("/*! xterm.js 6.0.0, addon-fit 0.11.0\n" + r("xterm/LICENSE").strip() + "\n*/")
print(clean(r("xterm/lib/xterm.mjs")))
print("export const FitAddon=(()=>{" + fit + "})();\nexport const css=" + json.dumps(css) + ";")
P
gzip -9nc "$T/out.js" > "$HERE/nasd/web/xterm.js.gz"; ls -l "$HERE/nasd/web/xterm.js.gz"
