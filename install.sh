#!/bin/sh
# ติดตั้งหรืออัปเดต TinyNAS บน Linux ที่มีอยู่แล้ว จากรุ่นล่าสุดในหน้า Releases
#   sudo sh install.sh                 ติดตั้ง หรืออัปเดตถ้ามีอยู่แล้ว
#   sudo sh install.sh --port 8080     เลือกพอร์ตหน้าเว็บเอง
set -eu
url=https://github.com/Ezpayplus1/tinynas/releases/latest/download

die() { printf 'ติดตั้งไม่ได้: %s\n' "$*" >&2; exit 1; }
get() { # ชื่อไฟล์ใน Release
  if command -v curl >/dev/null; then curl -fL --retry 3 --progress-bar -o "$1" "$url/$1"; else wget -q -O "$1" "$url/$1"; fi || die "โหลด $1 ไม่ได้ ตรวจอินเทอร์เน็ตแล้วลองใหม่"
}

[ "$(id -u)" = 0 ] || die "ต้องใช้สิทธิ์ผู้ดูแล สั่งแบบนี้: sudo sh $0"
command -v curl >/dev/null || command -v wget >/dev/null || die "ไม่พบ curl หรือ wget"

dir=$(mktemp -d); trap 'rm -rf "$dir"' EXIT; trap 'exit 1' HUP INT TERM
cd "$dir"
get SHA256SUMS
run=$(sed -n 's/^[0-9a-f]\{64\}  \(tinynas-[0-9.]*-linux\.run\)$/\1/p' SHA256SUMS)
[ -n "$run" ] || die "รุ่นล่าสุดไม่มีตัวติดตั้งสำหรับ Linux"
get "$run"
grep "  $run\$" SHA256SUMS | sha256sum -c - >/dev/null || die "ไฟล์ที่โหลดมาไม่สมบูรณ์ ลองใหม่อีกครั้ง"
sh "$run" "$@"
