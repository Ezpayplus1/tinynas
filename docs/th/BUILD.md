# บิลด์ ทดสอบ และแปลภาษา

## บิลด์

ใช้ Ubuntu 24.04, Go 1.27.4 ขึ้นไป และที่ว่างประมาณ 12 GB ไม่ต้องใช้ root ยกเว้นตอนติดตั้งแพ็กเกจ

```bash
sudo apt-get install -y $(cat build/packages.txt)
```
```bash
bash build/build.sh all
```

ไฟล์พร้อมแจกอยู่ใน `dist/v<รุ่น>/` ตั้งเลขรุ่นด้วยตัวแปร `VERSION` ค่าเริ่มต้นและรุ่นของซอร์สที่ดาวน์โหลดอยู่ต้นไฟล์ `build/build.sh`

ทำทีละส่วนได้ เช่น หลังแก้เฉพาะ `nasd`:

```bash
bash build/build.sh nasd && bash build/build.sh image
```

| คำสั่ง | ได้อะไร |
|---|---|
| `tools`, `tailscale`, `nasd` | โปรแกรมแต่ละตัวในอิมเมจ |
| `image` | `.img` และ `.update` ใช้ผลของคำสั่งแถวบน กับ `kernel` และ `extras` |
| `iso` | ตัวติดตั้งแบบ ISO (ทดลอง) |
| `linux` | ตัวติดตั้งบน Linux ที่มีอยู่แล้ว (`.run`) ใช้ผลของ `tools`, `tailscale`, `nasd`, `notices` |
| `plugins` | ไฟล์ `.tnp` ทุกตัว |
| `kernel`, `extras` | เคอร์เนล และชุดไดรเวอร์กับ Wi-Fi ที่แตกเมื่อใช้ |
| `notices`, `sources` | ข้อความใบอนุญาต และซอร์สของส่วนที่เป็น GPL |
| `samba` | smbd สำหรับปลั๊กอิน Time Machine (`plugins` เรียกให้เอง ใช้เวลา 5-10 นาทีในครั้งแรก) |
| `dist` | รวมไฟล์ที่แจก |

## ลายเซ็น

NAS เชื่อรุ่นใหม่จากปุ่มอัปเดตเฉพาะที่เซ็นด้วยกุญแจคู่กับ `build/release.pub` ซึ่งฝังอยู่ในโปรแกรม เซ็นตอนบิลด์โดยบอกที่อยู่ของกุญแจลับ:

```bash
SIGN_KEY=~/tinynas-sign.key bash build/build.sh all
```

จะได้ `tinynas.json` (รายการรุ่นและแฮชของทุกไฟล์) กับ `tinynas.json.sig` เพิ่มใน `dist/v<รุ่น>/` ถ้าไม่ใส่ `SIGN_KEY` ก็บิลด์ได้ แต่ NAS จะถือว่าไม่มีลายเซ็น และไม่มีรายการให้ปุ่มอัปเดต

- **ห้ามใส่กุญแจลับใน repository** ใครมีกุญแจนี้ออกรุ่นปลอมให้ทุกเครื่องได้
- **กุญแจหายแล้วเซ็นรุ่นต่อไปไม่ได้** ต้องสร้างคู่ใหม่ และผู้ใช้ต้องอัปเดตจากไฟล์หนึ่งครั้งเพื่อรับกุญแจใหม่ เก็บสำเนาไว้สองที่
- fork ไปทำเอง: สร้างคู่ใหม่ แทนที่ `build/release.pub` และแก้ `releaseBase` ใน `nasd/release.go`

```bash
go run build/sign.go key ~/tinynas-sign.key > build/release.pub
```

## ออกรุ่นใหม่บน GitHub

1. แท็บ Actions → Build release → Run workflow → ใส่เลขรุ่น (ถ้าจะให้ GitHub เซ็นให้ ใส่เนื้อไฟล์กุญแจลับเป็น secret ชื่อ `SIGN_KEY` ก่อน คนที่แก้ workflow ใน repository ได้จะดึงกุญแจนี้ออกไปได้ ถ้าไม่สบายใจให้บิลด์และเซ็นที่เครื่องตัวเอง)
2. เมื่อเสร็จจะมี Release แบบร่าง ลองไฟล์กับเครื่องทดสอบก่อน แล้วกด Publish
3. เมื่อเผยแพร่แล้ว workflow สองตัวทำต่อให้เอง: "Attach GPL sources" แนบซอร์สของส่วนที่เป็น GPL และ "Update installer branch" เปลี่ยนตัวติดตั้งใน branch `installer` ที่ใช้กับ `git clone` เป็นรุ่นนั้น

ถ้าบิลด์เองแล้วแนบไฟล์ใน Release ด้วยมือ ให้แนบทุกไฟล์ใน `dist/v<รุ่น>/` รวมทั้ง `ubuntu-sources.txt` ซึ่ง workflow ใช้หาซอร์สให้ตรงรุ่น
**`tinynas.json` และ `tinynas.json.sig` ต้องอยู่ใน Release ที่เป็น Latest เสมอ** NAS ของผู้ใช้อ่านจาก `releases/latest/download/` ถ้าขาดจะขึ้นว่าตรวจรุ่นใหม่ไม่ได้ และห้ามเปลี่ยนไฟล์หลังเซ็น เพราะแฮชจะไม่ตรง
ถ้าขั้นแนบซอร์สล้ม ให้เปิดแท็บ Actions → Attach GPL sources → Run workflow → ใส่ tag เดิม เช่น `v0.9.0` ไฟล์อื่นใน Release ไม่ถูกแตะ
branch `installer` ถูกเขียนทับทั้ง branch ทุกครั้งและมี commit เดียวเสมอ อย่าเก็บอย่างอื่นไว้ในนั้น ถ้าต้องการย้อนไปรุ่นเก่า ให้รัน "Update installer branch" เองแล้วใส่ tag ของรุ่นนั้น
ถ้าคลังของ Ubuntu ไม่มีซอร์สรุ่นที่ใช้บิลด์แล้ว สคริปต์จะย้อนหาในคลังย้อนหลังให้ไม่เกินครึ่งปี

## คำแปล

ในโค้ดเขียนเป็นภาษาอังกฤษ ภาษาอื่นอยู่ในไฟล์ `nasd/lang/<รหัส>.json` ภาษาละไฟล์ ถ้าจะเพิ่มภาษา ให้คัดลอก `th.json` แปลค่าข้างใน แล้วบิลด์ เมนูภาษาจะแสดงให้เอง

- `name` คือชื่อที่ภาษานั้นเรียกตัวเอง ส่วน `locale` กำหนดรูปแบบวันที่และตัวเลข
- `server` คือข้อความจาก NAS ส่วน `pages` คือข้อความของแต่ละหน้าเว็บ
- กุญแจคือข้อความอังกฤษ ห้ามแก้ และต้องคง `{0}` กับ `{1}` ไว้ สลับลำดับได้
- ปลั๊กอินเก็บคำแปลใน `i18n` ของ `plugin.json` ตัวเอง ([วิธีทำ](PLUGINS.md#คำแปล))
- ข้อความของตัวติดตั้งบน Linux อยู่ใน `build/linux/install.sh` และ `uninstall.sh` มีเฉพาะอังกฤษและไทย

ข้อความที่ไม่มีคำแปลจะแสดงเป็นอังกฤษ `go test ./...` ใน `nasd` และ `plugins` ตรวจว่าไม่มีคำที่ขาดหรือเหลือค้าง

เวลาเพิ่มข้อความในโค้ด: ในหน้าเว็บใช้ `T('Text')`, `` T`Text ${value}` `` หรือ `{{t:Text}}` ใน HTML ธรรมดา ส่วนใน Go เขียนข้อความเป็นอังกฤษตรงที่สร้าง พหูพจน์เขียนเป็น `file(s)`

## ทดสอบ

```bash
(cd nasd && go test ./...) && (cd plugins && go test ./...)
```

ชุดทดสอบทั้งระบบบูตอิมเมจจริงใน QEMU ไม่ใส่ชื่อชุดคือรันทั้งหมด

```bash
sudo apt-get install -y qemu-system-x86 ovmf smbclient
```
```bash
python3 test/e2e.py access update plug
```

บางชุดต้องมีของเพิ่ม:

| ชุด | ต้องมี |
|---|---|
| `docker`, `dockernet`, `dockerui`, `dockerlinux` | `bash build/build.sh plugins` ก่อน โหลด busybox จาก Docker Hub ครั้งแรก `dockernet` และ `dockerui` ต้องมี root และ `dnsmasq-base` ส่วน `dockerlinux` ใช้ `bash test/ubuntu.sh docker` |
| `wifi`, `wifisame` | `bash build/build.sh testwifi` ก่อน และ Node + Playwright |
| `ipv6`, `ipv6linux` | `bash test/ubuntu.sh noble` และ `bash build/build.sh plugins` ก่อน |
| `app`, `funnel`, `linuxfunnel`, `update`, `updatebad`, `usbio`, `raidui`, `linuxui`, `linuxupdate*` | `bash build/build.sh testupdates` ก่อน |
| `isocd`, `isousb` และแบบ `efi` | `bash build/build.sh iso` ก่อน |
| `vpn`, `app`, `funnel`, `linuxfunnel` | root, `.cache/hs/headscale`, `.cache/tsbin/{tailscale,tailscaled,derper}` ที่บิลด์จากซอร์ส Tailscale |
| `app`, `funnel`, `linuxfunnel` | `.cache/hs/pebble` จาก `bash test/pebble.sh .cache/hs/pebble`, Node + Playwright, `libnss3-tools`, `python3-cryptography` |
| `lang`, `langth`, `langsetup`, `linuxlang` | `bash build/build.sh plugins` ก่อน และ Node + Playwright `linuxlang` ต้องมี `bash test/ubuntu.sh noble` ด้วย |
| `settings`, `quota`, `links`, `ups` | `ups` ใช้ UPS จำลองใน `test/upsim.py` |
| `release`, `linuxextra*` | `bash build/build.sh testupdates` ก่อน และ Node + Playwright `linuxextra*` ใช้ Ubuntu ที่เตรียมด้วย `bash test/ubuntu.sh` |
| `timemachine`, `linuxtime` | `bash build/build.sh plugins` ก่อน |
| `plug` | `litmus` (ไม่มีก็ข้ามส่วนนั้น) |
| `plugbackup`, `plugui` | `.cache/hs/rest-server` จาก restic/rest-server |
| `pluglan`, `plugui` | root, `iproute2`, `dnsmasq-base` และ Node + Playwright สำหรับ `plugui` |
| `termui`, `raidui` | Node + Playwright |
| `upgrade`, `shipped`, `shipped5`-`shipped15`, `linuxupdate11` | ไฟล์แจกรุ่นเก่า 0.3.0 และ 0.4.0-0.13.0 ใน `dist/` |
| `linux*` | `bash test/ubuntu.sh` ก่อน (โหลด Ubuntu 24.04 และ 26.04 แล้วเตรียมเครื่อง ใช้ `xorriso`, `openssh-client` และที่ว่าง 5 GB) `linuxvpn*` ต้องมีของเหมือน `vpn` และ `linuxui` ต้องมี Node + Playwright |

## แผนที่โค้ด

| ไฟล์ | หน้าที่ |
|---|---|
| `nasd/main.go` | init, ปุ่มเปิดปิด |
| `nasd/disk.go`, `pool.go`, `raid.go` | ดิสก์, Btrfs และ RAID |
| `nasd/smb.go` | คุม ksmbd |
| `nasd/dhcp.go`, `net.go`, `netcfg.go`, `net6.go` | เครือข่าย, IP คงที่, IPv6 |
| `nasd/wifi.go`, `extras.go`, `build/modindex.py` | Wi-Fi และการโหลดไดรเวอร์เมื่อใช้ |
| `nasd/update.go`, `fatfix.go`, `build/grub.cfg` | อัปเดตสองช่องและย้อนรุ่น, คืนที่ใน USB หลังไฟดับ |
| `nasd/hostupdate.go`, `build/linux/guard.sh` | อัปเดตและย้อนรุ่นบน Linux |
| `nasd/vpn.go`, `firewall.go`, `ntp.go` | Tailscale, ไฟร์วอลล์, เวลา |
| `nasd/plugin.go` | แพ็กเกจ สิทธิ์ และการเปิดปิดปลั๊กอิน |
| `nasd/plugin_run.go` | กล่องแยกของปลั๊กอิน (namespace, cgroup) |
| `nasd/docker.go`, `plugins/docker/` | สิทธิ์ docker: กล่องของ dockerd, เครือข่ายของคอนเทนเนอร์, ส่งต่อ socket ของเครื่อง |
| `nasd/plugin_web.go` | ตรวจสิทธิ์และส่งต่อหน้าเว็บของปลั๊กอิน |
| `nasd/funnel.go` | เว็บสาธารณะ: ประตูรับจาก Tailscale Funnel, ค่า serve ใน tailscaled, ลองเข้าจากอินเทอร์เน็ต |
| `nasd/release.go`, `build/sign.go` | ลายเซ็น, ตรวจรุ่นใหม่, โหลดและติดตั้งรุ่นกับปลั๊กอิน |
| `nasd/i18n.go`, `nasd/lang/`, `plugins/host/lang.go` | ภาษา |
| `nasd/backup.go`, `totp.go` | สำรองการตั้งค่าแบบเข้ารหัส, รหัสสองชั้น |
| `nasd/links.go`, `web/link.html`, `thumbs.go` | ลิงก์แชร์ชั่วคราว, ภาพตัวอย่างที่ถอดในโปรเซสแยก |
| `nasd/quota.go` | จำกัดพื้นที่ต่อแชร์ด้วย qgroup และแปลงแชร์เป็น subvolume |
| `nasd/heartbeat.go`, `ups.go` | เตือนเมื่อ NAS ดับ, UPS ผ่าน USB |
| `plugins/timemachine/` | Time Machine: ตั้งค่า smbd และประกาศตัวแบบ Bonjour |
| `nasd/snapshot.go`, `health.go`, `notify.go`, `care.go` | จุดกู้คืน, SMART/scrub, แจ้งเตือน, รอบดูแลประจำ |
| `nasd/terminal.go`, `web/terminal.html`, `build/busybox.fragment` | Terminal และคำสั่งที่มีให้ใช้ |
| `nasd/host.go`, `hostdisk.go`, `hostnet.go` | โหมดที่รันบน Linux ที่มีอยู่แล้ว: namespace, ดิสก์ที่เครื่องใช้อยู่, ไฟร์วอลล์เฉพาะพอร์ตของ NAS |
| `build/linux/` | ตัวติดตั้ง ตัวถอน และบริการ systemd |
| `nasd/config.go` | การตั้งค่าบน USB |
| `nasd/files.go`, `web/files.html` | เว็บแอปไฟล์สำหรับผู้ใช้ |
| `nasd/https.go`, `webapp.go`, `push.go`, `web/sw.js` | แอปบนมือถือ: ใบรับรอง, เซสชันถาวร, Web Push |
| `nasd/install.go`, `web/install.html`, `build/grub-iso.cfg` | ตัวติดตั้งแบบ ISO |
| `nasd/web.go`, `web/index.html` | API และหน้าผู้ดูแล |
| `plugins/` | ปลั๊กอินที่มากับโปรเจกต์ |
| `build/patches/` | แพตช์ให้ ksmbd ตัดสินสิทธิ์ตาม IP ของ VPN และบอกว่าดิสก์เต็มเมื่อแชร์ถึงขีดจำกัด, Samba รันโดยไม่ใช่ root และ BusyBox ไม่ทิ้งบรรทัดที่พิมพ์ค้างเมื่อจอเปลี่ยนขนาด |
| `build/xterm.sh` | สร้าง `nasd/web/xterm.js.gz` ใหม่เมื่อเปลี่ยนรุ่นของ xterm.js |
| `test/` | ชุดทดสอบใน QEMU |
