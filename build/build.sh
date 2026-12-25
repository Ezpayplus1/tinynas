#!/bin/bash
# สร้าง TinyNAS ทั้งชุด:  bash build/build.sh [kernel|tools|tailscale|nasd|image|iso|linux|plugins|notices|sources|dist|all]
# ซอร์สอยู่ที่ $SRC (kernel, ksmbd, btrfs) ผลลัพธ์อยู่ที่ $OUT
set -euo pipefail
umask 022 # สิทธิ์ไฟล์ในแพ็กเกจเหมือนกันไม่ว่าบิลด์ที่ไหน
ROOT=$(cd "$(dirname "$0")/.." && pwd)
SRC=${SRC:-$ROOT/.cache/src}
OUT=${OUT:-$ROOT/.cache/out}
JOBS=${JOBS:-$(nproc)}
KERNEL_VER=v6.18.71 KSMBD_VER=3.5.7 BTRFS_VER=v7.3 TS_VER=1.106.8 SMART_VER=RELEASE_7_5 BUSYBOX_VER=1_36_1 FW_VER=20261124
RESTIC_VER=0.20.0 SYNCTHING_VER=2.2.0 DMS_VER=1.9.1
VERSION=${VERSION:-0.10.1}
TS_FEATURES=osrouter,nattraversal,udptransport,portmapper,gro,bakedroots,health,dnsresolvecache,unixsocketidentity,acme
TSD=$OUT/tailscaled # tailscaled ที่จะใส่ในช่อง
export KBUILD_BUILD_USER=tinynas KBUILD_BUILD_HOST=tinynas # ไม่ใส่ชื่อเครื่องที่บิลด์ลงในเคอร์เนล
export GOFLAGS=-buildvcs=false # ไม่ใส่ข้อมูล git ลงในโปรแกรม บิลด์จากไฟล์ zip หรือจาก git ได้ไฟล์เหมือนกัน
mkdir -p "$SRC" "$OUT"

fetch() { # repo tag dir
  [ -e "$SRC/$3/.ok" ] && return
  rm -rf "${SRC:?}/$3"; mkdir -p "$SRC/$3"
  curl -fsSL --retry 3 "https://codeload.github.com/$1/tar.gz/refs/tags/$2" | tar xz -C "$SRC/$3" --strip-components=1
  touch "$SRC/$3/.ok"
}

patch_once() { # dir patch  เก็บสำเนาแพตช์ที่ใส่ไปแล้วไว้เทียบ ถ้าแพตช์ในโปรเจกต์เปลี่ยน ซอร์สที่แคชไว้ใช้ต่อไม่ได้
  local m="$SRC/$1/.patched-$2" p="$ROOT/build/patches/$2"
  if [ ! -e "$m" ]; then patch -d "$SRC/$1" -p1 < "$p"; cp "$p" "$m"
  elif ! cmp -s "$m" "$p"; then echo "แพตช์ $2 เปลี่ยนแล้ว ให้ลบ $SRC/$1 แล้วบิลด์ใหม่" >&2; exit 1; fi
}

check_config() { # ค่าที่ขอ .config : ทุกค่าที่ขอต้องได้จริง ไม่เช่นนั้น Kconfig จะตัดทิ้งเงียบ ๆ
  local bad=0 l
  while read -r l; do
    case $l in
      CONFIG_*=n) grep -q "^${l%=n}=" "$2" && { echo "ยังเปิดอยู่: $l"; bad=1; } ;;
      CONFIG_*) grep -qxF "$l" "$2" || { echo "ไม่ได้ค่า: $l"; bad=1; } ;;
    esac
  done < "$1"
  return $bad
}

kconfig() {
  fetch gregkh/linux $KERNEL_VER kernel; patch_once kernel linux-ksmbd-peer-addr.patch
  mkdir -p "$OUT/kbuild"
  { cat "$ROOT/build/kernel.fragment"; [ -z "${1:-}" ] || echo "CONFIG_INITRAMFS_SOURCE=\"$1\""; } > "$OUT/kfrag"
  make -s -C "$SRC/kernel" O="$OUT/kbuild" KCONFIG_ALLCONFIG="$OUT/kfrag" allnoconfig
  check_config "$OUT/kfrag" "$OUT/kbuild/.config"
}

firmware() { # เฟิร์มแวร์การ์ดแลนจาก gitlab.com/kernel-firmware/linux-firmware เก็บในโปรเจกต์เพราะ GitLab จำกัดความถี่ในการโหลด
  [ -e "$SRC/firmware/.ok" ] && return
  mkdir -p "$SRC/firmware"; tar xzf "$ROOT/build/firmware-$FW_VER.tar.gz" -C "$SRC/firmware" --strip-components=1; touch "$SRC/firmware/.ok"
}

check_firmware() { # ทุกไฟล์ที่ไดรเวอร์ในเคอร์เนลขอ ต้องอยู่ใน initramfs
  local f bad=0
  while read -r f; do
    grep -q "^file /lib/firmware/$f " "$OUT/initramfs.list" || { echo "ขาดเฟิร์มแวร์: $f"; bad=1; }
  done < <(tr '\0' '\n' < "$OUT/kbuild/modules.builtin.modinfo" | sed -n 's/^[^=]*\.firmware=//p' | sort -u)
  return $bad
}

kernel() { kconfig "${1:-}"; make -s -C "$SRC/kernel" O="$OUT/kbuild" -j"$JOBS" bzImage; cp "$OUT/kbuild/arch/x86/boot/bzImage" "$OUT/bzImage"; }

busybox() { # shell ของ terminal ในหน้าผู้ดูแล
  fetch mirror/busybox $BUSYBOX_VER busybox; patch_once busybox busybox-keep-line-on-resize.patch
  ( cd "$SRC/busybox"; make -s allnoconfig >/dev/null 2>&1
    # ตัวเลือกย่อยโผล่มาหลังตัวหลักเปิดแล้ว จึงต้องใส่ค่าซ้ำจนครบ
    for _ in 1 2 3; do
      grep -o '^CONFIG_[A-Z0-9_]*' "$ROOT/build/busybox.fragment" > .names
      { grep -vwFf .names .config; grep '^CONFIG_' "$ROOT/build/busybox.fragment"; } > .merged; mv .merged .config
      { yes '' || true; } 2>/dev/null | make -s oldconfig >/dev/null 2>&1 || true
    done )
  check_config "$ROOT/build/busybox.fragment" "$SRC/busybox/.config"
  make -s -C "$SRC/busybox" -j"$JOBS" busybox 2> "$OUT/busybox.log" || { tail "$OUT/busybox.log"; return 1; }
  cp "$SRC/busybox/busybox" "$OUT/busybox"
}
tools() {
  fetch cifsd-team/ksmbd-tools $KSMBD_VER ksmbd; patch_once ksmbd ksmbd-tools-vpn-users.patch
  patch_once ksmbd ksmbd-tools-user-case.patch
  fetch kdave/btrfs-progs $BTRFS_VER btrfs
  ( cd "$SRC/btrfs"; [ -x configure ] || ./autogen.sh >/dev/null
    [ -f Makefile.inc ] || ./configure --disable-documentation --disable-convert --disable-zstd --disable-lzo \
      --disable-python --disable-libudev --disable-backtrace CFLAGS="-Os -ffunction-sections -fdata-sections" LDFLAGS="-Wl,--gc-sections" >/dev/null
    make -s -j"$JOBS" btrfs.box.static; cp btrfs.box.static "$OUT/btrfs.box" )
  ( cd "$SRC/ksmbd"
    [ -x configure ] || ./autogen.sh >/dev/null
    [ -f Makefile ] || ./configure --disable-krb5 --sysconfdir=/etc --localstatedir=/ --with-rundir=/run \
      CFLAGS="-Os -ffunction-sections -fdata-sections" >/dev/null
    make -s -j"$JOBS" LDFLAGS="-all-static -Wl,--gc-sections"
    cp "$(find . -name ksmbd.tools -type f -perm -1 | head -1)" "$OUT/ksmbd.tools" )
  fetch smartmontools/smartmontools $SMART_VER smart
  ( cd "$SRC/smart/smartmontools"; [ -x configure ] || ./autogen.sh >/dev/null
    [ -f Makefile ] || ./configure --without-libcap-ng --without-libsystemd --without-nvme-devicescan --without-update-smart-drivedb \
      --with-drivedbdir=no --without-smartdscriptdir --without-smartdplugindir --without-gnupg LDFLAGS="-static -Wl,--gc-sections" \
      CXXFLAGS="-Os -ffunction-sections -fdata-sections" >/dev/null
    make -s -j"$JOBS" smartctl; cp smartctl "$OUT/smartctl" )
  busybox
  strip "$OUT/smartctl" "$OUT/btrfs.box" "$OUT/ksmbd.tools" "$OUT/busybox"; ls -l "$OUT"
}

tailscale() { # [ไฟล์ overlay ผลลัพธ์] ตัดฟีเจอร์ที่ไม่ใช้ออก รวมถึงระบบส่งล็อก แล้วบีบอัดไว้บน USB
  local out=${2:-$OUT/tailscaled}
  fetch tailscale/tailscale v$TS_VER tailscale
  ( cd "$SRC/tailscale"
    CGO_ENABLED=0 go build -trimpath ${1:+-overlay "$1"} -tags "$(go run ./cmd/featuretags --min --add=$TS_FEATURES)" \
      -ldflags "-s -w -X tailscale.com/version.longStamp=$TS_VER-tinynas -X tailscale.com/version.shortStamp=$TS_VER" \
      -o "$out" ./cmd/tailscaled )
  gzip -9nc "$out" > "$out.gz"
}

nasd() { # [ldflags] ฝังแฮชของ tailscaled ไว้ เพื่อไม่รันไฟล์บน USB ที่เสียหรือถูกสลับ
  local sha; sha=$(sha256sum "$TSD" | cut -c1-64)
  ( cd "$ROOT/nasd"; go vet ./...; CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.tailscaledSHA=$sha -X main.version=$VERSION ${1:-}" -o "$OUT/nasd" . )
}

cacerts() { # เฉพาะชุดของ Mozilla ห้ามใช้ /etc/ssl/certs ของเครื่องที่บิลด์ เพราะอาจมี CA ภายในขององค์กรหรือพร็อกซีปนอยู่
  cat /usr/share/ca-certificates/mozilla/*.crt > "$OUT/ca.crt"
}

initramfs() { # รายการไฟล์แบบ gen_init_cpio ไม่ต้องใช้ root
  printf 'nas:x:1000:1000::/:/bin/false\nroot:x:0:0::/:/bin/false\n' > "$OUT/passwd"
  printf 'root:x:0:\nnas:x:1000:\n' > "$OUT/group"
  cacerts
  cat > "$OUT/initramfs.list" <<L
dir /dev 0755 0 0
nod /dev/console 0600 0 0 c 5 1
dir /proc 0755 0 0
dir /sys 0755 0 0
dir /run 0755 0 0
dir /tmp 1777 0 0
dir /etc 0755 0 0
dir /etc/ksmbd 0700 0 0
dir /etc/ssl 0755 0 0
dir /etc/ssl/certs 0755 0 0
file /etc/ssl/certs/ca-certificates.crt $OUT/ca.crt 0644 0 0
dir /boot 0700 0 0
dir /data 0755 0 0
dir /bin 0755 0 0
dir /var 0755 0 0
dir /var/lib 0755 0 0
dir /var/lib/btrfs 0700 0 0
file /etc/passwd $OUT/passwd 0644 0 0
file /etc/group $OUT/group 0644 0 0
file /init $OUT/nasd 0755 0 0
file /bin/btrfs $OUT/btrfs.box 0755 0 0
slink /bin/mkfs.btrfs btrfs 0777 0 0
file /bin/ksmbd.mountd $OUT/ksmbd.tools 0755 0 0
file /bin/smartctl $OUT/smartctl 0755 0 0
file /bin/busybox $OUT/busybox 0755 0 0
slink /bin/ksmbd.control ksmbd.mountd 0777 0 0
dir /lib 0755 0 0
dir /lib/firmware 0755 0 0
L
  firmware
  # คำสั่งใน terminal คำสั่งที่มีโปรแกรมจริงอยู่แล้วไม่ถูกทับ
  local c; for c in $("$OUT/busybox" --list); do
    grep -qF " /bin/$c " "$OUT/initramfs.list" || echo "slink /bin/$c busybox 0777 0 0" >> "$OUT/initramfs.list"
  done
  ( cd "$SRC/firmware"; for d in rtl_nic tigon bnx2; do echo "dir /lib/firmware/$d 0755 0 0"
    for f in "$d"/*; do echo "file /lib/firmware/$f $SRC/firmware/$f 0644 0 0"; done; done ) >> "$OUT/initramfs.list"
}

image() {
  initramfs; kernel "$OUT/initramfs.list"; check_firmware
  slot "$OUT/slot"
  bash "$ROOT/build/mkimage.sh" "$OUT/slot" "$OUT/tinynas.img"
  tar cf "$OUT/tinynas.update" --owner=0 --group=0 -C "$OUT/slot" info.json kernel tailscaled.gz
}

slot() { # ไฟล์หนึ่งช่องบน USB: ใช้ทั้งในอิมเมจและไฟล์อัปเดต
  rm -rf "$1"; mkdir -p "$1"
  cp "$OUT/bzImage" "$1/kernel"; cp "$TSD.gz" "$1/tailscaled.gz"
  local k t; k=$(sha256sum "$1/kernel" | cut -c1-64) t=$(sha256sum "$1/tailscaled.gz" | cut -c1-64)
  printf '{"name":"tinynas","arch":"amd64","version":"%s","files":{"kernel":"%s","tailscaled.gz":"%s"}}\n' "$VERSION" "$k" "$t" > "$1/info.json"
}

iso() { # ตัวติดตั้ง: เคอร์เนลเดียวกับอิมเมจ + initrd ที่มีอิมเมจเต็ม ทุกอย่างอยู่ในแรมหลังบูต
  local d="$OUT/iso"; rm -rf "$d"; mkdir -p "$d/root/boot/grub"
  gzip -9nc "$OUT/tinynas.img" > "$d/tinynas.img.gz"
  printf '{"size":%s,"sha256":"%s"}\n' "$(stat -c %s "$OUT/tinynas.img")" "$(sha256sum "$OUT/tinynas.img" | cut -c1-64)" > "$d/info.json"
  printf 'dir /install 0755 0 0\nfile /install/tinynas.img.gz %s 0644 0 0\nfile /install/info.json %s 0644 0 0\n' "$d/tinynas.img.gz" "$d/info.json" > "$d/list"
  "$OUT/kbuild/usr/gen_init_cpio" "$d/list" > "$d/root/boot/install.img"
  cp "$OUT/bzImage" "$d/root/boot/kernel"; cp "$ROOT/build/grub-iso.cfg" "$d/root/boot/grub/grub.cfg"
  grub-mkrescue -o "$OUT/tinynas.iso" --compress=xz --fonts= --locales= --themes= \
    --install-modules="linux normal echo sleep reboot iso9660 fat part_msdos part_gpt search test configfile" "$d/root" -- -volid TINYNAS_SETUP 2> "$OUT/iso.log" || { cat "$OUT/iso.log"; return 1; }
  ls -l "$OUT/tinynas.iso"
}

linux() { # ตัวติดตั้งไฟล์เดียวสำหรับ Linux ที่มีอยู่แล้ว: สคริปต์ตามด้วย tar.gz ของโปรแกรมชุดเดียวกับในอิมเมจ
  local d="$OUT/linux" c f; rm -rf "$d"; mkdir -p "$d/app/bin"
  cp "$OUT/nasd" "$OUT/smartctl" "$OUT/busybox" "$d/app/bin/"; cp "$TSD" "$d/app/bin/tailscaled"
  cp "$OUT/btrfs.box" "$d/app/bin/btrfs"; ln -s btrfs "$d/app/bin/mkfs.btrfs"
  cp "$OUT/ksmbd.tools" "$d/app/bin/ksmbd.mountd"; ln -s ksmbd.mountd "$d/app/bin/ksmbd.control"
  for c in $("$OUT/busybox" --list); do [ -e "$d/app/bin/$c" ] || ln -s busybox "$d/app/bin/$c"; done
  cacerts; cp "$OUT/ca.crt" "$OUT/licenses.txt" "$ROOT"/build/linux/{tinynas.service,61-tinynas.rules,uninstall.sh} "$d/app/"
  chmod 755 "$d"/app/bin/*
  tar cf - --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 -C "$d/app" . | gzip -9n > "$d/payload"
  f="$OUT/tinynas-linux.run"
  sed "s/@VERSION@/$VERSION/g; s/@SHA@/$(sha256sum "$d/payload" | cut -c1-64)/" "$ROOT/build/linux/install.sh" > "$f.tmp"
  cat "$d/payload" >> "$f.tmp"; mv "$f.tmp" "$f"; ls -l "$f"
}

testupdates() { # ไฟล์อัปเดตสำหรับทดสอบ: ปกติ, SMB หาย, init ล้มทันที แล้วบิลด์ของจริงกลับคืน
  local kind real=$VERSION
  for kind in good nosmb panic; do
    VERSION=$real-$kind; nasd; initramfs
    case $kind in
      nosmb) sed -i '/ksmbd.mountd/d' "$OUT/initramfs.list" ;;
      panic) sed -i "s#^file /init .*#file /init $OUT/btrfs.box 0755 0 0#" "$OUT/initramfs.list" ;;
    esac
    kernel "$OUT/initramfs.list"; slot "$OUT/slot"
    tar cf "$OUT/test-$kind.update" -C "$OUT/slot" info.json kernel tailscaled.gz
  done
  # app: tailscaled ที่ขอใบรับรองจาก Pebble และ nasd ที่ยอมส่งแจ้งเตือนไปเซิร์ฟเวอร์ทดสอบ โค้ดส่วนอื่นเหมือนของจริง
  tailscale "$(bash "$ROOT/test/testca.sh" "$SRC/tailscale" "$OUT/testca")" "$OUT/tailscaled-test"
  VERSION=$real-app TSD=$OUT/tailscaled-test; nasd "-X main.pushTest=http://10.0.2.2:14444/"; initramfs; kernel "$OUT/initramfs.list"; slot "$OUT/slot"
  tar cf "$OUT/test-app.update" -C "$OUT/slot" info.json kernel tailscaled.gz
  VERSION=$real TSD=$OUT/tailscaled; nasd; image
}

licenses() { # โปรแกรม Go หนึ่งตัว: รวมใบอนุญาตของทุกโมดูลที่ถูกลิงก์เข้าไป
  local path dir ver f
  go list -deps -f '{{with .Module}}{{.Path}} {{.Version}} {{.Dir}}{{end}}' "$@" | sort -u | while read -r path ver dir; do
    [ -n "$dir" ] || { dir=$ver; ver=; }
    for f in "$dir"/LICENSE* "$dir"/LICENCE* "$dir"/COPYING* "$dir"/NOTICE*; do
      if [ -f "$f" ]; then printf '\n======== %s %s (%s)\n\n' "$path" "$ver" "$(basename "$f")"; cat "$f"; fi
    done; done
  printf '\n======== Go standard library\n\n'; cat "$(go env GOROOT)/LICENSE" 2>/dev/null || curl -fsSL https://raw.githubusercontent.com/golang/go/master/LICENSE
}

plugins() { # แพ็กเกจ .tnp ของทุกปลั๊กอิน
  local p id v d="$OUT/plugins" go="env CGO_ENABLED=0 go build -trimpath"
  rm -rf "$d"; mkdir -p "$d"
  fetch restic/restic v$RESTIC_VER restic; fetch syncthing/syncthing v$SYNCTHING_VER syncthing; fetch anacrolix/dms v$DMS_VER dms
  ( cd "$ROOT/plugins"; go vet ./... )
  for p in "$ROOT"/plugins/*/plugin.json; do
    id=$(basename "$(dirname "$p")") v=$(sed -n 's/.*"version": *"\([^"]*\)".*/\1/p' "$p" | head -1)
    mkdir -p "$d/$id/bin"; cp "$p" "$d/$id/"
    ( cd "$ROOT/plugins"; $go -ldflags "-s -w" -o "$d/$id/bin/$id" "./$id"; licenses "./$id" > "$d/$id/licenses.txt" )
    case $id in
      backup) ( cd "$SRC/restic"; $go -ldflags "-s -w -X main.version=$RESTIC_VER" -o "$d/$id/bin/restic" ./cmd/restic; licenses ./cmd/restic >> "$d/$id/licenses.txt" ) ;;
      media) ( cd "$SRC/dms"; $go -ldflags "-s -w" -o "$d/$id/bin/dms" .; licenses . >> "$d/$id/licenses.txt" ) ;;
      sync) ( cd "$SRC/syncthing"; [ -f lib/api/auto/gui.files.go ] || SOURCE_DATE_EPOCH=1798177908 go run build.go -version v$SYNCTHING_VER -no-upgrade assets # เวลาคงที่ บิลด์กี่ครั้งก็ได้ไฟล์เดิม
        $go -tags noupgrade -ldflags "-s -w -X github.com/syncthing/syncthing/lib/build.Version=v$SYNCTHING_VER" -o "$d/$id/bin/syncthing" ./cmd/syncthing
        licenses ./cmd/syncthing >> "$d/$id/licenses.txt" ) ;;
    esac
    ( cd "$d/$id"; tar cf - --owner=0 --group=0 --numeric-owner --mtime=@0 plugin.json bin licenses.txt | gzip -9n > "$d/$id-$v.tnp" )
  done; ls -l "$d"/*.tnp
}

notices() { # ใบอนุญาตของทุกโปรแกรมในอิมเมจ แจกคู่กับไฟล์ที่บิลด์แล้ว
  local f
  { cat "$ROOT/THIRD_PARTY.md"
    for f in kernel/COPYING kernel/LICENSES/preferred/GPL-2.0 ksmbd/COPYING btrfs/COPYING smart/smartmontools/COPYING busybox/LICENSE; do
      [ -f "$SRC/$f" ] || { echo "ไม่พบใบอนุญาต $f" >&2; return 1; }
      printf '\n======== %s\n\n' "$f"; cat "$SRC/$f"
    done
    firmware; for f in "$SRC"/firmware/LICEN*; do printf '\n======== linux-firmware %s\n\n' "$(basename "$f")"; cat "$f"; done
    printf '\n======== xterm.js\n\n'; gzip -dc "$ROOT/nasd/web/xterm.js.gz" | sed -n '1,/^\*\//p'
    ( cd "$ROOT/nasd"; licenses . ); ( cd "$SRC/tailscale"; licenses ./cmd/tailscaled )
  } > "$OUT/licenses.txt"
  ls -l "$OUT/licenses.txt"
}

ubuntu_sources() { # จดรุ่นของแพ็กเกจ Ubuntu ที่ถูกลิงก์เข้าไปตอนบิลด์ ซอร์สที่แนบจะได้ตรงรุ่น
  dpkg-query -W -f '${source:Package} ${source:Version}\n' libc6-dev libglib2.0-dev libnl-3-dev libblkid-dev zlib1g-dev grub-pc-bin | sort -u > "$OUT/ubuntu-sources.txt"
}
from_archive() { # คลัง ชื่อ รุ่น : โหลดซอร์สลงโฟลเดอร์ปัจจุบัน apt ตรวจลายเซ็นให้ ใช้รายการแพ็กเกจแยก จึงไม่แตะการตั้งค่า apt ของเครื่อง
  local r l; l="$OUT/apt-src/$(basename "$1")"
  local a=(-qq -o Dir::Etc::sourcelist="$l/sources.list" -o Dir::Etc::sourceparts=- -o Dir::State::lists="$l/lists" -o Dir::Cache="$l/cache" -o APT::Sandbox::User=root)
  if [ ! -e "$l/.ok" ]; then
    mkdir -p "$l/lists/partial" "$l/cache/archives/partial"
    for r in noble noble-updates noble-security; do echo "deb-src $1 $r main"; done > "$l/sources.list"
    apt-get "${a[@]}" update < /dev/null && touch "$l/.ok" || return 1
  fi
  apt-get "${a[@]}" source --download-only "$2=$3" < /dev/null
}
ubuntu_source() { # ชื่อ รุ่น : คลังหลักเก็บเฉพาะรุ่นล่าสุด ถ้าไม่มีแล้วให้ย้อนหาในคลังย้อนหลังของ Ubuntu ไม่เกินครึ่งปี
  local n
  from_archive http://archive.ubuntu.com/ubuntu "$1" "$2" 2>/dev/null && return
  echo "คลังหลักไม่มี $1 $2 แล้ว กำลังย้อนหา"
  for n in $(seq 1 3 181); do
    from_archive "https://snapshot.ubuntu.com/ubuntu/$(date -u -d "$n days ago" +%Y%m%d)T000000Z" "$1" "$2" 2>/dev/null && return
  done
  echo "หาซอร์ส $1 $2 ไม่ได้ จึงไม่สร้างไฟล์ ให้ลองใหม่ หรือบิลด์ไฟล์ที่แจกใหม่" >&2; return 1
}
sources() { # ซอร์สของโปรแกรมแบบ GPL/LGPL/MPL ที่อยู่ในไฟล์ที่แจก ต้องมีให้โหลดคู่กัน  FROM = โฟลเดอร์ซอร์สของรุ่นที่แจก ถ้าไม่ใช่ชุดนี้
  local r v from="${FROM:-$ROOT}" d="$OUT/sources"; rm -rf "$d" "$OUT/apt-src"; mkdir -p "$d/upstream" "$d/ubuntu"
  v=$(grep -E '^(KERNEL|RESTIC)_VER=[A-Za-z0-9_.= -]+$' "$from/build/build.sh") && [ "$(wc -l <<< "$v")" = 2 ] || { echo "อ่านรุ่นของโปรแกรมจาก $from ไม่ได้" >&2; exit 1; }
  eval "$v" # ใช้รุ่นตามที่รุ่นที่แจกใช้ ไม่ใช่ตามไฟล์นี้
  for r in gregkh/linux@$KERNEL_VER cifsd-team/ksmbd-tools@$KSMBD_VER kdave/btrfs-progs@$BTRFS_VER smartmontools/smartmontools@$SMART_VER mirror/busybox@$BUSYBOX_VER syncthing/syncthing@v$SYNCTHING_VER; do
    curl -fsSL --retry 3 "https://codeload.github.com/${r%@*}/tar.gz/refs/tags/${r#*@}" -o "$d/upstream/$(basename "${r%@*}")-${r#*@}.tar.gz"
  done
  [ -f "$OUT/ubuntu-sources.txt" ] || ubuntu_sources
  cp "$OUT/ubuntu-sources.txt" "$d/ubuntu/"
  cd "$d/ubuntu"
  while read -r r v; do ubuntu_source "$r" "$v" || exit 1; done < ubuntu-sources.txt
  cd "$ROOT"
  cp -r "$from/build" "$d/build"
  tar cf "$OUT/tinynas-$VERSION-gpl-sources.tar" --owner=0 --group=0 -C "$d" .
  ls -l "$OUT/tinynas-$VERSION-gpl-sources.tar"
}

dist() { # รวมไฟล์ที่แจกไว้ใน dist/v<รุ่น>/ จากของที่บิลด์แล้ว
  local d="$ROOT/dist/v$VERSION"; rm -rf "$d"; mkdir -p "$d"
  gzip -9nc "$OUT/tinynas.img" > "$d/tinynas-$VERSION.img.gz"
  cp "$OUT/tinynas.update" "$d/tinynas-$VERSION.update"
  bash "$ROOT/build/mkvmware.sh" "$OUT/tinynas.img" "$d/tinynas-$VERSION-vmware.zip"
  cp "$OUT/tinynas-linux.run" "$d/tinynas-$VERSION-linux.run"
  cp "$OUT"/plugins/*.tnp "$d/"; cp "$OUT/licenses.txt" "$d/licenses.txt"
  ubuntu_sources; cp "$OUT/ubuntu-sources.txt" "$d/"
  ( cd "$d"; sha256sum -- * > SHA256SUMS; ls -l )
}

case ${1:-all} in
  busybox) busybox ;; kernel) kernel ;; kconfig) kconfig ;; tools) tools ;; tailscale) tailscale ;; nasd) nasd ;; image) image ;; testupdates) testupdates ;; iso) iso ;; linux) linux ;; plugins) plugins ;; sources) sources ;; notices) notices ;; dist) dist ;;
  all) tools; tailscale; nasd; image; iso; plugins; notices; linux; dist ;;
esac
