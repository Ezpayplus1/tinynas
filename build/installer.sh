#!/bin/bash
# เปลี่ยน branch installer ให้มีแค่ตัวติดตั้งบน Linux ของรุ่นที่ระบุ ใช้ติดตั้งด้วย git clone ได้โดยไม่ต้องบิลด์
#   bash build/installer.sh <โฟลเดอร์ที่มีไฟล์ของ Release> <รุ่น> [remote]
# branch นี้มี commit เดียวเสมอ ไฟล์รุ่นเก่าจึงไม่สะสมใน repo ไม่แตะ branch อื่นและไฟล์ที่เช็กเอาต์อยู่
set -euo pipefail
DIR=$1 VERSION=$2 REMOTE=${3:-origin}
RUN=tinynas-$VERSION-linux.run
awk -v n="$RUN" '$2 == n' "$DIR/SHA256SUMS" > "$DIR/.run.sum"
[ -s "$DIR/.run.sum" ] || { echo "ไม่พบ $RUN ใน SHA256SUMS" >&2; exit 1; }
( cd "$DIR"; sha256sum -c .run.sum )
[ -s "$DIR/licenses.txt" ] || { echo "ไม่พบ licenses.txt" >&2; exit 1; }

readme() { cat <<R
# ตัวติดตั้ง TinyNAS $VERSION บน Linux

\`\`\`bash
sudo sh tinynas-linux.run
\`\`\`

ใช้กับเครื่อง x86-64 ที่ใช้ systemd และเคอร์เนล 5.15 ขึ้นไป คู่มือและซอร์สอยู่ที่ branch \`main\` ซอร์สของส่วนที่เป็น GPL อยู่ใน Release v$VERSION
ไฟล์ในนี้สร้างเองทุกครั้งที่เผยแพร่ Release อย่าแก้ที่นี่
R
}
blob() { git hash-object -w --no-filters "$@"; } # เก็บตามจริงทุกไบต์ ไม่แปลงขึ้นบรรทัดใหม่
tree=$({
  printf '100644 blob %s\t.gitattributes\n' "$(printf '*.run binary\n' | blob --stdin)"
  printf '100644 blob %s\tREADME.md\n' "$(readme | blob --stdin)"
  printf '100644 blob %s\tlicenses.txt\n' "$(blob "$DIR/licenses.txt")"
  printf '100755 blob %s\ttinynas-linux.run\n' "$(blob "$DIR/$RUN")"
} | git mktree)
git push --force "$REMOTE" "$(git commit-tree "$tree" -m "TinyNAS $VERSION"):refs/heads/installer"
