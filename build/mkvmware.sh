#!/bin/bash
# mkvmware.sh tinynas.img out.zip : VM พร้อมเปิดใน VMware Workstation/Player มีดิสก์ข้อมูลเปล่า 8 GB สองลูก
# Bridged เพื่อให้มือถือในบ้านเข้าถึง VM ได้ (NAT เข้าได้เฉพาะจากคอมที่รัน VMware)
# ใช้ SATA + e1000e เพราะเคอร์เนลไม่มีไดรเวอร์ LSI/PVSCSI และ vmxnet3 ของ VMware
set -euo pipefail
IMG=$(realpath "$1") ZIP=$(realpath -m "$2") T=$(mktemp -d); D="$T/TinyNAS"; mkdir "$D"
trap 'rm -rf "$T"' EXIT
O=adapter_type=ide,subformat=monolithicSparse
qemu-img convert -f raw -O vmdk -o $O "$IMG" "$D/boot.vmdk"
for d in data1 data2; do qemu-img create -q -f vmdk -o $O "$D/$d.vmdk" 8G; done
{ cat <<'X'
.encoding = "UTF-8"
config.version = "8"
virtualHW.version = "14"
displayName = "TinyNAS"
guestOS = "other4xlinux-64"
memsize = "1024"
numvcpus = "2"
firmware = "bios"
pciBridge0.present = "TRUE"
sata0.present = "TRUE"
ethernet0.present = "TRUE"
ethernet0.virtualDev = "e1000e"
ethernet0.connectionType = "bridged"
ethernet0.addressType = "generated"
floppy0.present = "FALSE"
sound.present = "FALSE"
X
  for i in 4 5 6 7; do printf 'pciBridge%s.present = "TRUE"\npciBridge%s.virtualDev = "pcieRootPort"\npciBridge%s.functions = "8"\n' $i $i $i; done
  n=0; for d in boot data1 data2; do printf 'sata0:%s.present = "TRUE"\nsata0:%s.fileName = "%s.vmdk"\n' $n $n $d; n=$((n+1)); done
} | sed 's/$/\r/' > "$D/TinyNAS.vmx"
rm -f "$ZIP"; ( cd "$T"; python3 -m zipfile -c "$ZIP" TinyNAS ); ls -l "$ZIP"
