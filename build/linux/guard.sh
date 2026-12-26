#!/bin/sh
# systemd รันไฟล์นี้ก่อนเปิด TinyNAS ทุกครั้ง ทำหน้าที่เหมือน GRUB ของแบบ USB: ลองรุ่นใหม่ได้ครั้งเดียว
# ถ้าบริการเริ่มอีกครั้งโดยรุ่นที่ลองยังไม่ยืนยันตัวเอง (เปิดไม่ขึ้น ค้าง หรือไฟดับ) จะกลับช่องเดิมก่อนเปิด
#   trial   ช่องที่ขอให้ลอง หน้าเว็บเป็นคนเขียน
#   trying  ช่องเดิมที่ต้องกลับ nasd ลบเมื่อยืนยันว่าใช้งานได้
cd /opt/tinynas || exit 0

use() {
  [ -x "$1/bin/nasd" ] || return 1
  ln -sfn "$1" app.new && mv -fT app.new app && sync
}
slot() {
  s=; read -r s < "$1" 2>/dev/null || true
  case $s in a | b) echo "$s" ;; esac
}

if [ -f trying ]; then
  back=$(slot trying)
  [ -z "$back" ] || use "$back" || true
  rm -f trying; sync
fi
if [ -f trial ]; then
  new=$(slot trial); old=$(readlink app)
  if [ -n "$new" ] && [ "$new" != "$old" ] && [ -x "$new/bin/nasd" ]; then
    echo "$old" > trying.new && mv -f trying.new trying && sync
    rm -f trial
    if command -v restorecon >/dev/null; then restorecon -R "/opt/tinynas/$new" || true; fi
    use "$new" || rm -f trying
    # nasd รุ่นใหม่จับเวลาเอง 5 นาที ตัวนี้เผื่อกรณีที่มันค้างจนทำอะไรไม่ได้
    systemctl stop tinynas-trial.timer 2>/dev/null || true
    systemd-run -q --collect --unit=tinynas-trial --on-active=7min /bin/sh -c '[ ! -f /opt/tinynas/trying ] || systemctl restart tinynas' || true
  fi
  rm -f trial; sync
fi
exit 0
