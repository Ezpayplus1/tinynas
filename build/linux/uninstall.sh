#!/bin/sh
# Removes TinyNAS from this Linux. Your files and settings aren't touched
set -eu
lang=${LC_ALL:-${LC_MESSAGES:-${LANG:-}}}
say() { # English Thai
  case $lang in th*) echo "$2" ;; *) echo "$1" ;; esac
}
[ "$(id -u)" = 0 ] || { say "Administrator rights are needed: sudo sh $0" "ต้องใช้สิทธิ์ผู้ดูแล: sudo sh $0" >&2; exit 1; }
file=$(sed -n 's/^ *"file": *"\(.*\)".*/\1/p' /var/lib/tinynas/config.json 2>/dev/null || true)
systemctl disable -q --now tinynas || true
systemctl stop tinynas-trial.timer 2>/dev/null || true
rm -f /etc/systemd/system/tinynas.service /etc/udev/rules.d/61-tinynas.rules
systemctl daemon-reload
udevadm control --reload 2>/dev/null || true
rmdir /srv/tinynas 2>/dev/null || [ ! -d /srv/tinynas ] || left=yes
if getent passwd tinynas >/dev/null; then userdel tinynas || true; fi
rm -rf /opt/tinynas
say "TinyNAS has been removed. Your files and settings are still here, and work again right after reinstalling" \
  "ถอน TinyNAS แล้ว ข้อมูลและการตั้งค่ายังอยู่ ติดตั้งใหม่แล้วใช้ต่อได้ทันที"
say "    Settings: /var/lib/tinynas" "    การตั้งค่า: /var/lib/tinynas"
[ -z "$file" ] || say "    Storage file: $file" "    ไฟล์ที่เก็บข้อมูล: $file"
[ -z "${left-}" ] || say "    /srv/tinynas isn't empty. It has files that were put there while TinyNAS wasn't running, so it stays" \
  "    /srv/tinynas ไม่ว่าง มีไฟล์ที่ถูกวางไว้ตอน TinyNAS ไม่ได้เปิดอยู่ จึงไม่ลบให้"
say "To erase them for good, delete the items above yourself" "ถ้าต้องการลบทิ้งถาวร ให้ลบรายการข้างบนเอง"
