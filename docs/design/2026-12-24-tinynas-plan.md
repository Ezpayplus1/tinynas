# TinyNAS Implementation Plan

**Goal:** อิมเมจ USB ที่บูตเป็น NAS จัดการผ่านเว็บได้ และเบาที่สุดเท่าที่ทำได้

**Architecture:** เคอร์เนลฝัง initramfs ไว้ในตัว มี `/init` เป็นโปรแกรม Go ตัวเดียว (PID 1)
ที่ mount ระบบ, ขอ IP, เปิดพูล Btrfs, คุม ksmbd และให้บริการหน้าเว็บ
การตั้งค่าอยู่ใน `config.json` บนพาร์ทิชัน FAT ของ USB

**Tech Stack:** Linux 6.18 LTS, Go (stdlib เท่านั้น), btrfs-progs, ksmbd-tools, syslinux

**Spec:** 2026-12-24-tinynas-design.md

## Global Constraints
- อิมเมจ <= 40 MB, แรมว่าง <= 100 MB, x86-64
- ฟอร์แมตต้องส่งชื่อดิสก์ยืนยันตรงกัน และห้ามแตะดิสก์บูตหรือดิสก์ที่ใช้อยู่ (ตรวจฝั่งเซิร์ฟเวอร์)
- ไม่มี dependency ภายนอกใน Go

## Review Focus
1. ดิสก์คู่หายไปลูกหนึ่ง: บูตได้ อ่านไฟล์ได้ และหน้าเว็บเตือน
2. ไฟดับระหว่างเขียน config: กลับไปใช้ไฟล์สำรองได้
3. ชื่อแชร์หรือผู้ใช้แปลก ๆ (`../`, ขึ้นบรรทัดใหม่, `[`): ปฏิเสธ
4. ลบผู้ใช้คนสุดท้ายของแชร์: แชร์ต้องไม่กลายเป็นเปิดให้ทุกคน
5. USB บูตพังหรือลืมรหัส: นำพูลเดิมกลับมาใช้ได้โดยไม่ฟอร์แมต

## Tasks
- [x] 1. เคอร์เนล: `build/kernel.fragment`, `build/build.sh` ตรวจว่าทุกค่าที่ขอถูกเปิดจริง
- [x] 2. เครื่องมือ static: `btrfs.box`, `ksmbd.tools`
- [x] 3. `nasd/config.go`: `Load(dir)`, `Save(dir)`, ตรวจชื่อ, แฮชรหัสผ่าน (Review Focus 2, 3)
- [x] 4. `nasd/smb.go`: `smbConf(Config) string`, `ntHash(string) [16]byte` (Review Focus 4)
- [x] 5. `nasd/disk.go`, `nasd/pool.go`: รายชื่อดิสก์, superblock, สร้าง/นำเข้า/เปลี่ยนดิสก์ (Review Focus 1, 5)
- [x] 6. `nasd/dhcp.go`, `nasd/net.go`: DHCP พร้อมต่ออายุ
- [x] 7. `nasd/web.go`, `nasd/web/index.html`: API, เซสชัน, หน้าเว็บไทย
- [x] 8. `nasd/main.go`: ลำดับบูต, ปุ่มเปิดปิด, ปิดเครื่องอย่างปลอดภัย
- [x] 9. อิมเมจบูตได้ทั้ง UEFI และ BIOS, `test/e2e.py` ทดสอบใน QEMU และวัดแรม
