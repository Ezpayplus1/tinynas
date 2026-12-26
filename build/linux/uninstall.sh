#!/bin/sh
# ถอน TinyNAS ออกจาก Linux ไม่แตะข้อมูลและการตั้งค่า
set -eu
[ "$(id -u)" = 0 ] || { echo "ต้องใช้สิทธิ์ผู้ดูแล: sudo sh $0" >&2; exit 1; }
file=$(sed -n 's/^ *"file": *"\(.*\)".*/\1/p' /var/lib/tinynas/config.json 2>/dev/null || true)
systemctl disable -q --now tinynas || true
systemctl stop tinynas-trial.timer 2>/dev/null || true
rm -f /etc/systemd/system/tinynas.service /etc/udev/rules.d/61-tinynas.rules
systemctl daemon-reload
udevadm control --reload 2>/dev/null || true
rmdir /srv/tinynas 2>/dev/null || [ ! -d /srv/tinynas ] || left=yes
if getent passwd tinynas >/dev/null; then userdel tinynas || true; fi
rm -rf /opt/tinynas
echo "ถอน TinyNAS แล้ว ข้อมูลและการตั้งค่ายังอยู่ ติดตั้งใหม่แล้วใช้ต่อได้ทันที"
echo "    การตั้งค่า: /var/lib/tinynas"
[ -z "$file" ] || echo "    ไฟล์ที่เก็บข้อมูล: $file"
[ -z "${left-}" ] || echo "    /srv/tinynas ไม่ว่าง มีไฟล์ที่ถูกวางไว้ตอน TinyNAS ไม่ได้เปิดอยู่ จึงไม่ลบให้"
echo "ถ้าต้องการลบทิ้งถาวร ให้ลบรายการข้างบนเอง"
