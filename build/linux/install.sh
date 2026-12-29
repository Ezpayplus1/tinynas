#!/bin/sh
# TinyNAS @VERSION@ installer for an existing Linux (x86-64, systemd)
#
#   sudo sh tinynas-@VERSION@-linux.run                 install, or update if already installed
#   sudo sh tinynas-@VERSION@-linux.run --port 8080     choose the port of the web page
#   sudo sh tinynas-@VERSION@-linux.run --no-web-update no updates from the web page (--web-update turns them back on)
#   sudo sh /opt/tinynas/app/uninstall.sh               uninstall, your files are not deleted
#
# What it adds: /opt/tinynas (program), /var/lib/tinynas (settings), /srv/tinynas (where the storage is opened),
# the service tinynas.service, the system user tinynas and /etc/udev/rules.d/61-tinynas.rules
# tinynas-linux amd64 @VERSION@ @SHA@
# tinynas-sig @SIG@
set -eu
umask 022

# Messages are in English, or Thai when the system language is Thai
lang=${LC_ALL:-${LC_MESSAGES:-${LANG:-}}}
say() { # English [Thai]
  case $lang in th*) printf '%s\n' "${2-$1}" ;; *) printf '%s\n' "$1" ;; esac
}
die() { # English Thai
  say "Can't install: $1" "ติดตั้งไม่ได้: $2" >&2; exit 1
}

port= https= web=
while [ $# -gt 0 ]; do
  case $1 in
    --port) port=${2:-}; shift ;;
    --https-port) https=${2:-}; shift ;;
    --web-update) web=true ;;
    --no-web-update) web=false ;;
    *) sed -n '2,10s/^# \{0,1\}//p' "$0"; exit 2 ;;
  esac
  [ $# -gt 0 ] && shift
done
for p in $port $https; do
  case $p in *[!0-9]*) die "invalid port: $p" "พอร์ตไม่ถูกต้อง: $p" ;; esac
  [ "$p" -ge 1 ] && [ "$p" -le 65535 ] || die "invalid port: $p" "พอร์ตไม่ถูกต้อง: $p"
done

[ "$(id -u)" = 0 ] || die "administrator rights are needed, run: sudo sh $0" "ต้องใช้สิทธิ์ผู้ดูแล สั่งแบบนี้: sudo sh $0"
[ "$(uname -m)" = x86_64 ] || die "this only works on x86-64, this machine is $(uname -m)" "ใช้ได้เฉพาะเครื่อง x86-64 เครื่องนี้เป็น $(uname -m)"
[ -d /run/systemd/system ] || die "this Linux doesn't use systemd" "Linux เครื่องนี้ไม่ได้ใช้ systemd"
[ -f /sys/fs/cgroup/cgroup.controllers ] || die "this Linux is too old (it doesn't use cgroup v2)" "Linux เครื่องนี้เก่าเกินไป (ไม่ได้ใช้ cgroup v2)"
if systemd-detect-virt -cq; then die "it doesn't run in a container, install it on the machine itself or in a virtual machine" "ใช้ในคอนเทนเนอร์ไม่ได้ ต้องติดตั้งบนเครื่องจริงหรือเครื่องเสมือน"; fi
kernel=$(uname -r); major=${kernel%%.*}; minor=${kernel#*.}; minor=${minor%%[!0-9]*}
[ "$major" -gt 5 ] || { [ "$major" -eq 5 ] && [ "$minor" -ge 15 ]; } || die "kernel 5.15 or newer is needed, this machine has $kernel" "ต้องใช้เคอร์เนล 5.15 ขึ้นไป เครื่องนี้เป็น $kernel"
for c in awk getent groupadd gzip modprobe sha256sum tail tar useradd; do
  command -v $c >/dev/null || die "the command $c is missing" "ไม่พบคำสั่ง $c"
done
for m in btrfs nf_tables loop tun ksmbd nls_utf8; do modprobe -q $m || true; done
grep -qw btrfs /proc/filesystems || die "this kernel has no Btrfs" "เคอร์เนลนี้ไม่มี Btrfs"
[ -d /sys/module/nf_tables ] || die "this kernel has no nf_tables, which keeps strangers out" "เคอร์เนลนี้ไม่มี nf_tables ซึ่งใช้กันคนนอกบ้าน"

start=$(awk '/^__PAYLOAD__$/ { print NR + 1; exit }' "$0")
[ "$(tail -n +"$start" "$0" | sha256sum | cut -c1-64)" = @SHA@ ] || die "the installer file is incomplete, download it again and retry" "ไฟล์ติดตั้งไม่สมบูรณ์ ดาวน์โหลดใหม่แล้วลองอีกครั้ง"

listening() { # is a program listening on this TCP port?
  awk -v p="$(printf ':%04X' "$1")" '$4 == "0A" && substr($2, length($2) - 4) == p { f = 1 } END { exit !f }' /proc/net/tcp $([ -r /proc/net/tcp6 ] && echo /proc/net/tcp6)
}
pick() { # the first free port
  for p; do listening "$p" || { echo "$p"; return; }; done
}

# The program has two slots, a and b, like the USB version. app links to the one in use. Before 0.11 app was a real folder
old=no cur=a; [ ! -d /opt/tinynas/app ] || old=yes
if [ -L /opt/tinynas/app ]; then cur=$(readlink /opt/tinynas/app); fi
case $cur in a) next=b ;; b) next=a ;; *) die "/opt/tinynas/app doesn't belong to TinyNAS" "/opt/tinynas/app ไม่ใช่ของ TinyNAS" ;; esac
[ $old = yes ] || next=a
conf=/var/lib/tinynas/host.json
mkdir -p /opt/tinynas; mkdir -p -m 700 /var/lib/tinynas
if [ -f $conf ]; then
  [ -n "$port" ] || port=$(sed -n 's/.*"http": *\([0-9]*\).*/\1/p' $conf)
  [ -n "$https" ] || https=$(sed -n 's/.*"https": *\([0-9]*\).*/\1/p' $conf)
  [ -n "$web" ] || web=$(sed -n 's/.*"web_update": *\([a-z]*\).*/\1/p' $conf)
elif [ -n "$port" ] && listening "$port"; then
  die "another program uses port $port" "พอร์ต $port มีโปรแกรมอื่นใช้อยู่"
fi
[ -n "$port" ] || port=$(pick 80 8080 8088 18080)
[ -n "$https" ] || https=$(pick 443 8443 18443)
[ -n "$web" ] || web=true
[ -n "$port" ] && [ -n "$https" ] || die "no free port for the web page, choose with --port and --https-port" "หาพอร์ตว่างให้หน้าเว็บไม่ได้ เลือกเองด้วย --port และ --https-port"
[ "$port" != "$https" ] || die "the web page port and the HTTPS port must differ" "พอร์ตหน้าเว็บกับพอร์ต HTTPS ต้องไม่ซ้ำกัน"

say "Installing TinyNAS @VERSION@" "กำลังติดตั้ง TinyNAS @VERSION@"
rm -rf /opt/tinynas/new; mkdir /opt/tinynas/new
tail -n +"$start" "$0" | tar xzf - -C /opt/tinynas/new || { rm -rf /opt/tinynas/new; die "can't unpack the files, the disk may be full" "แตกไฟล์ไม่ได้ พื้นที่อาจเต็ม"; }

if ! getent passwd tinynas >/dev/null; then
  id=979
  while getent passwd $id >/dev/null || getent group $id >/dev/null; do id=$((id - 1)); done
  groupadd -r -g $id tinynas
  useradd -r -u $id -g $id -M -d / -s /usr/sbin/nologin -c TinyNAS tinynas
fi

put() { # slot  switches to this slot and places the system files of the version in it
  ln -sfn "$1" /opt/tinynas/app.new; mv -fT /opt/tinynas/app.new /opt/tinynas/app
  if [ -f /opt/tinynas/app/guard.sh ]; then cp /opt/tinynas/app/guard.sh /opt/tinynas/guard.sh; fi
  cp /opt/tinynas/app/tinynas.service /etc/systemd/system/tinynas.service
  mkdir -p /etc/udev/rules.d; cp /opt/tinynas/app/61-tinynas.rules /etc/udev/rules.d/61-tinynas.rules
  if command -v restorecon >/dev/null; then restorecon -R /opt/tinynas /etc/systemd/system/tinynas.service || true; fi
  udevadm control --reload 2>/dev/null || true
  systemctl daemon-reload
}
[ $old = no ] || systemctl stop tinynas || true
rm -f /opt/tinynas/trial /opt/tinynas/trying /var/lib/tinynas/update.json
[ ! -f $conf ] || cp $conf $conf.old
printf '{"http":%s,"https":%s,"web_update":%s}\n' "$port" "$https" "$web" > $conf
rm -rf /opt/tinynas/old "/opt/tinynas/$next"
if [ $old = yes ] && [ ! -L /opt/tinynas/app ]; then rm -rf /opt/tinynas/a; mv /opt/tinynas/app /opt/tinynas/a; fi
mv /opt/tinynas/new "/opt/tinynas/$next"
put $next
systemctl enable -q tinynas
systemctl restart tinynas || true

if ! urls=$(/opt/tinynas/app/bin/nasd check); then
  say "TinyNAS didn't start. The latest log:" "TinyNAS เปิดไม่ขึ้น บันทึกล่าสุด:"
  journalctl -u tinynas -n 15 --no-pager -o cat || true
  if [ $old = yes ]; then
    systemctl stop tinynas || true
    mv $conf.old $conf; put "$cur"; rm -rf "/opt/tinynas/$next"
    systemctl restart tinynas || true
    die "the old version is back in use" "กลับมาใช้รุ่นเดิมแล้ว"
  fi
  sh /opt/tinynas/app/uninstall.sh >/dev/null || true
  die "everything that was installed has been removed" "ถอนทุกอย่างที่ติดตั้งออกแล้ว"
fi
rm -f $conf.old
# Keep the old version so the web page can go back to it. Versions before 0.11 can't be gone back to that way, so they aren't kept
[ $old = no ] || [ -f "/opt/tinynas/$cur/guard.sh" ] || rm -rf "/opt/tinynas/$cur"

say ""
say "TinyNAS @VERSION@ is ready. Open it from any device at home" "TinyNAS @VERSION@ พร้อมใช้แล้ว เปิดได้จากทุกเครื่องในบ้าน"
say "$urls" | sed 's/^/    /'
if [ ! -e /sys/class/ksmbd-control ]; then
  say ""; say "Note: this Linux has no ksmbd module, so network drives (SMB) don't work. The files page still does" \
    "หมายเหตุ: Linux เครื่องนี้ไม่มีโมดูล ksmbd จึงเปิดไดรฟ์เครือข่าย (SMB) ไม่ได้ แต่หน้าไฟล์ในเว็บยังใช้ได้"
elif ! modprobe -q nls_utf8; then
  say ""; say "Note: this Linux lacks the nls_utf8 module. File names that aren't English would be ruined, so network drives (SMB) stay off" \
    "หมายเหตุ: Linux เครื่องนี้ไม่มีโมดูล nls_utf8 ชื่อไฟล์ภาษาไทยจะเพี้ยน ไดรฟ์เครือข่าย (SMB) จึงยังปิดอยู่"
  if command -v apt-get >/dev/null; then say "Run:" "ให้สั่ง:"; say "    sudo apt install linux-modules-extra-$kernel"; fi
elif [ $old = no ] && listening 445; then
  say ""; say "Note: another program uses port 445 (usually Samba). TinyNAS network drives open by themselves when the port is free" \
    "หมายเหตุ: พอร์ต 445 มีโปรแกรมอื่นใช้อยู่ (มักเป็น Samba) ไดรฟ์เครือข่ายของ TinyNAS จะเปิดเองเมื่อพอร์ตว่าง"
fi
if command -v ufw >/dev/null && ufw status 2>/dev/null | grep -q '^Status: active'; then
  say ""; say "This machine's ufw firewall is on. If other devices can't connect, run:" "ไฟร์วอลล์ ufw ของเครื่องเปิดอยู่ ถ้าเครื่องอื่นเข้าไม่ได้ ให้สั่ง:"
  say "    sudo ufw allow $port,$https,445/tcp"
elif command -v firewall-cmd >/dev/null && firewall-cmd -q --state 2>/dev/null; then
  say ""; say "This machine's firewalld firewall is on. If other devices can't connect, run:" "ไฟร์วอลล์ firewalld ของเครื่องเปิดอยู่ ถ้าเครื่องอื่นเข้าไม่ได้ ให้สั่ง:"
  say "    sudo firewall-cmd --permanent --add-port=$port/tcp --add-port=$https/tcp --add-port=445/tcp && sudo firewall-cmd --reload"
fi
exit 0
__PAYLOAD__
