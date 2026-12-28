#!/bin/bash
# Prepares Ubuntu for the linux* suites:  bash test/ubuntu.sh [noble|resolute|busy|docker ...]
# noble, resolute = plain Ubuntu   busy = noble that already has Samba, nginx, LVM, ufw and nftables   docker = noble with Ubuntu's Docker
set -euo pipefail
D=${TINYNAS_UBUNTU:-$(cd "$(dirname "$0")/.." && pwd)/.cache/ubuntu}; mkdir -p "$D/seed"; cd "$D"
[ -f id ] || ssh-keygen -q -t ed25519 -N '' -C test -f id

image() { # name version
  local f=ubuntu-$2-minimal-cloudimg-amd64.img u=https://cloud-images.ubuntu.com/minimal/releases/$1/release
  [ -f "$1.img" ] || { curl -fsS "$u/$f" -o "$1.part"; curl -fsS "$u/SHA256SUMS" | grep " \*$f\$" | cut -c1-64 | sed "s/\$/  $1.part/" | sha256sum -c --quiet; mv "$1.part" "$1.img"; }
}

boot() { # file port command: starts the machine, runs the command, shuts it down
  timeout 900 qemu-system-x86_64 -machine q35 -cpu max -accel tcg,thread=multi -smp 2 -m 1536 -display none -serial "file:$1.log" \
    -drive "if=virtio,format=qcow2,file=$1" -drive if=virtio,format=raw,readonly=on,file=seed.iso \
    -netdev "user,id=n,hostfwd=tcp:127.0.0.1:$2-:22" -device virtio-net,netdev=n & local q=$! ok=1
  local s="ssh -i id -p $2 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5 somchai@127.0.0.1"
  for _ in $(seq 1 100); do $s true 2>/dev/null && break; sleep 3; done
  $s "sudo bash -se" <<< "$3" || ok=0
  $s 'sudo systemctl poweroff' || true; wait $q; [ $ok = 1 ]
}

plain() { # name version port
  image "$1" "$2"; rm -f "base-$1.qcow2"; qemu-img create -q -f qcow2 -b "$D/$1.img" -F qcow2 "base-$1.qcow2" 24G
  # This image leaves out some modules. Ubuntu installed on a PC has them all
  boot "base-$1.qcow2" "$3" 'cloud-init status --wait >/dev/null; test "$(df --output=size -BG / | tail -1 | tr -dc 0-9)" -ge 20; modprobe -q nls_utf8 && exit
export DEBIAN_FRONTEND=noninteractive; apt-get -qq update; apt-get -qq install -y --no-install-recommends linux-modules-extra-$(uname -r) >/dev/null; modprobe nls_utf8'
}

busy() {
  [ -f base-noble.qcow2 ] || plain noble 24.04 2401
  rm -f base-busy.qcow2; qemu-img create -q -f qcow2 -b "$D/base-noble.qcow2" -F qcow2 base-busy.qcow2
  boot base-busy.qcow2 2402 'export DEBIAN_FRONTEND=noninteractive; apt-get -qq update; apt-get -qq install -y --no-install-recommends samba nginx-light nftables lvm2 ufw >/dev/null
printf "[old]\npath = /srv/old\nread only = no\n" >> /etc/samba/smb.conf; mkdir -p /srv/old; echo original > /srv/old/file.txt; chown -R somchai /srv/old
printf "oldpass1\noldpass1\n" | smbpasswd -s -a somchai; mkdir -p /var/www/html; echo original-site > /var/www/html/index.html; systemctl is-active smbd nginx'
}

docker() {
  [ -f base-noble.qcow2 ] || plain noble 24.04 2401
  rm -f base-docker.qcow2; qemu-img create -q -f qcow2 -b "$D/base-noble.qcow2" -F qcow2 base-docker.qcow2
  boot base-docker.qcow2 2403 'export DEBIAN_FRONTEND=noninteractive; apt-get -qq update; apt-get -qq install -y --no-install-recommends docker.io nftables >/dev/null; docker version --format "{{.Server.Version}}"'
}

cat > seed/meta-data <<E
instance-id: tinynas-test
local-hostname: mypc
E
cat > seed/user-data <<E
#cloud-config
package_update: false
ssh_pwauth: false
users:
  - name: somchai
    uid: 1000
    groups: [sudo]
    sudo: ALL=(ALL) NOPASSWD:ALL
    shell: /bin/bash
    ssh_authorized_keys: ["$(cat id.pub)"]
runcmd:
  - systemctl disable --now snapd.service snapd.socket unattended-upgrades.service apt-daily.timer apt-daily-upgrade.timer
  - touch /etc/cloud/cloud-init.disabled
E
xorriso -as mkisofs -quiet -V CIDATA -J -r -o seed.iso seed 2>/dev/null
for n in ${*:-noble resolute busy docker}; do
  case $n in noble) plain noble 24.04 2401 ;; resolute) plain resolute 26.04 2601 ;; busy) busy ;; docker) docker ;; *) echo "unknown: $n"; exit 2 ;; esac; echo "ready: $n"
done
