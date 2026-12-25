#!/bin/bash
# mkimage.sh slot-dir out.img : MBR + FAT16 บูตด้วย GRUB ได้ทั้ง UEFI และ BIOS ไม่ต้องใช้ root
# slot-dir มี info.json, kernel, tailscaled.gz ช่อง /b ว่างไว้ให้อัปเดตครั้งแรก
set -euo pipefail
SLOT=$1 IMG=$2 HERE=$(cd "$(dirname "$0")" && pwd) START=2048 SIZE_MIB=80
P="$IMG.part"; rm -f "$IMG" "$P"
MODS="part_msdos fat loadenv test linux normal echo sleep reboot"
grub-mkimage -O i386-pc -p '(,msdos1)/grub' -o "$IMG.core" biosdisk $MODS
grub-mkimage -O x86_64-efi -p /grub -o "$IMG.efi" $MODS
[ "$(stat -c %s "$IMG.core")" -lt $(((START - 1) * 512)) ]
{ printf '# GRUB Environment Block\nslot=a\n'; printf '#%.0s' $(seq 1024); } | head -c 1024 > "$IMG.env"
truncate -s ${SIZE_MIB}M "$P"
mkfs.vfat -F 16 -n TINYNAS -h $START "$P" >/dev/null
export MTOOLS_SKIP_CHECK=1
mmd -i "$P" ::/EFI ::/EFI/BOOT ::/grub ::/a ::/b
mcopy -i "$P" "$IMG.efi" ::/EFI/BOOT/BOOTX64.EFI
mcopy -i "$P" "$HERE/grub.cfg" ::/grub/grub.cfg
mcopy -i "$P" "$IMG.env" ::/grub/grubenv
mcopy -i "$P" "$SLOT/kernel" "$SLOT/tailscaled.gz" "$SLOT/info.json" ::/a/
truncate -s $((START * 512 + SIZE_MIB * 1048576)) "$IMG"
le32() { printf '\\x%02x\\x%02x\\x%02x\\x%02x' $(($1 & 255)) $(($1 >> 8 & 255)) $(($1 >> 16 & 255)) $(($1 >> 24 & 255)); }
put() { dd of="$IMG" bs=1 seek="$1" conv=notrunc status=none; }
# boot.img ชี้ไปเซกเตอร์ 1 อยู่แล้ว ส่วนสอง NOP ที่ 0x66 คือสิ่งที่ grub-bios-setup ใส่ให้ BIOS ที่ส่งเลขไดรฟ์ผิด
dd if=/usr/lib/grub/i386-pc/boot.img of="$IMG" bs=440 count=1 conv=notrunc status=none
printf '\x90\x90' | put 102
dd if="$IMG.core" of="$IMG" bs=512 seek=1 conv=notrunc status=none
# ตาราง MBR: พาร์ทิชันเดียว ชนิด 0xEF (EFI System) ตั้ง active เพราะ BIOS บางรุ่นบังคับ
printf "\\x80\\xfe\\xff\\xff\\xef\\xfe\\xff\\xff$(le32 $START)$(le32 $((SIZE_MIB * 2048)))" | put 446
printf '\x55\xaa' | put 510
dd if="$P" of="$IMG" bs=1M seek=1 conv=notrunc status=none
rm "$P" "$IMG.core" "$IMG.efi" "$IMG.env"; ls -l "$IMG"
