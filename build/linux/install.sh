#!/bin/sh
# ตัวติดตั้ง TinyNAS @VERSION@ บน Linux ที่มีอยู่แล้ว (x86-64, systemd)
#
#   sudo sh tinynas-@VERSION@-linux.run                 ติดตั้ง หรืออัปเดตถ้ามีอยู่แล้ว
#   sudo sh tinynas-@VERSION@-linux.run --port 8080     เลือกพอร์ตหน้าเว็บเอง
#   sudo sh /opt/tinynas/app/uninstall.sh               ถอนการติดตั้ง ข้อมูลไม่ถูกลบ
#
# สิ่งที่เพิ่มในเครื่อง: /opt/tinynas (โปรแกรม), /var/lib/tinynas (การตั้งค่า), /srv/tinynas (จุดเปิดที่เก็บข้อมูล),
# บริการ tinynas.service, ผู้ใช้ระบบ tinynas และ /etc/udev/rules.d/61-tinynas.rules
set -eu
umask 022

say() { printf '%s\n' "$*"; }
die() { printf 'ติดตั้งไม่ได้: %s\n' "$*" >&2; exit 1; }

port= https=
while [ $# -gt 0 ]; do
  case $1 in
    --port) port=${2:-}; shift ;;
    --https-port) https=${2:-}; shift ;;
    *) sed -n '2,9s/^# \{0,1\}//p' "$0"; exit 2 ;;
  esac
  [ $# -gt 0 ] && shift
done
for p in $port $https; do
  case $p in *[!0-9]*) die "พอร์ตไม่ถูกต้อง: $p" ;; esac
  [ "$p" -ge 1 ] && [ "$p" -le 65535 ] || die "พอร์ตไม่ถูกต้อง: $p"
done

[ "$(id -u)" = 0 ] || die "ต้องใช้สิทธิ์ผู้ดูแล สั่งแบบนี้: sudo sh $0"
[ "$(uname -m)" = x86_64 ] || die "ใช้ได้เฉพาะเครื่อง x86-64 เครื่องนี้เป็น $(uname -m)"
[ -d /run/systemd/system ] || die "ต้องเป็น Linux ที่ใช้ systemd"
[ -f /sys/fs/cgroup/cgroup.controllers ] || die "Linux เครื่องนี้เก่าเกินไป (ไม่ได้ใช้ cgroup v2)"
if systemd-detect-virt -cq; then die "รันในคอนเทนเนอร์ไม่ได้ ต้องติดตั้งบนตัวเครื่องหรือเครื่องเสมือน"; fi
kernel=$(uname -r); major=${kernel%%.*}; minor=${kernel#*.}; minor=${minor%%[!0-9]*}
[ "$major" -gt 5 ] || { [ "$major" -eq 5 ] && [ "$minor" -ge 15 ]; } || die "ต้องใช้เคอร์เนล 5.15 ขึ้นไป เครื่องนี้เป็น $kernel"
for c in awk getent groupadd gzip modprobe sha256sum tail tar useradd; do
  command -v $c >/dev/null || die "ไม่พบคำสั่ง $c"
done
for m in btrfs nf_tables loop tun ksmbd nls_utf8; do modprobe -q $m || true; done
grep -qw btrfs /proc/filesystems || die "เคอร์เนลนี้ไม่มี Btrfs"
[ -d /sys/module/nf_tables ] || die "เคอร์เนลนี้ไม่มี nf_tables ซึ่งใช้กันคนนอกบ้าน"

start=$(awk '/^__PAYLOAD__$/ { print NR + 1; exit }' "$0")
[ "$(tail -n +"$start" "$0" | sha256sum | cut -c1-64)" = @SHA@ ] || die "ไฟล์ติดตั้งไม่สมบูรณ์ โหลดใหม่แล้วลองอีกครั้ง"

listening() { # พอร์ต TCP นี้มีโปรแกรมรอรับอยู่ไหม
  awk -v p="$(printf ':%04X' "$1")" '$4 == "0A" && substr($2, length($2) - 4) == p { f = 1 } END { exit !f }' /proc/net/tcp $([ -r /proc/net/tcp6 ] && echo /proc/net/tcp6)
}
pick() { # พอร์ตแรกที่ว่าง
  for p; do listening "$p" || { echo "$p"; return; }; done
}

old=no; [ -d /opt/tinynas/app ] && old=yes
conf=/var/lib/tinynas/host.json
mkdir -p /opt/tinynas; mkdir -p -m 700 /var/lib/tinynas
if [ -f $conf ]; then
  [ -n "$port" ] || port=$(sed -n 's/.*"http": *\([0-9]*\).*/\1/p' $conf)
  [ -n "$https" ] || https=$(sed -n 's/.*"https": *\([0-9]*\).*/\1/p' $conf)
elif [ -n "$port" ] && listening "$port"; then
  die "พอร์ต $port มีโปรแกรมอื่นใช้อยู่"
fi
[ -n "$port" ] || port=$(pick 80 8080 8088 18080)
[ -n "$https" ] || https=$(pick 443 8443 18443)
[ -n "$port" ] && [ -n "$https" ] || die "หาพอร์ตว่างให้หน้าเว็บไม่ได้ เลือกเองด้วย --port และ --https-port"
[ "$port" != "$https" ] || die "พอร์ตหน้าเว็บกับพอร์ต HTTPS ต้องไม่ซ้ำกัน"

say "กำลังติดตั้ง TinyNAS @VERSION@"
rm -rf /opt/tinynas/new; mkdir /opt/tinynas/new
tail -n +"$start" "$0" | tar xzf - -C /opt/tinynas/new || { rm -rf /opt/tinynas/new; die "แตกไฟล์ไม่ได้ พื้นที่อาจเต็ม"; }

if ! getent passwd tinynas >/dev/null; then
  id=979
  while getent passwd $id >/dev/null || getent group $id >/dev/null; do id=$((id - 1)); done
  groupadd -r -g $id tinynas
  useradd -r -u $id -g $id -M -d / -s /usr/sbin/nologin -c TinyNAS tinynas
fi

put() { # วางไฟล์ของระบบจากรุ่นที่อยู่ใน /opt/tinynas/app
  cp /opt/tinynas/app/tinynas.service /etc/systemd/system/tinynas.service
  mkdir -p /etc/udev/rules.d; cp /opt/tinynas/app/61-tinynas.rules /etc/udev/rules.d/61-tinynas.rules
  if command -v restorecon >/dev/null; then restorecon -R /opt/tinynas /etc/systemd/system/tinynas.service || true; fi
  udevadm control --reload 2>/dev/null || true
  systemctl daemon-reload
}
[ $old = no ] || systemctl stop tinynas || true
rm -rf /opt/tinynas/old
[ ! -f $conf ] || cp $conf $conf.old
printf '{"http":%s,"https":%s}\n' "$port" "$https" > $conf
[ $old = no ] || mv /opt/tinynas/app /opt/tinynas/old
mv /opt/tinynas/new /opt/tinynas/app
put
systemctl enable -q tinynas
systemctl restart tinynas || true

if ! urls=$(/opt/tinynas/app/bin/nasd check); then
  say "TinyNAS เปิดไม่ขึ้น บันทึกล่าสุด:"
  journalctl -u tinynas -n 15 --no-pager -o cat || true
  if [ $old = yes ]; then
    systemctl stop tinynas || true
    rm -rf /opt/tinynas/app; mv /opt/tinynas/old /opt/tinynas/app; mv $conf.old $conf
    put; systemctl restart tinynas || true
    die "กลับไปใช้รุ่นเดิมให้แล้ว"
  fi
  sh /opt/tinynas/app/uninstall.sh >/dev/null || true
  die "ถอนสิ่งที่ติดตั้งออกให้แล้ว"
fi
rm -rf /opt/tinynas/old $conf.old

say ""
say "TinyNAS @VERSION@ พร้อมใช้แล้ว เปิดจากเครื่องไหนในบ้านก็ได้"
say "$urls" | sed 's/^/    /'
if [ ! -e /sys/class/ksmbd-control ]; then
  say ""; say "หมายเหตุ: Linux เครื่องนี้ไม่มีโมดูล ksmbd จึงเปิดเป็นไดรฟ์เครือข่าย (SMB) ไม่ได้ หน้าเว็บไฟล์ยังใช้ได้"
elif ! modprobe -q nls_utf8; then
  say ""; say "หมายเหตุ: Linux เครื่องนี้ขาดโมดูล nls_utf8 ชื่อไฟล์ภาษาไทยจะเพี้ยน จึงยังไม่เปิดไดรฟ์เครือข่าย (SMB)"
  if command -v apt-get >/dev/null; then say "ให้สั่ง:"; say "    sudo apt install linux-modules-extra-$kernel"; fi
elif [ $old = no ] && listening 445; then
  say ""; say "หมายเหตุ: พอร์ต 445 มีโปรแกรมอื่นใช้อยู่ (มักเป็น Samba) ไดรฟ์เครือข่ายของ TinyNAS จะเปิดเองเมื่อพอร์ตว่าง"
fi
if command -v ufw >/dev/null && ufw status 2>/dev/null | grep -q '^Status: active'; then
  say ""; say "ไฟร์วอลล์ ufw ของเครื่องเปิดอยู่ ถ้าเข้าจากเครื่องอื่นไม่ได้ ให้สั่ง:"
  say "    sudo ufw allow $port,$https,445/tcp"
elif command -v firewall-cmd >/dev/null && firewall-cmd -q --state 2>/dev/null; then
  say ""; say "ไฟร์วอลล์ firewalld ของเครื่องเปิดอยู่ ถ้าเข้าจากเครื่องอื่นไม่ได้ ให้สั่ง:"
  say "    sudo firewall-cmd --permanent --add-port=$port/tcp --add-port=$https/tcp --add-port=445/tcp && sudo firewall-cmd --reload"
fi
exit 0
__PAYLOAD__
