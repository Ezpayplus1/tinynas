#!/bin/bash
# Tests build/installer.sh with a fake repo: a clone gives the same files byte for byte, updates work, and other branches aren't touched
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd); W=$(mktemp -d); trap 'rm -rf "${W:?}"' EXIT; cd "$W"
export GIT_CONFIG_GLOBAL=/dev/null GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.com GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.com
fail() { echo "failed: $1" >&2; exit 1; }
release() { # version: a fake installer with both CRLF and null bytes
  mkdir "r$1"; { printf '#!/bin/sh\necho %s\nexit 0\r\n' "$1"; head -c 200000 /dev/urandom; printf '\r\n\0\n'; } > "r$1/tinynas-$1-linux.run"
  echo "licenses" > "r$1/licenses.txt"; ( cd "r$1"; sha256sum -- * > SHA256SUMS )
}
put() { ( cd src; bash "$ROOT/build/installer.sh" "$W/r$1" "$1" ) > log 2>&1; }
git init -q --bare -b main repo.git; git init -q -b main src
( cd src; git remote add origin "$W/repo.git"; echo '* text=auto eol=crlf' > .gitattributes; echo a > a; git add -A; git commit -qm a; git push -q origin main ); main=$(git -C repo.git rev-parse main)
for v in 1.2.3 1.10.0 1.11.0; do release $v; done

put 1.2.3 || { cat log; fail "create the branch"; }
git clone -q --depth 1 -b installer "file://$W/repo.git" tinynas; cmp tinynas/tinynas-linux.run r1.2.3/tinynas-1.2.3-linux.run || fail "the files differ"
[ "$(sh tinynas/tinynas-linux.run)" = 1.2.3 ] || fail "can't run it"
git clone -q -c core.autocrlf=true --depth 1 -b installer "file://$W/repo.git" crlf; cmp crlf/tinynas-linux.run r1.2.3/tinynas-1.2.3-linux.run || fail "autocrlf damaged the file"

put 1.10.0 || { cat log; fail "change the version"; }
git -C tinynas fetch -q --depth 1; git -C tinynas reset -q --hard origin/installer # the update command from the guide
cmp tinynas/tinynas-linux.run r1.10.0/tinynas-1.10.0-linux.run || fail "no new version after updating"; grep -q 1.10.0 tinynas/README.md || fail "the README didn't change"
[ "$(git -C repo.git rev-list --count installer)" = 1 ] || fail "old files pile up"

echo x >> r1.11.0/tinynas-1.11.0-linux.run; put 1.11.0 && fail "accepted a file with the wrong checksum"
put 1.10 2>/dev/null && fail "accepted a version without a file"
cmp <(git -C repo.git show installer:tinynas-linux.run) r1.10.0/tinynas-1.10.0-linux.run || fail "the branch changed after a failure"
[ "$(git -C repo.git rev-parse main)" = "$main" ] && [ -z "$(git -C src status --porcelain)" ] || fail "another branch or the checked-out files were touched"
echo "ok: install and update with git clone"
