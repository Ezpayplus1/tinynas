#!/bin/bash
# Builds all of TinyNAS:  bash build/build.sh [kernel|tools|tailscale|extras|nasd|image|iso|linux|plugins|notices|sources|dist|all]
# Sources are in $SRC (kernel, ksmbd, btrfs), results in $OUT
set -euo pipefail
umask 022 # file modes in the packages are the same wherever they are built
ROOT=$(cd "$(dirname "$0")/.." && pwd)
SRC=${SRC:-$ROOT/.cache/src}
OUT=${OUT:-$ROOT/.cache/out}
JOBS=${JOBS:-$(nproc)}
KERNEL_VER=v6.18.71 KSMBD_VER=3.5.7 BTRFS_VER=v7.3 TS_VER=1.106.8 SMART_VER=RELEASE_7_5 BUSYBOX_VER=1_36_1 FW_VER=20261124
WPA_VER=2.11 WPA_SHA=9f1109e2aef8e591004bec8e9d8dd363be61c2edaf99f4cc14e35b74316d5a45
RESTIC_VER=0.20.0 SYNCTHING_VER=2.2.0 DMS_VER=1.9.1
MOBY_VER=29.10.2 CONTAINERD_VER=2.4.4 RUNC_VER=1.6.1 COMPOSE_VER=5.8.1 TINI_VER=0.19.0
SAMBA_VER=4.25.4
VERSION=${VERSION:-0.16.1}
SIGN_KEY=${SIGN_KEY:-} # the publisher's private key file (build/sign.go). Without it everything still builds, but the files have no signature
RELEASE_PUB=${RELEASE_PUB:-$ROOT/build/release.pub}
TS_FEATURES=osrouter,nattraversal,udptransport,portmapper,gro,bakedroots,health,dnsresolvecache,unixsocketidentity,acme,serve,peerapiserver
TSD=$OUT/tailscaled # the tailscaled to put in the slot
export KBUILD_BUILD_USER=tinynas KBUILD_BUILD_HOST=tinynas # keeps the name of the build machine out of the kernel
export GOFLAGS=-buildvcs=false # no git data in the programs, so building from a zip or from git gives the same files
mkdir -p "$SRC" "$OUT"

fetch() { # repo tag dir
  [ -e "$SRC/$3/.ok" ] && return
  rm -rf "${SRC:?}/$3"; mkdir -p "$SRC/$3"
  curl -fsSL --retry 3 "https://codeload.github.com/$1/tar.gz/refs/tags/$2" | tar xz -C "$SRC/$3" --strip-components=1
  touch "$SRC/$3/.ok"
}

patch_once() { # dir patch  keeps a copy of the applied patch to compare. If the patch in the project changed, the cached source can't be used
  local m="$SRC/$1/.patched-$2" p="$ROOT/build/patches/$2"
  if [ ! -e "$m" ]; then patch -d "$SRC/$1" -p1 < "$p"; cp "$p" "$m"
  elif ! cmp -s "$m" "$p"; then echo "patch $2 changed, delete $SRC/$1 and build again" >&2; exit 1; fi
}

check_config() { # wanted .config : every wanted value must really be set, because Kconfig drops them silently
  local bad=0 l
  while read -r l; do
    case $l in
      CONFIG_*=n) grep -q "^${l%=n}=" "$2" && { echo "still on: $l"; bad=1; } ;;
      CONFIG_*) grep -qxF "$l" "$2" || { echo "not set: $l"; bad=1; } ;;
    esac
  done < "$1"
  return $bad
}

signer() { ( cd "$ROOT"; go run build/sign.go "$@" ); }

kconfig() {
  fetch gregkh/linux $KERNEL_VER kernel; patch_once kernel linux-ksmbd-peer-addr.patch; patch_once kernel linux-ksmbd-quota.patch
  mkdir -p "$OUT/kbuild"
  { cat "$ROOT/build/kernel.fragment"; [ -z "${1:-}" ] || echo "CONFIG_INITRAMFS_SOURCE=\"$1\""; } > "$OUT/kfrag"
  make -s -C "$SRC/kernel" O="$OUT/kbuild" KCONFIG_ALLCONFIG="$OUT/kfrag" allnoconfig
  check_config "$OUT/kfrag" "$OUT/kbuild/.config"
}

firmware() { # LAN card firmware from gitlab.com/kernel-firmware/linux-firmware, kept in the project because GitLab limits downloads
  [ -e "$SRC/firmware/.ok" ] && return
  mkdir -p "$SRC/firmware"; tar xzf "$ROOT/build/firmware-$FW_VER.tar.gz" -C "$SRC/firmware" --strip-components=1; touch "$SRC/firmware/.ok"
}

check_firmware() { # every file the drivers in the kernel ask for must be in the initramfs
  local f bad=0
  while read -r f; do
    grep -q "^file /lib/firmware/$f " "$OUT/initramfs.list" || { echo "missing firmware: $f"; bad=1; }
  done < <(tr '\0' '\n' < "$OUT/kbuild/modules.builtin.modinfo" | sed -n 's/^[^=]*\.firmware=//p' | sort -u)
  return $bad
}

kernel() { kconfig "${1:-}"; make -s -C "$SRC/kernel" O="$OUT/kbuild" -j"$JOBS" bzImage modules; cp "$OUT/kbuild/arch/x86/boot/bzImage" "$OUT/bzImage"; }

wpa() { # connects to Wi-Fi. The source comes from Ubuntu's archive because its developers don't publish on GitHub
  if [ ! -e "$SRC/wpa/.ok" ]; then
    rm -rf "${SRC:?}/wpa"; mkdir -p "$SRC/wpa"
    curl -fsSL --retry 3 "http://archive.ubuntu.com/ubuntu/pool/main/w/wpa/wpa_$WPA_VER.orig.tar.xz" -o "$SRC/wpa.tar.xz"
    echo "$WPA_SHA  $SRC/wpa.tar.xz" | sha256sum -c --quiet
    tar xJf "$SRC/wpa.tar.xz" -C "$SRC/wpa" --strip-components=1; touch "$SRC/wpa/.ok"
  fi
  local p; for p in wpa_supplicant ${WPA_MORE:-}; do
    ( cd "$SRC/wpa/$p"; cp "$ROOT/build/$p.config" .config
      make -s -j"$JOBS" EXTRA_CFLAGS="-Os -ffunction-sections -fdata-sections" LDFLAGS="-static -Wl,--gc-sections" "$p" > "$OUT/$p.log" 2>&1 || { tail "$OUT/$p.log"; exit 1; }
      strip -o "$OUT/$p" "$p" ); done
}

wififw() { # Wi-Fi firmware, fetched once as a whole with git, because GitLab limits file-by-file downloads. Every file must match the hash in the project
  local d="$SRC/wififw" l="$ROOT/build/wifi-firmware.sha256"
  if ! cmp -s "$l" "$d.ok"; then
    rm -rf "${SRC:?}/wififw" "$d.ok"
    git clone -q --depth 1 --filter=blob:none --no-checkout --branch "$FW_VER" https://gitlab.com/kernel-firmware/linux-firmware.git "$d"
    { cut -c67- "$l"; echo WHENCE; echo 'LICENSES/*'; } | sed 's#^#/#' | git -C "$d" sparse-checkout set --no-cone --stdin
    git -C "$d" -c gc.auto=0 checkout -q; ( cd "$d"; sha256sum -c --quiet "$l" ); cp "$l" "$d.ok"
  fi
}

extras() { # things nasd unpacks from the USB drive when needed (nasd/extras.go), sorted so similar files are next to each other and compress much better
  local d="$OUT/extras" f; rm -rf "$d"; mkdir -p "$d/bin" "$d/mod" "$d/fw"
  wpa; wififw
  for f in wpa_supplicant ${WPA_MORE:-}; do cp "$OUT/$f" "$d/bin/"; done
  # use the list of the last build, the folder may still have modules that aren't used any more
  sed 's/\.o$/.ko/' "$OUT/kbuild/modules.order" | while read -r f; do strip --strip-debug -o "$d/mod/$(basename "$f" | tr - _)" "$OUT/kbuild/$f"; done
  cp "$ROOT"/build/regdb/regulatory.db* "$d/fw/"
  cut -c67- "$ROOT/build/wifi-firmware.sha256" | while read -r f; do mkdir -p "$d/fw/$(dirname "$f")"; cp "$SRC/wififw/$f" "$d/fw/$f"; done
  [ -n "${WPA_MORE:-}" ] || rm "$d/mod/mac80211_hwsim.ko" # a simulated Wi-Fi card, only for tests
  python3 "$ROOT/build/modindex.py" "$d/mod" "$d/fw" "$SRC/wififw/WHENCE" "$d/index.json"
  ( cd "$d"; { echo index.json; ls -d bin/* mod/*; find fw -type f | sort; } > "$OUT/extras.list"
    tar cf - --owner=0 --group=0 --numeric-owner --mtime=@0 --no-recursion -T "$OUT/extras.list" | xz -9e -T1 --lzma2=dict=8MiB > "$OUT/extras.tar.xz" )
  ls -l "$OUT/extras.tar.xz"
}

busybox() { # the shell of the terminal in the admin page
  fetch mirror/busybox $BUSYBOX_VER busybox; patch_once busybox busybox-keep-line-on-resize.patch
  ( cd "$SRC/busybox"; make -s allnoconfig >/dev/null 2>&1
    # sub-options only appear after their parent is on, so repeat until all are set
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

tailscale() { # [overlay result]  leaves out unused features, including log upload, and compresses it for the USB drive
  local out=${2:-$OUT/tailscaled}
  fetch tailscale/tailscale v$TS_VER tailscale
  ( cd "$SRC/tailscale"
    CGO_ENABLED=0 go build -trimpath ${1:+-overlay "$1"} -tags "$(go run ./cmd/featuretags --min --add=$TS_FEATURES)" \
      -ldflags "-s -w -X tailscale.com/version.longStamp=$TS_VER-tinynas -X tailscale.com/version.shortStamp=$TS_VER" \
      -o "$out" ./cmd/tailscaled )
  gzip -9nc "$out" > "$out.gz"
}

nasd() { # [ldflags]  builds in the hash of tailscaled, so a damaged or swapped file on the USB drive never runs
  local sha x; sha=$(sha256sum "$TSD" | cut -c1-64) x=$(sha256sum "$OUT/extras.tar.xz" | cut -c1-64)
  ( cd "$ROOT/nasd"; go vet ./...; CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.tailscaledSHA=$sha -X main.extrasSHA=$x -X main.version=$VERSION -X main.releaseKey=$(head -1 "$RELEASE_PUB") ${1:-}" -o "$OUT/nasd" . )
}

cacerts() { # only Mozilla's set. Never use /etc/ssl/certs of the build machine, it may contain a company's or a proxy's CA
  cat /usr/share/ca-certificates/mozilla/*.crt > "$OUT/ca.crt"
}

initramfs() { # a file list for gen_init_cpio, no root needed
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
  # commands for the terminal. Those that already have a real program aren't replaced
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

slot() { # the files of one slot on the USB drive, for both images and updates
  rm -rf "$1"; mkdir -p "$1"
  cp "$OUT/bzImage" "$1/kernel"
  python3 - "$TSD.gz" "$OUT/extras.tar.xz" > "$1/tailscaled.gz" <<'P'
import struct, sys
a, b = (open(p, "rb").read() for p in sys.argv[1:])
sys.stdout.buffer.write(a + b + struct.pack("<Q", len(a)) + b"TNASXTR1")
P
  local k t; k=$(sha256sum "$1/kernel" | cut -c1-64) t=$(sha256sum "$1/tailscaled.gz" | cut -c1-64)
  printf '{"name":"tinynas","arch":"amd64","version":"%s","files":{"kernel":"%s","tailscaled.gz":"%s"}}\n' "$VERSION" "$k" "$t" > "$1/info.json"
  [ -z "$SIGN_KEY" ] || signer update "$SIGN_KEY" "$1/info.json"
}

iso() { # the installer: the same kernel as the image + an initrd that holds the whole image. Everything is in memory after booting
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

linux() { # [file name]  a single-file installer for an existing Linux: a script followed by a tar.gz of the same programs as in the image
  local d="$OUT/linux" c f; rm -rf "$d"; mkdir -p "$d/app/bin"
  cp "$OUT/nasd" "$OUT/smartctl" "$OUT/busybox" "$d/app/bin/"; cp "$TSD" "$d/app/bin/tailscaled"
  cp "$OUT/btrfs.box" "$d/app/bin/btrfs"; ln -s btrfs "$d/app/bin/mkfs.btrfs"
  cp "$OUT/ksmbd.tools" "$d/app/bin/ksmbd.mountd"; ln -s ksmbd.mountd "$d/app/bin/ksmbd.control"
  for c in $("$OUT/busybox" --list); do [ -e "$d/app/bin/$c" ] || ln -s busybox "$d/app/bin/$c"; done
  cacerts; cp "$OUT/ca.crt" "$OUT/licenses.txt" "$ROOT"/build/linux/{tinynas.service,61-tinynas.rules,uninstall.sh,guard.sh} "$d/app/"
  printf '{"name":"tinynas-linux","arch":"amd64","version":"%s"}\n' "$VERSION" > "$d/app/info.json"
  chmod 755 "$d"/app/bin/*
  tar cf - --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 -C "$d/app" . | gzip -9n > "$d/payload"
  f="$OUT/${1:-tinynas-linux.run}"; local sha sig='/@SIG@/d'; sha=$(sha256sum "$d/payload" | cut -c1-64)
  [ -z "$SIGN_KEY" ] || sig="s#@SIG@#$(signer run "$SIGN_KEY" "$VERSION" "$sha")#"
  sed "s/@VERSION@/$VERSION/g; s/@SHA@/$sha/; $sig" "$ROOT/build/linux/install.sh" > "$f.tmp"
  cat "$d/payload" >> "$f.tmp"; mv "$f.tmp" "$f"; ls -l "$f"
}

testupdates() { # update files for tests: normal, SMB missing, init dies at once. Then the real ones are built again
  local kind real=$VERSION x="-X main.pushTest=http://10.0.2.2:14444/ -X main.funnelTest=10.0.2.2:14443 -X main.releaseBase=http://10.0.2.2:14480/"
  for kind in good nosmb panic; do
    VERSION=$real-$kind; nasd; initramfs
    case $kind in
      nosmb) sed -i '/ksmbd.mountd/d' "$OUT/initramfs.list" ;;
      panic) sed -i "s#^file /init .*#file /init $OUT/btrfs.box 0755 0 0#" "$OUT/initramfs.list" ;;
    esac
    kernel "$OUT/initramfs.list"; slot "$OUT/slot"
    tar cf "$OUT/test-$kind.update" -C "$OUT/slot" info.json kernel tailscaled.gz
    [ $kind != good ] || linux test-good.run
  done
  # app: a tailscaled that gets certificates from Pebble, and a nasd that may send notifications to the test server. The rest is the real code
  tailscale "$(bash "$ROOT/test/testca.sh" "$SRC/tailscale" "$OUT/testca")" "$OUT/tailscaled-test"
  # app gets new versions from the test server, signed with a test key. It has no signature itself. next is the new version that server offers
  rm -f "$OUT/testsign.key"; signer key "$OUT/testsign.key" > "$OUT/testsign.pub"
  for kind in app next; do
    ( TSD=$OUT/tailscaled-test RELEASE_PUB=$OUT/testsign.pub VERSION=$real-app SIGN_KEY=
      [ $kind = app ] || VERSION=99.0.0 SIGN_KEY=$OUT/testsign.key
      nasd "$x"; initramfs; kernel "$OUT/initramfs.list"; slot "$OUT/slot"
      tar cf "$OUT/test-$kind.update" -C "$OUT/slot" info.json kernel tailscaled.gz; linux test-$kind.run )
  done
  VERSION=$real; nasd; image; linux
}

testwifi() { # an image with a simulated Wi-Fi network inside, for the wifi suite. Afterwards the real one is put back
  local d="$OUT/extras" k="$OUT/keep" m real=$VERSION f="extras extras.tar.xz extras.list nasd slot bzImage initramfs.list"
  rm -rf "$k"; mkdir -p "$k"; ( cd "$OUT"; cp -a $f "$k/" )
  VERSION=$real-wifi; WPA_MORE=hostapd extras
  ( cd "$ROOT/nasd"; CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$OUT/wifitest" ../test/wifitest/main.go )
  nasd "-X main.testInit=/bin/wifitest"; initramfs
  { echo "file /bin/wifitest $OUT/wifitest 0755 0 0"; echo "file /bin/hostapd $OUT/hostapd 0755 0 0"; echo "dir /wifitest 0755 0 0"; echo "dir /wifitest/mod 0755 0 0"
    echo "file /wifitest/hostapd.conf $ROOT/test/wifitest/hostapd.conf 0644 0 0"; echo "file /wifitest/index.json $d/index.json 0644 0 0"
    for m in "$d"/mod/*.ko; do echo "file /wifitest/mod/$(basename "$m") $m 0644 0 0"; done; } >> "$OUT/initramfs.list"
  kernel "$OUT/initramfs.list"; slot "$OUT/slot"; bash "$ROOT/build/mkimage.sh" "$OUT/slot" "$OUT/test-wifi.img"
  ( cd "$OUT"; rm -rf $f; mv "$k"/* .; rmdir "$k" )
}

licenses() { # one Go program: collects the licenses of every module linked into it
  local path dir ver f
  go list -deps -f '{{with .Module}}{{.Path}} {{.Version}} {{.Dir}}{{end}}' "$@" | sort -u | while read -r path ver dir; do
    if [ -d "vendor/$path" ]; then dir=vendor/$path; elif [ -z "$dir" ]; then dir=$ver ver=; fi
    for f in "$dir"/LICENSE* "$dir"/LICENCE* "$dir"/COPYING* "$dir"/NOTICE*; do
      if [ -f "$f" ]; then printf '\n======== %s %s (%s)\n\n' "$path" "$ver" "$(basename "$f")"; cat "$f"; fi
    done; done
  printf '\n======== Go standard library\n\n'; cat "$(go env GOROOT)/LICENSE" 2>/dev/null || curl -fsSL https://raw.githubusercontent.com/golang/go/master/LICENSE
}

docker() { # the programs of the Docker plugin, all built from source and static, without extra plugins TinyNAS doesn't use
  local d="$OUT/docker" t="netgo osusergo static_build" go="go build -trimpath" stamp="$MOBY_VER $CONTAINERD_VER $RUNC_VER $COMPOSE_VER $TINI_VER $(go version)"
  if [ "$(cat "$d/.ok" 2>/dev/null)" = "$stamp" ]; then return; fi
  rm -rf "$d"; mkdir -p "$d/bin"
  fetch moby/moby docker-v$MOBY_VER moby; fetch containerd/containerd v$CONTAINERD_VER containerd; fetch opencontainers/runc v$RUNC_VER runc; fetch docker/compose v$COMPOSE_VER compose; fetch krallin/tini v$TINI_VER tini
  ( export CGO_ENABLED=0; cd "$SRC/moby"
    $go -tags "$t" -ldflags "-s -w -X github.com/moby/moby/v2/dockerversion.Version=$MOBY_VER" -o "$d/bin/dockerd" ./cmd/dockerd
    $go -ldflags "-s -w" -o "$d/bin/docker-proxy" ./cmd/docker-proxy; licenses ./cmd/dockerd ./cmd/docker-proxy > "$d/licenses.txt"
    cd "$SRC/containerd"
    $go -tags "$t no_btrfs no_devmapper no_zfs no_cri" -ldflags "-s -w -X github.com/containerd/containerd/v2/version.Version=$CONTAINERD_VER" -o "$d/bin/containerd" ./cmd/containerd
    $go -tags "$t" -ldflags "-s -w" -o "$d/bin/containerd-shim-runc-v2" ./cmd/containerd-shim-runc-v2; licenses ./cmd/containerd ./cmd/containerd-shim-runc-v2 >> "$d/licenses.txt"
    cd "$SRC/compose"
    $go -ldflags "-s -w -X github.com/docker/compose/v5/internal.Version=$COMPOSE_VER" -o "$d/bin/docker-compose" ./cmd; licenses ./cmd >> "$d/licenses.txt"
    cd "$SRC/runc"
    CGO_ENABLED=1 $go -tags "seccomp netgo osusergo urfave_cli_no_template godbus_no_tcp" -ldflags "-s -w -linkmode external -extldflags -static" -o "$d/bin/runc" .; licenses . >> "$d/licenses.txt" )
  printf '#define TINI_VERSION "%s"\n#define TINI_GIT ""\n' "$TINI_VER" > "$d/tiniConfig.h"
  gcc -Os -static -s -D_FORTIFY_SOURCE=2 -DHAS_SUBREAPER=1 -I "$d" "$SRC/tini/src/tini.c" -o "$d/bin/docker-init"
  { printf '\n======== tini\n\n'; cat "$SRC/tini/LICENSE"; printf '\n======== libseccomp (linked into runc)\n\n'; cat /usr/share/doc/libseccomp-dev/copyright /usr/share/common-licenses/LGPL-2.1; } >> "$d/licenses.txt"
  echo "$stamp" > "$d/.ok"
}

samba() { # smbd for the Time Machine plugin with the libraries it really uses, all in /app because the sandbox has no system libraries
  local d="$OUT/samba" b="$SRC/samba/bin/default" l f n p stamp; stamp="$SAMBA_VER $(sha256sum < "$ROOT/build/patches/samba-rpcd.patch") $(dpkg-query -W -f '${Version} ' libc6-dev libgnutls28-dev)"
  if [ "$(cat "$d/.ok" 2>/dev/null)" = "$stamp" ]; then return; fi
  fetch samba-team/samba samba-$SAMBA_VER samba; patch_once samba samba-rpcd.patch
  rm -rf "$d"; mkdir -p "$d/bin" "$d/lib" "$d/libexec/samba"
  ( cd "$SRC/samba"; export PYTHONHASHSEED=1 WAF_MAKE=1
    ./configure --prefix=/app --without-ad-dc --without-ads --without-ldap --without-pam --without-libarchive --without-winbind \
      --disable-cups --disable-iprint --disable-avahi --disable-spotlight --without-json --disable-python --without-utmp --without-quotas --without-systemd \
      --without-gettext --without-ldb-lmdb --without-lttng --without-gpgme --without-acl-support --without-regedit --disable-fault-handling \
      --bundled-libraries=ALL --with-static-modules=vfs_fruit,vfs_catia,vfs_streams_xattr '--with-shared-modules=!vfs_snapper'
    n=smbd/smbd,samba-dcerpcd,rpcd_classic; ./buildtools/bin/waf build -j"$JOBS" --targets=$n # "install" can't be called directly, tools used during the build wouldn't be where it looks for them
    ./buildtools/bin/waf install -j"$JOBS" --targets=$n --destdir="$OUT/samba-root" ) > "$OUT/samba.log" 2>&1 || { tail -30 "$OUT/samba.log"; return 1; }
  cp "$b/source3/smbd/smbd.inst" "$d/bin/smbd"
  for f in samba-dcerpcd rpcd_classic; do cp "$b/source3/rpc_server/$f.inst" "$d/libexec/samba/$f"; done
  l=$(find "$OUT/samba-root" "$b" -name '*.so*' -printf '%h\n' | sort -u | paste -sd:)
  for f in "$d"/bin/* "$d"/libexec/samba/*; do LD_LIBRARY_PATH=$l ldd "$f"; done > "$OUT/samba.ldd"
  ! grep "not found" "$OUT/samba.ldd"
  awk '/=> \//{print $1, $3}' "$OUT/samba.ldd" | sort -u | while read -r n p; do cp -L "$p" "$d/lib/$n"; done
  cp -L /lib64/ld-linux-x86-64.so.2 "$d/lib/"; chmod 755 "$d"/lib/*; strip "$d"/bin/* "$d"/libexec/samba/* "$d"/lib/*
  for f in "$d"/bin/* "$d"/libexec/samba/*; do patchelf --set-interpreter /app/lib/ld-linux-x86-64.so.2 --set-rpath /app/lib "$f"; done
  for f in "$d"/lib/*; do case $f in */ld-linux*|*/libc.so*) ;; *) patchelf --set-rpath /app/lib "$f" ;; esac; done
  { for f in COPYING lib/talloc/LICENSE lib/tdb/LICENSE lib/tevent/LICENSE lib/ldb/LICENSE third_party/popt/COPYING third_party/heimdal/LICENSE; do printf '\n======== samba %s\n\n' "$f"; cat "$SRC/samba/$f"; done
    for f in libc6 libcrypt1 libffi8 libgmp10 libgnutls30t64 libidn2-0 libnettle8t64 libp11-kit0 libtasn1-6 libunistring5 zlib1g; do printf '\n======== %s (Ubuntu)\n\n' "$f"; cat "/usr/share/doc/$f/copyright"; done
    printf '\n======== LGPL-2.1\n\n'; cat /usr/share/common-licenses/LGPL-2.1; printf '\n======== LGPL-3\n\n'; cat /usr/share/common-licenses/LGPL-3; } > "$d/licenses.txt"
  echo "$stamp" > "$d/.ok"
}

plugins() { # .tnp packages of all plugins
  local p id v n d="$OUT/plugins" go="env CGO_ENABLED=0 go build -trimpath"
  rm -rf "$d"; mkdir -p "$d"
  fetch restic/restic v$RESTIC_VER restic; fetch syncthing/syncthing v$SYNCTHING_VER syncthing; fetch anacrolix/dms v$DMS_VER dms
  ( cd "$ROOT/plugins"; go vet ./... )
  for p in "$ROOT"/plugins/*/plugin.json; do
    id=$(basename "$(dirname "$p")") v=$(sed -n 's/.*"version": *"\([^"]*\)".*/\1/p' "$p" | head -1)
    mkdir -p "$d/$id/bin"; cp "$p" "$d/$id/"
    ( cd "$ROOT/plugins"; $go -ldflags "-s -w" -o "$d/$id/bin/$id" "./$id"; licenses "./$id" > "$d/$id/licenses.txt" )
    case $id in
      backup) ( cd "$SRC/restic"; $go -ldflags "-s -w -X main.version=$RESTIC_VER" -o "$d/$id/bin/restic" ./cmd/restic; licenses ./cmd/restic >> "$d/$id/licenses.txt" ) ;;
      docker) docker; cp "$OUT"/docker/bin/* "$d/$id/bin/"; cat "$OUT/docker/licenses.txt" >> "$d/$id/licenses.txt" ;;
      media) ( cd "$SRC/dms"; $go -ldflags "-s -w" -o "$d/$id/bin/dms" .; licenses . >> "$d/$id/licenses.txt" ) ;;
      sync) ( cd "$SRC/syncthing"; [ -f lib/api/auto/gui.files.go ] || SOURCE_DATE_EPOCH=1798177908 go run build.go -version v$SYNCTHING_VER -no-upgrade assets # a fixed time, so every build gives the same file
        $go -tags noupgrade -ldflags "-s -w -X github.com/syncthing/syncthing/lib/build.Version=v$SYNCTHING_VER" -o "$d/$id/bin/syncthing" ./cmd/syncthing
        licenses ./cmd/syncthing >> "$d/$id/licenses.txt" ) ;;
      timemachine) samba; cp -r "$OUT/samba/bin" "$OUT/samba/lib" "$OUT/samba/libexec" "$d/$id/"; cat "$OUT/samba/licenses.txt" >> "$d/$id/licenses.txt" ;;
    esac
    ( cd "$d/$id"; n="lib libexec"; [ -d lib ] || n=
      tar cf - --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 plugin.json bin $n licenses.txt | gzip -9n > "$d/$id-$v.tnp" )
  done; ls -l "$d"/*.tnp
}

notices() { # licenses of every program in the image, published with the built files
  local f
  { cat "$ROOT/THIRD_PARTY.md"
    for f in kernel/COPYING kernel/LICENSES/preferred/GPL-2.0 ksmbd/COPYING btrfs/COPYING smart/smartmontools/COPYING busybox/LICENSE; do
      [ -f "$SRC/$f" ] || { echo "license not found: $f" >&2; return 1; }
      printf '\n======== %s\n\n' "$f"; cat "$SRC/$f"
    done
    firmware; for f in "$SRC"/firmware/LICEN*; do printf '\n======== linux-firmware %s\n\n' "$(basename "$f")"; cat "$f"; done
    wififw; for f in "$SRC"/wififw/LICENSES/*; do printf '\n======== linux-firmware %s\n\n' "$(basename "$f")"; cat "$f"; done
    printf '\n======== wireless-regdb\n\n'; cat "$ROOT/build/regdb/LICENSE"; printf '\n======== wpa_supplicant\n\n'; cat "$SRC/wpa/COPYING"
    printf '\n======== OpenSSL\n\n'; cat /usr/share/doc/libssl-dev/copyright /usr/share/common-licenses/Apache-2.0
    printf '\n======== xterm.js\n\n'; gzip -dc "$ROOT/nasd/web/xterm.js.gz" | sed -n '1,/^\*\//p'
    ( cd "$ROOT/nasd"; licenses . ); ( cd "$SRC/tailscale"; licenses ./cmd/tailscaled )
  } > "$OUT/licenses.txt"
  ls -l "$OUT/licenses.txt"
}

ubuntu_sources() { # notes the versions of the Ubuntu packages linked in at build time, so the attached sources match
  dpkg-query -W -f '${source:Package} ${source:Version}\n' libc6-dev libseccomp-dev libssl-dev libglib2.0-dev libnl-3-dev libblkid-dev zlib1g-dev grub-pc-bin \
    libcrypt1 libffi8 libgmp10 libgnutls30t64 libidn2-0 libnettle8t64 libp11-kit0 libtasn1-6 libunistring5 | sort -u > "$OUT/ubuntu-sources.txt"
}
from_archive() { # archive name version : downloads a source into the current folder. apt checks the signature. It uses its own package lists, so the machine's apt settings aren't touched
  local r l; l="$OUT/apt-src/$(basename "$1")"
  local a=(-qq -o Dir::Etc::sourcelist="$l/sources.list" -o Dir::Etc::sourceparts=- -o Dir::State::lists="$l/lists" -o Dir::Cache="$l/cache" -o APT::Sandbox::User=root)
  if [ ! -e "$l/.ok" ]; then
    mkdir -p "$l/lists/partial" "$l/cache/archives/partial"
    for r in noble noble-updates noble-security; do echo "deb-src $1 $r main"; done > "$l/sources.list"
    apt-get "${a[@]}" update < /dev/null && touch "$l/.ok" || return 1
  fi
  apt-get "${a[@]}" source --download-only "$2=$3" < /dev/null
}
ubuntu_source() { # name version : the main archive only keeps the latest. If it is gone, look back in Ubuntu's snapshots for up to half a year
  local n
  from_archive http://archive.ubuntu.com/ubuntu "$1" "$2" 2>/dev/null && return
  echo "$1 $2 is no longer in the main archive, looking back"
  for n in $(seq 1 3 181); do
    from_archive "https://snapshot.ubuntu.com/ubuntu/$(date -u -d "$n days ago" +%Y%m%d)T000000Z" "$1" "$2" 2>/dev/null && return
  done
  echo "can't find the source of $1 $2, so no file was made. Try again, or build the published files again" >&2; return 1
}
sources() { # sources of the GPL/LGPL/MPL programs in the published files, which must be offered with them.  FROM = source folder of the published version, if it isn't this one
  local r v from="${FROM:-$ROOT}" d="$OUT/sources"; rm -rf "$d" "$OUT/apt-src"; mkdir -p "$d/upstream" "$d/ubuntu"
  v=$(grep -E '^(KERNEL|RESTIC|SAMBA)_VER=[A-Za-z0-9_.= -]+$' "$from/build/build.sh") && [ "$(wc -l <<< "$v")" -ge 2 ] || { echo "can't read the program versions from $from" >&2; exit 1; }
  SAMBA_VER= # not in versions before 0.13.0
  eval "$v" # use the versions of the published release, not those of this file
  for r in gregkh/linux@$KERNEL_VER cifsd-team/ksmbd-tools@$KSMBD_VER kdave/btrfs-progs@$BTRFS_VER smartmontools/smartmontools@$SMART_VER mirror/busybox@$BUSYBOX_VER syncthing/syncthing@v$SYNCTHING_VER ${SAMBA_VER:+samba-team/samba@samba-$SAMBA_VER}; do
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

dist() { # collects the files to publish in dist/v<version>/ from what is already built
  local d="$ROOT/dist/v$VERSION"; rm -rf "$d"; mkdir -p "$d"
  gzip -9nc "$OUT/tinynas.img" > "$d/tinynas-$VERSION.img.gz"
  cp "$OUT/tinynas.update" "$d/tinynas-$VERSION.update"
  bash "$ROOT/build/mkvmware.sh" "$OUT/tinynas.img" "$d/tinynas-$VERSION-vmware.zip"
  cp "$OUT/tinynas-linux.run" "$d/tinynas-$VERSION-linux.run"
  cp "$OUT/tinynas.iso" "$d/tinynas-$VERSION.iso"
  cp "$OUT"/plugins/*.tnp "$d/"; cp "$OUT/licenses.txt" "$d/licenses.txt"
  ubuntu_sources; cp "$OUT/ubuntu-sources.txt" "$d/"
  [ -z "$SIGN_KEY" ] || signer catalog "$SIGN_KEY" "$d" "$VERSION"
  ( cd "$d"; sha256sum -- * > SHA256SUMS; ls -l )
}

case ${1:-all} in
  busybox) busybox ;; kernel) kernel ;; kconfig) kconfig ;; tools) tools ;; tailscale) tailscale ;; extras) extras ;; nasd) nasd ;; image) image ;; testupdates) testupdates ;; testwifi) testwifi ;; iso) iso ;; linux) linux ;; plugins) plugins ;; sources) sources ;; notices) notices ;; dist) dist ;;
  all) tools; tailscale; kernel; extras; nasd; image; iso; plugins; notices; linux; dist ;;
esac
