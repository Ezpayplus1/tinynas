#!/bin/bash
# ทดสอบ build/installer.sh กับ repo จำลอง: clone แล้วได้ไฟล์เดิมทุกไบต์ อัปเดตได้ และไม่แตะ branch อื่น
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd); W=$(mktemp -d); trap 'rm -rf "${W:?}"' EXIT; cd "$W"
export GIT_CONFIG_GLOBAL=/dev/null GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.com GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.com
fail() { echo "ไม่ผ่าน: $1" >&2; exit 1; }
release() { # รุ่น: ไฟล์ติดตั้งปลอมที่มีทั้ง CRLF และไบต์ศูนย์
  mkdir "r$1"; { printf '#!/bin/sh\necho %s\nexit 0\r\n' "$1"; head -c 200000 /dev/urandom; printf '\r\n\0\n'; } > "r$1/tinynas-$1-linux.run"
  echo "ใบอนุญาต" > "r$1/licenses.txt"; ( cd "r$1"; sha256sum -- * > SHA256SUMS )
}
put() { ( cd src; bash "$ROOT/build/installer.sh" "$W/r$1" "$1" ) > log 2>&1; }
git init -q --bare -b main repo.git; git init -q -b main src
( cd src; git remote add origin "$W/repo.git"; echo '* text=auto eol=crlf' > .gitattributes; echo a > a; git add -A; git commit -qm a; git push -q origin main ); main=$(git -C repo.git rev-parse main)
for v in 1.2.3 1.10.0 1.11.0; do release $v; done

put 1.2.3 || { cat log; fail "สร้าง branch"; }
git clone -q --depth 1 -b installer "file://$W/repo.git" tinynas; cmp tinynas/tinynas-linux.run r1.2.3/tinynas-1.2.3-linux.run || fail "ไฟล์ไม่ตรง"
[ "$(sh tinynas/tinynas-linux.run)" = 1.2.3 ] || fail "รันไม่ได้"
git clone -q -c core.autocrlf=true --depth 1 -b installer "file://$W/repo.git" crlf; cmp crlf/tinynas-linux.run r1.2.3/tinynas-1.2.3-linux.run || fail "autocrlf ทำไฟล์เพี้ยน"

put 1.10.0 || { cat log; fail "เปลี่ยนรุ่น"; }
git -C tinynas fetch -q --depth 1; git -C tinynas reset -q --hard origin/installer # คำสั่งอัปเดตในคู่มือ
cmp tinynas/tinynas-linux.run r1.10.0/tinynas-1.10.0-linux.run || fail "อัปเดตแล้วไม่ได้รุ่นใหม่"; grep -q 1.10.0 tinynas/README.md || fail "README ไม่เปลี่ยน"
[ "$(git -C repo.git rev-list --count installer)" = 1 ] || fail "ไฟล์รุ่นเก่าสะสม"

echo x >> r1.11.0/tinynas-1.11.0-linux.run; put 1.11.0 && fail "รับไฟล์ที่ checksum ไม่ตรง"
put 1.10 2>/dev/null && fail "รับรุ่นที่ไม่มีไฟล์"
cmp <(git -C repo.git show installer:tinynas-linux.run) r1.10.0/tinynas-1.10.0-linux.run || fail "ล้มแล้ว branch เปลี่ยน"
[ "$(git -C repo.git rev-parse main)" = "$main" ] && [ -z "$(git -C src status --porcelain)" ] || fail "branch อื่นหรือไฟล์ที่เช็กเอาต์อยู่ถูกแตะ"
echo "ผ่าน: ติดตั้งและอัปเดตด้วย git clone"
