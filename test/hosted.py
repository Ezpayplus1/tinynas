"""ชุดทดสอบ TinyNAS ที่ติดตั้งบน Ubuntu จริง: ของ NAS ต้องทำงานครบ และของเดิมในเครื่องต้องไม่เปลี่ยน"""
import hashlib, http.client, json, os, re, subprocess, time, urllib.parse, urllib.request
from vm import VM, OUT, ROOT, free_port
from linux import Linux, RUN
from term import Term
import perms, plugins

HOST = "ip -4 -o addr | grep -v tailscale | sed 's/ *valid_lft.*//'; ip route; readlink -f /etc/resolv.conf; cat /etc/resolv.conf; hostname; swapon --noheadings; findmnt -rno TARGET,SOURCE / /boot; systemctl is-active ssh systemd-resolved systemd-timesyncd systemd-networkd"
ETC = "cd /etc && find . -type f ! -name '*-' ! -path './ssl/*' ! -name ld.so.cache ! -name .pwd.lock -print0 | sort -z | xargs -0 sha256sum"

def suites(ok, refuses, make, put, fetch, blob, until, PW, U, admin_ui=None):
    def sha(p): return hashlib.sha256(open(p, "rb").read()).hexdigest()

    def setup(v, disks, pool="sda"):
        v.start(disks); v.install(); v.post("setup", password=PW)
        if pool: v.post("pool", disks=v.pick(pool), confirm=pool)
        for u in ("ann", "bob"): v.post("user", name=u, password=U)
        if pool: v.post("share", name="docs", users=[])

    def smb(v, cmd, user="ann", share="docs", limit=20):
        t = time.time()
        while (r := v.smbc(share, user, U, cmd))[0] and time.time() - t < limit: time.sleep(1)
        ok(r[0] == 0, f"SMB: {cmd.split()[0]} {'' if r[0] == 0 else r[1]}"); return r[1]

    def same(a, b, what):
        ok(a == b, what + ("" if a == b else ": " + " | ".join(sorted(set(a.splitlines()) ^ set(b.splitlines())))))

    def alive(v, limit=60):
        t = time.time()
        while True:
            try:
                if not v.get("state")["fatal"]: return
            except (OSError, ValueError): pass
            if time.time() - t > limit: raise AssertionError("TinyNAS ไม่ตอบ: " + v.out("journalctl -u tinynas -n 30 --no-pager -o cat", check=False))
            time.sleep(1)

    def reboot(v, disks):
        v.sh("systemctl reboot", check=False); time.sleep(3)
        t = time.time()
        while v.sh("systemctl is-system-running --wait", check=False, limit=120)[0] == 255 and time.time() - t < 240: time.sleep(2)
        alive(v)

    def disk(v):
        """ดิสก์ทั้งลูก: ติดตั้ง ใช้ หยุด ตายกลางทาง รีบูต ถอน"""
        a, b, c = v.windows_disk("a", 700), v.disk("b", 300), v.disk("c", 300)
        v.start([a, b, c]); etc, host = v.out(ETC), v.out(HOST)
        v.sh("mkfs.ext4 -q -L olddata /dev/sdb && mkdir /mnt/old && mount /dev/sdb /mnt/old && echo keep > /mnt/old/x; mkswap -q /dev/sdc && swapon /dev/sdc"); host2 = v.out(HOST)
        v.install(); v.post("setup", password=PW)
        d = {x["name"]: x for x in v.get("status")["disks"]}
        ok(d["vda"]["use"] == d["sdb"]["use"] == d["sdc"]["use"] == "host" and "/mnt/old" in d["sdb"]["holds"] and "swap" in d["sdc"]["holds"] and d["sda"]["use"] == "", "รู้ว่าดิสก์ไหน Linux ใช้อยู่")
        ok("Windows" in d["sda"]["holds"], "ดิสก์ของ Windows ที่ไม่ได้เปิดใช้อยู่ มีคำเตือนก่อนเลือก: " + d["sda"]["holds"])
        for n in ("vda", "sdb", "sdc"): refuses(f"ไม่ฟอร์แมต {n}", v.post, "pool", disks=v.pick(n), confirm=n)
        v.sh("umount /mnt/old; exec 9<>/dev/null; python3 -c 'import os,time; os.open(\"/dev/sdb\", os.O_RDONLY|os.O_EXCL); time.sleep(30)' >/dev/null 2>&1 &"); time.sleep(1)
        refuses("ไม่ฟอร์แมตดิสก์ที่โปรแกรมอื่นจองไว้ แม้ไม่รู้ว่าใคร", v.post, "pool", disks=v.pick("sdb"), confirm="sdb"); v.sh("pkill python3; mount /dev/sdb /mnt/old")
        same(v.out(HOST), host2, "ติดตั้งแล้ว IP, DNS, ชื่อเครื่อง, swap และบริการเดิมไม่เปลี่ยน")
        v.post("pool", disks=v.pick("sda"), confirm="sda")
        ok(v.out("lsblk -rno NAME /dev/sda") == "sda" and v.out("blkid -p -s PTTYPE -o value /dev/sda; blkid -t LABEL=tinynas -o device") == "/dev/sda", "พาร์ทิชัน Windows เก่าไม่ค้างให้ Linux เผลอเปิดทับพูล")
        for u in ("ann", "bob"): v.post("user", name=u, password=U)
        v.post("share", name="docs", users=["ann"])
        f, h = blob(v.work, 20); smb(v, f"put {f} big.bin; mkdir งาน")
        ok(v.out("sha256sum /srv/tinynas/docs/big.bin").split()[0] == h, "ไฟล์จาก SMB โผล่ที่ /srv/tinynas ครบทุกไบต์"); ok("งาน" in v.out("ls /srv/tinynas/docs"), "ชื่อไฟล์ภาษาไทยไม่เพี้ยน")
        nas = v.out("id -u tinynas"); ok(nas != "1000" and v.out("stat -c %u /srv/tinynas/docs/big.bin") == nas, f"เจ้าของไฟล์คือผู้ใช้ระบบ {nas} ไม่ใช่ผู้ใช้ของเครื่อง")
        ok(v.sh("cat /srv/tinynas/docs/big.bin | wc -c", root=False)[1].find("denied") > 0, "ผู้ใช้อื่นในเครื่องอ่านไฟล์ใน NAS ตรง ๆ ไม่ได้")
        t = v.tunnel(445); ok(v.smbc("docs", "ann", U, "ls", t)[0] == 0 and v.smbc("docs", "bob", U, "ls", t)[0] != 0, "เปิดจากเครื่องนี้เองที่ smb://localhost ได้ ด้วยสิทธิ์เดียวกัน"); v.unforward()
        ok(v.out("python3 -c \"import urllib.request as u; print(u.urlopen('http://localhost/api/state').status)\"") == "200", "เปิด http://localhost จากเครื่องนี้ได้")
        v.sh("mkdir -p '/home/somchai/รูป/ย่อย'; echo a > '/home/somchai/รูป/ย่อย/a.txt'; cp -r /home/somchai/รูป /srv/tinynas/docs/ && chown -R tinynas:tinynas /srv/tinynas/docs/รูป")
        r = smb(v, "cd รูป/ย่อย; del a.txt; cd ..; rmdir ย่อย; cd ..; rmdir รูป; ls"); ok("NT_STATUS" not in r and "รูป" not in r, "ของที่คัดลอกเข้าไปด้วย cp และ chown แก้และลบผ่าน SMB ได้" + ("" if "NT_STATUS" not in r else r))
        ok(v.smbc("docs", "bob", U, "ls")[0] != 0 and v.smbc("docs", "ann", "wrong-pass", "ls")[0] != 0, "สิทธิ์ของแชร์และรหัสผ่านมีผล")
        perms.check(v, ok, refuses, until, blob); smb(v, "ls")
        v.post("snapshot/create"); ok(v.get("snapshots"), "สร้างจุดกู้คืนได้")
        smb(v, "del big.bin"); s = v.get("snapshots")[0]["id"]; v.post("snapshot/restore", snap=s, share="docs", path="big.bin", label="2026-12-24 22.00")
        until(lambda: not v.get("status")["snaps"]["restore"].get("running"), "กู้คืน"); got = v.out("find /srv/tinynas/docs -name 'big*' -type f -exec sha256sum {} + ; find /srv/tinynas/docs -name 'big*' -type f -exec stat -c %u {} +")
        ok(h in got and got.split()[-1] == nas, "กู้คืนไฟล์จากจุดกู้คืนได้ เจ้าของถูกต้อง")
        refuses("หน้าเว็บสั่งปิดเครื่องของคนอื่นไม่ได้", v.post, "power", action="off"); refuses("ตั้ง IP จากหน้าเว็บไม่ได้", v.post, "net", net={}); refuses("ส่งไฟล์อัปเดตของ OS เข้ามาไม่ได้", v.upload, b"x")
        ok(v.sh("umount /srv/tinynas", check=False)[0] != 0, "ถอดที่เก็บข้อมูลใต้ NAS ที่กำลังทำงานไม่ได้")
        boot = v.out("cat /proc/sys/kernel/random/boot_id"); pid = v.out("systemctl show -p MainPID --value tinynas"); v.post("power", action="reboot"); time.sleep(4); alive(v)
        ok(v.out("cat /proc/sys/kernel/random/boot_id") == boot and v.out("systemctl show -p MainPID --value tinynas") != pid, "ปุ่มเริ่มใหม่ เริ่มเฉพาะ TinyNAS เครื่องไม่รีบูต")
        v.post("login", password=PW); v.wait_pool("ok"); smb(v, "ls")
        v.sh("(cd /srv/tinynas/docs && exec sleep 25) >/dev/null 2>&1 & sleep 1; systemctl stop tinynas; ! mountpoint -q /srv/tinynas"); ok(True, "หยุดบริการได้แม้มีคนในเครื่องเปิดโฟลเดอร์ค้าง")
        ok(v.sh("ss -Hltn 'sport = :445 or sport = :80 or sport = :443' | grep .", check=False)[0] != 0, "หยุดแล้วคืนพอร์ตทั้งหมด")
        v.sh("systemctl start tinynas"); alive(v); v.wait_pool("ok") if v.post("login", password=PW) else 0; smb(v, "ls")
        v.sh("systemctl kill -s KILL --kill-whom=all tinynas", check=False); time.sleep(5); alive(v); v.post("login", password=PW); v.wait_pool("ok"); smb(v, "ls")
        ok(v.out("grep -c /srv/tinynas /proc/mounts") == "1", "ถูกฆ่ากลางทางแล้ว systemd เปิดใหม่ พูลและ SMB กลับมา ไม่มีของค้าง")
        v.sh("swapoff /dev/sdc; umount /mnt/old"); reboot(v, 0); v.post("login", password=PW); v.wait_pool("ok"); smb(v, "ls")
        end = v.out("journalctl -b -1 -u srv-tinynas.mount -u tinynas --no-pager -o cat").split("Stopping tinynas.service")[-1]
        ok("Stopped tinynas.service" in end and "ailed" not in end, "รีบูตเครื่องแล้วทุกอย่างกลับมาเอง และตอนปิดหยุดตามลำดับ " + ("" if "Stopped tinynas.service" in end and "ailed" not in end else end))
        v.sh("mount LABEL=olddata /mnt/old && grep -q keep /mnt/old/x && umount /mnt/old && rmdir /mnt/old"); ok(True, "ดิสก์เดิมของเครื่องไม่ถูกแตะ")
        print(v.out("sh /opt/tinynas/app/uninstall.sh"))
        left = v.out("ls -d /opt/tinynas /srv/tinynas /etc/systemd/system/tinynas* /etc/udev/rules.d/*tinynas* /run/systemd/generator/*tinynas* 2>/dev/null; getent passwd tinynas; systemctl list-units --all --no-legend '*tinynas*' | grep -v '[.]device '; grep tinynas /proc/mounts", check=False)
        ok(not left, "ถอนแล้วไม่มีของ TinyNAS ค้าง " + left); same(v.out(ETC), etc, "ไฟล์ใน /etc เหมือนก่อนติดตั้งทุกไฟล์"); same(v.out(HOST), host, "เครือข่ายและบริการเดิมเหมือนก่อนติดตั้ง")
        v.sh("mount $(blkid -t TYPE=btrfs -o device) /mnt"); ok(h in v.out("find /mnt/docs -type f -exec sha256sum {} +") and v.out("stat -c %u /mnt/docs") == "1000", "ข้อมูลยังอยู่ และบนดิสก์เป็นรูปแบบเดียวกับ TinyNAS OS")
        v.sh("umount /mnt")

    def file(v):
        """พูลในไฟล์: จอง ขยาย รีบูต ถอนแล้วลงใหม่ และรุ่นใหม่ที่เปิดไม่ขึ้น"""
        def nls(cmd): return v.sh(f"cd /lib/modules/$(uname -r)/kernel/fs/nls && {cmd} && depmod")
        v.start([]); nls("mv nls_utf8.ko.zst /root/ && (rmmod nls_utf8 2>/dev/null; true)"); rc, o = v.install(); ok("linux-modules-extra" in o, "ตัวติดตั้งบอกวิธีแก้เมื่อขาดโมดูลชื่อไฟล์")
        v.post("setup", password=PW); [v.post("user", name=u, password=U) for u in ("ann", "bob")]; p = v.get("status")["host"]["places"]; ok(p[0]["path"] == "/var/lib/tinynas/pool.img" and 10 < p[0]["max"] < 24, f"เสนอที่วางไฟล์ {p}")
        refuses("ไม่จองเกินที่ว่าง", v.post, "pool/file", path=p[0]["path"], size=p[0]["max"] + 1); refuses("ไม่รับที่วางอื่น", v.post, "pool/file", path="/etc/pool.img", size=1)
        v.post("pool/file", path=p[0]["path"], size=2); v.post("share", name="docs", users=[]); s = v.get("status")
        ok(s["pool"]["state"] == "ok" and 1.9e9 < s["pool"]["total"] < 2.1e9 and s["host"]["file"] == p[0]["path"], "สร้างที่เก็บข้อมูลในไฟล์ได้")
        ok(int(v.out("stat -c '%b' /var/lib/tinynas/pool.img")) * 512 >= 1.99e9, "จองเนื้อที่จริงตั้งแต่แรก"); ok("nodiscard" in v.out("grep srv/tinynas /proc/mounts") or "discard" not in v.out("grep srv/tinynas /proc/mounts"), "ลบไฟล์แล้วเนื้อที่ที่จองไม่รั่วคืน")
        ok("nls_utf8" in s["host"]["smb"] and v.smbc("docs", "ann", U, "ls")[0] != 0, "ขาดโมดูลแล้วไม่เปิด SMB ดีกว่าทำชื่อไฟล์เพี้ยน"); nls("mv /root/nls_utf8.ko.zst ."); f, h = blob(v.work, 60)
        until(lambda: not v.get("status")["host"]["smb"], "SMB เปิดเองเมื่อมีโมดูล", 60); smb(v, f"put {f} big.bin; mkdir งานไทย"); ok("งานไทย" in v.out("ls /srv/tinynas/docs"), "ลงโมดูลแล้ว SMB เปิดเอง ชื่อไทยบนดิสก์ถูกต้อง"); v.post("pool/file", size=4); s = v.get("status")
        ok(3.9e9 < s["pool"]["total"] < 4.1e9 and v.out("sha256sum /srv/tinynas/docs/big.bin").split()[0] == h, "ขยายเป็น 4 GB ขณะใช้งาน ไฟล์เดิมครบ"); refuses("ย่อไม่ได้", v.post, "pool/file", size=3)
        top = 4 + next(p["max"] for p in v.get("status")["host"]["places"] if p["path"] == v.get("status")["host"]["file"]); refuses("ขยายเกินที่ว่างไม่ได้", v.post, "pool/file", size=top + 1)
        v.post("pool/file", size=top); ok(v.get("status")["pool"]["total"] > (top - .1) * 1e9 and int(v.out("df --output=avail -B1 / | tail -1")) > 4.9e9, f"ขยายจนสุด {top} GB ได้ และเหลือที่ไว้ให้เครื่อง")
        reboot(v, 0); v.post("login", password=PW); v.wait_pool("ok"); smb(v, "ls"); ok(v.out("sha256sum /srv/tinynas/docs/big.bin").split()[0] == h, "รีบูตแล้วไฟล์อยู่ครบ")
        ok(v.out("losetup -n -O BACK-FILE | grep -c pool.img") == "1", "ไม่มี loop device ซ้ำ")
        # รุ่นใหม่ที่เปิดไม่ขึ้น: สลับโปรแกรมในไฟล์ติดตั้งเป็นตัวที่จบทันที
        bad = broken(v.work); rc, o = v.install(run=bad, check=False); alive(v)
        ok(rc != 0 and "กลับไปใช้รุ่นเดิม" in o, "รุ่นใหม่เปิดไม่ขึ้น ตัวติดตั้งกลับไปใช้รุ่นเดิมเอง"); v.post("login", password=PW); v.wait_pool("ok"); smb(v, "ls")
        cut = v.work + "/cut.run"; b = open(RUN, "rb").read(); open(cut, "wb").write(b[:-1000]); rc, o = v.install(run=cut, check=False); ok(rc != 0 and "ไม่สมบูรณ์" in o, "ไฟล์ติดตั้งที่โหลดมาไม่ครบ ไม่ถูกใช้")
        o = v.out("sh /opt/tinynas/app/uninstall.sh"); ok("/var/lib/tinynas/pool.img" in o and v.sh("test -f /var/lib/tinynas/pool.img", check=False)[0] == 0, "ถอนแล้วไฟล์ข้อมูลยังอยู่ " + o)
        until(lambda: v.out("losetup -n -O BACK-FILE | grep -c pool.img || true") == "0", "ปล่อย loop device", 20); ok(True, "ไม่มี loop device ค้าง")
        v.install(); v.post("login", password=PW); v.wait_pool("ok"); smb(v, "ls"); ok(v.out("sha256sum /srv/tinynas/docs/big.bin").split()[0] == h, "ลงใหม่แล้วใช้ต่อได้ทันที ด้วยผู้ใช้และแชร์เดิม")

    def repack(work, name, edit, version=None):
        """แก้โปรแกรมในไฟล์ติดตั้งแล้วคิดแฮชใหม่ ใช้จำลองรุ่นที่เสีย"""
        d = work + "/" + name; os.makedirs(d); b = open(RUN, "rb").read(); i = b.index(b"\n__PAYLOAD__\n") + 13; old = re.search(rb"^# tinynas-linux amd64 (\S+) ([0-9a-f]{64})$", b[:i], re.M)
        open(d + "/p", "wb").write(b[i:]); subprocess.run("mkdir x && tar xzf p -C x && " + edit + " && tar czf q --owner=0 --group=0 -C x .", shell=True, check=True, cwd=d) if not version else \
            subprocess.run(f"mkdir x && tar xzf p -C x && {edit} && sed -i 's/\"version\":\"[^\"]*/\"version\":\"{version}/' x/info.json && tar czf q --owner=0 --group=0 -C x .", shell=True, check=True, cwd=d)
        q = open(d + "/q", "rb").read(); head = b[:i].replace(old[2], hashlib.sha256(q).hexdigest().encode())
        head = re.sub(rb"^# tinynas-sig .*\n", b"", head, flags=re.M)  # คนที่บิลด์เองไม่มีกุญแจ ลายเซ็นเดิมใช้กับไฟล์ที่แก้แล้วไม่ได้
        if version: head = head.replace(old[0].split(old[2])[0], b"# tinynas-linux amd64 " + version.encode() + b" ")
        open(d + "/x.run", "wb").write(head + q); return d + "/x.run"

    def broken(work): return repack(work, "bad", "printf '#!/bin/sh\nexit 3\n' > x/bin/nasd")

    def settled(v, want, notice="", limit=90):
        """รอจนรุ่นที่ต้องการทำงานและไม่ได้ทดลองอยู่ โปรเซสเดิมยังตอบอีกหลายวินาทีหลังสั่งเปลี่ยน จึงต้องดูข้อความแจ้งด้วย"""
        t = time.time(); last = None
        while time.time() - t < limit:
            try:
                v.post("login", password=PW); s = v.get("status"); last = (s["version"], s["update"])
                if s["version"] == want and not s["update"]["trial"] and notice in s["update"]["notice"]: return s["update"]
            except (OSError, ValueError, http.client.HTTPException): pass
            time.sleep(1)
        raise AssertionError(f"ไม่กลับมาเป็นรุ่น {want}: {last}\n" + v.out("journalctl -u tinynas -n 40 --no-pager -o cat; ls -la /opt/tinynas", check=False))

    def switch(v, want, notice): v.post("update/switch", password=PW); return settled(v, want, notice)

    def ready(v, run=None):
        """พูลหนึ่งลูก ผู้ใช้หนึ่งคน แชร์หนึ่งอัน ไฟล์หนึ่งไฟล์"""
        v.start([v.disk("a", 700)]); v.install(**({"run": run} if run else {})); alive(v); v.post("setup", password=PW); v.post("pool", disks=v.pick("sda"), confirm="sda"); v.post("user", name="ann", password=U); v.post("share", name="docs", users=[]); f, h = blob(v.work, 5); smb(v, f"put {f} big.bin"); return h

    read = lambda p: open(p, "rb").read()

    def update(v):
        """อัปเดตและย้อนรุ่นจากหน้าเว็บ เริ่มจากเครื่องที่ใช้ 0.10.0"""
        old = os.path.join(ROOT, "dist/v0.10.0/tinynas-0.10.0-linux.run"); h = ready(v, old)
        ok(v.sh("test ! -L /opt/tinynas/app && test -d /opt/tinynas/app", check=False)[0] == 0, "เริ่มจากรุ่น 0.10.0 ที่ติดตั้งแบบช่องเดียว")
        v.install(); alive(v); v.post("login", password=PW); s = v.get("status"); base = s["version"]
        ok(v.out("readlink /opt/tinynas/app; ls /opt/tinynas").split() == ["b", "app", "b", "guard.sh"] and s["update"]["ok"] and not s["update"].get("other"), f"รันไฟล์ {base} ทับแล้วเปลี่ยนเป็นแบบสองช่อง"); v.wait_pool("ok"); smb(v, "ls")
        good = read(os.path.join(OUT, "test-good.run"))
        refuses("ไม่รับไฟล์ที่มาไม่ครบ", v.upload, good[:9 << 20]); flip = bytearray(good); flip[9 << 20] ^= 1; refuses("ไม่รับไฟล์ที่เพี้ยนหนึ่งบิต", v.upload, bytes(flip))
        refuses("ไม่รับไฟล์อัปเดตของแบบ USB", v.upload, read(os.path.join(OUT, "tinynas.update"))); refuses("ไม่รับรุ่นที่ย้อนกลับเองไม่ได้", v.upload, read(old)); refuses("ยังไม่มีรุ่นสำรอง เปลี่ยนไม่ได้", v.post, "update/switch", password=PW)
        t = time.time(); ok(v.upload(good) == base + "-good", f"รับรุ่นใหม่ใน {time.time() - t:.0f} วินาที"); ok(v.out("ls /opt/tinynas").split() == ["a", "app", "b", "guard.sh"], "ไม่มีของค้างจากไฟล์ที่ไม่รับ")
        refuses("เปลี่ยนรุ่นต้องใส่รหัสผู้ดูแลอีกครั้ง", v.post, "update/switch"); refuses("รหัสผิดเปลี่ยนรุ่นไม่ได้", v.post, "update/switch", password="wrong-pass-1")
        boot = v.out("cat /proc/sys/kernel/random/boot_id"); t = time.time(); u = switch(v, base + "-good", "เรียบร้อย")
        ok(u["other"] == base, f"เปลี่ยนเป็นรุ่นใหม่จากหน้าเว็บและยืนยันเองใน {time.time() - t:.0f} วินาที"); ok(v.out("cat /proc/sys/kernel/random/boot_id") == boot, "Linux ไม่รีบูต")
        v.wait_pool("ok"); smb(v, "ls"); ok(v.out("sha256sum /srv/tinynas/docs/big.bin").split()[0] == h, "ไฟล์ ผู้ใช้ และแชร์อยู่ครบ")
        reboot(v, 0); ok(settled(v, base + "-good")["other"] == base, "รีบูตแล้วยังเป็นรุ่นใหม่"); u = switch(v, base, "เรียบร้อย"); ok(u["other"] == base + "-good", "ย้อนกลับรุ่นเดิมด้วยปุ่มได้")
        ok(not v.sh("ls /opt/tinynas/tr*", check=False)[1].startswith("/opt"), "ไม่มีเครื่องหมายทดลองค้าง")

    def update11(v):
        """0.11.0 เป็นรุ่นแรกที่อัปเดตจากหน้าเว็บได้ จึงต้องรับไฟล์ของรุ่นนี้ และย้อนกลับได้"""
        h = ready(v, os.path.join(ROOT, "dist/v0.11.0/tinynas-0.11.0-linux.run")); old = v.get("status")["version"]; new = v.upload(read(RUN)); ok(old == "0.11.0" and new != old, f"0.11.0 รับไฟล์ {new} จากหน้าเว็บ")
        for want, other in ((new, old), (old, new), (new, old)):
            u = switch(v, want, "เรียบร้อย"); v.wait_pool("ok"); smb(v, "ls"); ok(u["other"] == other and v.out("sha256sum /srv/tinynas/docs/big.bin").split()[0] == h, f"เปลี่ยนเป็น {want} แล้วไฟล์ ผู้ใช้ และแชร์อยู่ครบ")

    def updatebad(v):
        """รุ่นที่เปิดไม่ขึ้น รุ่นที่ค้าง ไฟดับกลางการทดลอง และเจ้าของเครื่องปิดไว้"""
        h = ready(v); base = v.get("status")["version"]; good = read(os.path.join(OUT, "test-good.run"))
        v.upload(read(repack(v.work, "crash", "printf '#!/bin/sh\nexit 3\n' > x/bin/nasd", base + "-crash"))); u = switch(v, base, base + "-crash"); ok("ใช้งานไม่ได้" in u["notice"] and u["other"] == base + "-crash", "รุ่นที่เปิดไม่ขึ้น กลับรุ่นเดิมเอง: " + u["notice"])
        v.upload(read(repack(v.work, "hang", "printf '#!/bin/sh\nexec sleep infinity\n' > x/bin/nasd", base + "-hang"))); v.sh("sed -i s/on-active=7min/on-active=15s/ /opt/tinynas/guard.sh"); u = switch(v, base, base + "-hang"); ok(True, "รุ่นที่ค้าง กลับรุ่นเดิมเอง: " + u["notice"])
        v.upload(good); v.post("update/switch", password=PW); until(lambda: v.sh("test -f /opt/tinynas/trying && test $(readlink /opt/tinynas/app) != $(cat /opt/tinynas/trying)", check=False)[0] == 0, "เริ่มทดลอง", 40); v.monitor("system_reset"); time.sleep(5)
        t = time.time()
        while v.sh("systemctl is-system-running --wait", check=False, limit=120)[0] == 255 and time.time() - t < 240: time.sleep(2)
        u = settled(v, base, "ก่อนยืนยัน"); ok(u["other"] == base + "-good", "ไฟดับระหว่างทดลอง กลับรุ่นเดิม: " + u["notice"]); v.wait_pool("ok"); smb(v, "ls")
        ok(switch(v, base + "-good", "เรียบร้อย")["other"] == base, "ลองใหม่แล้วเปลี่ยนได้"); ok(v.out("sha256sum /srv/tinynas/docs/big.bin").split()[0] == h, "ไฟล์อยู่ครบ"); ok(not v.sh("ls /opt/tinynas/tr*", check=False)[1].startswith("/opt"), "ไม่มีเครื่องหมายทดลองค้าง")
        web = lambda: (alive(v), v.post("login", password=PW), v.get("status")["update"]["ok"])[2]
        v.install("--no-web-update"); ok(not web(), "เจ้าของเครื่องปิดการอัปเดตจากหน้าเว็บได้"); refuses("ปิดแล้วส่งไฟล์ไม่ได้", v.upload, b"x"); refuses("ปิดแล้วเปลี่ยนรุ่นไม่ได้", v.post, "update/switch", password=PW)
        v.install(); ok(not web(), "ติดตั้งทับแล้วยังปิดอยู่"); v.install("--web-update"); ok(web(), "เปิดกลับได้")
        v.sh("sh /opt/tinynas/app/uninstall.sh"); left = v.out("ls -d /opt/tinynas /etc/systemd/system/tinynas* 2>/dev/null; systemctl list-units --all --no-legend '*tinynas*' | grep -v '[.]device '", check=False); ok(not left, "ถอนแล้วไม่มีของค้าง " + left)

    def box(v):
        """terminal และปลั๊กอินต้องเห็นแค่ NAS ไม่ใช่ทั้งเครื่อง"""
        v.fwd = [8080, 8081, 9000]; setup(v, [v.disk("a", 900)]); v.post("share", name="เว็บ", users=[]); f = v.work + "/hi.txt"; open(f, "w").write("สวัสดี"); smb(v, f"put {f} hello.txt")
        v.sh("echo ความลับ > /root/secret; echo ความลับ > /home/somchai/secret; chmod 600 /home/somchai/secret"); nas = v.out("id -u tinynas")
        t = Term(v, PW); ok(t.run("id -u; pwd") == nas + "\n/data" and t.run("cat docs/hello.txt") == "สวัสดี", "terminal เปิดได้ที่ /data")
        ok("ส่วนอื่นของ Linux เครื่องนี้ไม่ได้" in urllib.request.urlopen(urllib.request.Request(f"http://{v.addr}:{v.web}/admin/terminal", headers={"Cookie": v.cookie})).read().decode(), "หน้า terminal บอกขอบเขตถูกต้อง")
        c = t.run("grep -E 'CapEff|Seccomp:' /proc/self/status").split(); ok(c == ["CapEff:", "000000000000203b", "Seccomp:", "2"], f"terminal มีสิทธิ์เท่าที่ต้องใช้จัดการไฟล์ {c}")
        t.run("echo จากเชลล์ > docs/a.txt; mkdir docs/d; mv docs/a.txt docs/d/"); ok(t.code == 0 and v.out("stat -c '%u %U' /srv/tinynas/docs/d/a.txt") == nas + " tinynas", "สร้างและย้ายไฟล์ในแชร์ได้")
        smb(v, "del d/a.txt; rmdir d")
        bad = []
        for c in ("cat /host/proc/1/root/root/secret", "ls /host/proc/1", "cat /proc/1/root/host/proc/1/root/root/secret", "ls /proc/1/root/", "cat /proc/1/environ", "mount -t tmpfs x /tmp", "mount -o remount,rw /", "umount /boot", "mknod /tmp/x b 252 0",
                  "ls /dev/vda", "ls /dev/sda", "ls /dev/loop-control", "ls /dev/mem", "head -c1 /proc/kcore | grep .", "echo x > /proc/sys/kernel/core_pattern", "echo x > /proc/sys/vm/drop_caches", "echo x > /x", "echo x > /etc/x", "echo x > /run/x", "echo x > /bin/x",
                  "ls /boot | grep .", "touch /data/x", "ln -s /etc /data/etc", "mv docs/ docs2", "touch /data/.plugins/x", "ls /sys/fs/cgroup | grep .", "chroot /proc/1/root", "cp /bin/busybox docs/b && docs/b", "kill -9 $(pidof systemd)", "ls /home", "nc -U /run/tailscaled.sock"):
            o = t.run(c)
            if t.code == 0: bad.append((c, o[:200]))
        ok(not bad, f"รหัสผู้ดูแล NAS ไม่กลายเป็น root ของเครื่อง {bad}"); t.run("rm -f docs/b")
        v.sh("rm /etc/resolv.conf; echo nameserver 192.0.2.53 > /etc/resolv.conf"); time.sleep(8); ok("192.0.2.53" in t.run("cat /etc/resolv.conf"), "เครื่องเปลี่ยน DNS แล้ว NAS ใช้ตาม"); v.sh("ln -sf ../run/systemd/resolve/stub-resolv.conf /etc/resolv.conf")
        ok(int(t.run("ps | wc -l")) < 25 and "systemd" not in t.run("ps"), "เห็นเฉพาะโปรเซสของ NAS")
        t.run("ln -s /etc docs/etc; ln -s /host/proc/1/root/root docs/root"); r = v.smbc("docs", "ann", U, "cd etc; get passwd /dev/null; cd ../root; get secret /dev/null")
        c = http.client.HTTPConnection(v.addr, v.web, timeout=20); c.request("POST", "/api/files/login", json.dumps(dict(name="ann", password=U)), {"Content-Type": "application/json"}); x = c.getresponse(); x.read(); ck = x.headers["Set-Cookie"].split(";")[0]
        got = []
        for p in ("etc/passwd", "root/secret"):
            c.request("GET", "/api/files/get?" + urllib.parse.urlencode(dict(share="docs", path=p)), headers={"Cookie": ck}); x = c.getresponse(); b = x.read(); got += [p] if x.status == 200 and (b"root:" in b or "ความลับ".encode() in b) else []
        ok(not got and "NT_STATUS" in r[1], f"ลิงก์ในแชร์พาออกไปอ่านไฟล์ของเครื่องไม่ได้ {got}"); t.run("rm docs/etc docs/root")
        boot = v.out("cat /proc/sys/kernel/random/boot_id"); o = t.run("poweroff"); ok(t.code == 1 and "จาก Linux" in o and t.run("busybox poweroff; sleep 2; echo ยังอยู่").endswith("ยังอยู่"), "poweroff ใน terminal ไม่ปิดทั้งเครื่องและ TinyNAS")
        t.type("reboot\r"); time.sleep(4); alive(v); ok(v.out("cat /proc/sys/kernel/random/boot_id") == boot, "reboot ใน terminal เริ่มเฉพาะ TinyNAS")

        v.post("login", password=PW); v.wait_pool("ok"); base = int(v.out("systemctl show -p MemoryCurrent --value tinynas"))
        def view(id): return next(p for p in v.get("status")["plugins"] if p["id"] == id)
        def enable(id, shares, vpn=True, **st):
            v.post("plugin/save", name=id, enabled=True, vpn=vpn, shares=shares, settings=st); return until(lambda: (p := view(id))["state"] == "running" and p, id + " ทำงาน", 40)
        def http_(port, path="/", method="GET", body=None, timeout=30, **h):
            c = http.client.HTTPConnection(v.addr, v.ports[port], timeout=timeout); c.request(method, path, body, h); r = c.getresponse(); return r.status, r.read()
        for n in ("web", "webdav"): v.upload(plugins.tnp(n), path="plugin/upload")
        v.sh("nohup python3 -m http.server 8081 >/dev/null 2>&1 & for i in $(seq 100); do ss -Hltn 'sport = :8081' | grep -q . && exit 0; sleep .3; done; exit 1"); enable("web", [], site="เว็บ")
        v.post("plugin/save", name="webdav", enabled=True, vpn=True, shares=["docs"], settings={}); s = until(lambda: (p := view("webdav"))["state"] not in ("off", "starting") and p, "พอร์ตชน", 40)
        ok(s["state"] != "running" and "8081" in s["detail"] and http_(8081)[1].find(b"Directory listing") > 0, "พอร์ตของปลั๊กอินชนกับโปรแกรมในเครื่อง: บอกเหตุผล และของเดิมยังทำงาน: " + s["detail"])
        v.sh("pkill -f http.server"); until(lambda: view("webdav")["state"] == "running", "พอร์ตว่างแล้วเปิดเอง", 90); ok(True, "พอร์ตว่างแล้วปลั๊กอินเปิดเอง")
        import base64; au = "Basic " + base64.b64encode(f"ann:{U}".encode()).decode()
        ok(until(lambda: http_(8081, "/docs/new.txt", "PUT", b"dav", Authorization=au)[0] in (201, 204), "WebDAV", 20) and v.out("stat -c %U /srv/tinynas/docs/new.txt; cat /srv/tinynas/docs/new.txt") == "tinynas\ndav", "เขียนผ่าน WebDAV เจ้าของไฟล์ถูกต้อง")
        ok("เว็บพร้อมแล้ว" in http_(8080)[1].decode(), "ปลั๊กอินเว็บทำงาน")
        for n, st in (("media", {}), ("sync", {}), ("backup", dict(kind="rest", url="http://10.0.2.2:9/x", user="", secret="", password="vault-password", at="00:00", daily="7", weekly="4", monthly="12", restore="docs"))):
            v.upload(plugins.tnp(n), path="plugin/upload"); enable(n, ["docs"], **st)
        time.sleep(12); st = {n: (view(n)["state"], view(n)["detail"]) for n in ("media", "sync", "backup")}; ok(all(x[0] == "running" for x in st.values()), f"ปลั๊กอินที่ใช้เครือข่ายทำงานในกล่องที่กรอง syscall ได้ {st}")
        for n in st: v.post("plugin/remove", name=n)
        v.upload(plugins.probe(), path="plugin/upload"); enable("probe", ["docs"]); until(lambda: http_(9000)[0] == 401, "ปลั๊กอินร้ายเปิด", 20)
        g = json.loads(until(lambda: (r := http_(9000, Cookie=v.cookie))[0] == 200 and r[1], "ผลการแหกกล่อง"))
        ok(g["broke"] is None and g["uid"] == int(nas) and g["ifaces"] == "lo" and "CapBnd:0000000000000000" in g["caps"] and g["doc"] == "สวัสดี" and len(g["pids"]) <= 2, f"ปลั๊กอินแหกกล่องไม่ได้ {g}")
        n = int(http_(9000, "/fork", Cookie=v.cookie, timeout=90)[1]); ok(n < 512, f"เพดานจำนวนโปรเซสมีผล ({n})")
        try: http_(9000, "/bomb", Cookie=v.cookie)
        except OSError: pass
        s = until(lambda: (p := view("probe"))["state"] == "error" and p, "ถูกฆ่าเพราะแรม", 40); ok("64 MB" in s["detail"], "เพดานแรมมีผลเฉพาะปลั๊กอินนั้น: " + s["detail"])
        v.post("plugin/remove", name="probe"); mem = int(v.out("systemctl show -p MemoryCurrent --value tinynas")); print(f"  แรมของบริการ {base / 1e6:.0f} MB -> {mem / 1e6:.0f} MB เมื่อเปิดสองปลั๊กอิน", flush=True)
        reboot(v, 0); v.post("login", password=PW); v.wait_pool("ok"); until(lambda: view("web")["state"] == view("webdav")["state"] == "running", "ปลั๊กอินหลังรีบูต", 60); ok(True, "รีบูตแล้วปลั๊กอินกลับมาเอง")

    def busy(v):
        """เครื่องที่มี Samba, nginx, LVM และไฟร์วอลล์อยู่ก่อนแล้ว"""
        v.http = 8080; v.fwd = [80]; a, b = v.disk("a", 700), v.disk("b", 400); v.start([a, b])
        v.sh("pvcreate -qq /dev/sdb && vgcreate -qq old /dev/sdb && lvcreate -qq -n data -l 100%FREE old && mkfs.ext4 -q /dev/old/data && mkdir /mnt/lv && mount /dev/old/data /mnt/lv && echo keep > /mnt/lv/x")
        v.sh("nft add table inet mine; nft add chain inet mine c '{ type filter hook input priority 5; }'; nft add rule inet mine c tcp dport 9999 drop; ufw allow 22/tcp; ufw allow 80/tcp; ufw allow 445/tcp; ufw --force enable")
        old = lambda: subprocess.run(["smbclient", "//127.0.0.1/old", "-p", str(v.smb), "-U", "somchai%oldpass1", "-c", "get file.txt -"], capture_output=True, text=True).stdout
        def site():
            c = http.client.HTTPConnection(v.addr, v.ports[80], timeout=20); c.request("GET", "/"); return c.getresponse().read()
        same_ = lambda what: ok("original" in old() and b"original-site" in site() and v.out("cat /mnt/lv/x") == "keep" and "dport 9999 drop" in v.out("nft list table inet mine"), what)
        same_("ก่อนติดตั้ง: Samba, nginx, LVM และกฎไฟร์วอลล์เดิมทำงาน"); etc = v.out(ETC); rules = v.out("nft list ruleset | grep -v counter")
        rc, o = v.install(); print(o); ok(":8080/admin" in o and "Samba" in o and "sudo ufw allow 8080" in o, "ตัวติดตั้งเลือกพอร์ตว่างเอง และบอกเรื่อง Samba กับ ufw")
        try: v.get("state"); ok(False, "ufw ต้องยังกันอยู่")
        except OSError: ok(True, "ไม่แอบเปิดไฟร์วอลล์ของเครื่อง")
        v.sh(re.search(r"sudo (ufw allow .*)", o)[1]); v.post("setup", password=PW); d = {x["name"]: x for x in v.get("status")["disks"]}; ok(d["sdb"]["use"] == "host" and d["sda"]["use"] == "", f"รู้ว่า LVM ใช้ดิสก์อยู่: {d['sdb']['holds']}")
        refuses("ไม่ฟอร์แมตดิสก์ของ LVM", v.post, "pool", disks=v.pick("sdb"), confirm="sdb"); v.sh("umount /mnt/lv"); refuses("แม้ไม่ได้เปิดใช้อยู่", v.post, "pool", disks=v.pick("sdb"), confirm="sdb"); v.sh("mount /dev/old/data /mnt/lv")
        v.post("pool", disks=v.pick("sda"), confirm="sda"); v.post("user", name="ann", password=U); v.post("share", name="docs", users=[]); s = v.get("status")["host"]
        ok("445" in s["smb"], "หน้าผู้ดูแลบอกว่า Samba ใช้พอร์ตอยู่: " + s["smb"]); same_("ติดตั้งแล้วของเดิมทำงานเหมือนเดิม")
        v.sh("systemctl stop smbd"); t = time.time(); smb(v, "ls", limit=60); ok(not v.get("status")["host"]["smb"], f"หยุด Samba แล้ว SMB ของ NAS เปิดเองใน {time.time() - t:.0f} วินาที")
        v.sh("ip netns add out; ip link add o0 type veth peer name o1 netns out; ip addr add 8.8.4.1/24 dev o0; ip link set o0 up; ip -n out addr add 8.8.4.2/24 dev o1; ip -n out link set o1 up")
        far = lambda p, a="8.8.4.1": v.sh(f"ip netns exec out timeout 4 bash -c 'exec 3<>/dev/tcp/{a}/{p}'", check=False)[0] == 0
        ok(far(80) and not far(8080) and not far(445) and not far(443), "คนนอกบ้านเข้า NAS ไม่ได้ แต่เว็บเดิมของเครื่องยังเปิดให้เขาเหมือนเดิม")
        v.sh("nft flush ruleset"); time.sleep(8); ok("table ip tinynas" in v.out("nft list tables") and not far(8080), "โปรแกรมอื่นล้างไฟร์วอลล์แล้ว กฎของ NAS กลับมาเอง")
        v.sh("ufw reload; nft add table inet mine; nft add chain inet mine c '{ type filter hook input priority 5; }'; nft add rule inet mine c tcp dport 9999 drop; ip netns del out")
        print(v.out("sh /opt/tinynas/app/uninstall.sh; systemctl start smbd")); time.sleep(2); same_("ถอนแล้ว Samba, nginx, LVM และไฟร์วอลล์เดิมยังทำงาน")
        ok("tinynas" not in v.out("nft list tables"), "กฎไฟร์วอลล์ของ NAS หายไปหมด"); v.sh("ufw delete allow 8080,8443,445/tcp >/dev/null 2>&1; ufw delete allow 8080,443,445/tcp >/dev/null 2>&1", check=False); same(v.out(ETC), etc, "ไฟล์ใน /etc เหมือนก่อนติดตั้งทุกไฟล์")

    def vpn_(v, own):
        """own = เครื่องมี Tailscale ของตัวเองอยู่ก่อน"""
        from tailnet import Tailnet, BIN
        net = Tailnet(v.work + "/net"); f, h = blob(v.work, 5); peers = v.release == "noble"
        try:
            v.start([v.disk("a", 700)])
            v.install(); v.post("setup", password=PW); v.post("pool", disks=v.pick("sda"), confirm="sda")
            for u in ("ann", "bob"): v.post("user", name=u, password=U)
            v.post("share", name="docs", users=[]); smb(v, f"put {f} big.bin")
            st = lambda: v.get("status")["vpn"]
            if own:  # ลงทีหลัง TinyNAS ส่วนแบบมีอยู่ก่อนตรวจตอนรีบูต
                ok(st()["state"] == "off", "ยังไม่มี Tailscale ในเครื่อง VPN ปิดอยู่")
                pid = v.out("systemctl show -p MainPID --value tinynas")
                for n in ("tailscale", "tailscaled"): v.send(BIN + n, "/tmp/" + n)
                k = net.hs("preauthkeys", "create", "-u", str(net.uid))["key"]
                v.sh(f"""install -m 755 /tmp/tailscale /usr/bin/; install -m 755 /tmp/tailscaled /usr/sbin/
printf '[Service]\nExecStart=/usr/sbin/tailscaled --no-logs-no-support --state=/var/lib/tailscale/tailscaled.state --socket=/run/tailscale/tailscaled.sock\nRuntimeDirectory=tailscale\nStateDirectory=tailscale\nType=notify\n[Install]\nWantedBy=multi-user.target\n' > /etc/systemd/system/tailscaled.service
systemctl enable -q --now tailscaled; tailscale up --login-server {net.url} --authkey {k} --hostname mypc""")
                until(lambda: v.out("systemctl show -p MainPID --value tinynas") != pid, "TinyNAS เห็นว่ามี Tailscale แล้วเริ่มใหม่เอง"); alive(v); v.post("login", password=PW); v.wait_pool("ok")
                s = until(lambda: (x := st())["state"] == "on" and x, "เห็น Tailscale ของเครื่อง", 60); ok(s["host"] and s["name"].startswith("mypc"), f"ใช้ Tailscale ที่มีอยู่แล้ว {s['ip']}")
                refuses("ไม่ไปปิด Tailscale ของเครื่อง", v.post, "vpn", enabled=False); refuses("ไม่ออกจากบัญชีของเครื่อง", v.post, "vpn/logout"); ok(v.out("pgrep -c tailscaled") == "1", "ไม่เปิด tailscaled ซ้อน")
            else:
                ok(st()["state"] == "off", "เริ่มต้น VPN ปิดอยู่"); v.post("vpn", enabled=True, server=net.url); s = until(lambda: (x := st()).get("url") and x, "ลิงก์เข้าสู่ระบบ"); net.approve(s["url"]); s = until(lambda: (x := st())["state"] == "on" and x, "VPN เชื่อมต่อ")
            ip = s["ip"]; web, sm, ssh = net.forward(ip, 80), net.forward(ip, 445), net.forward(ip, 22)
            def web_ok():
                try:
                    c = http.client.HTTPConnection("127.0.0.1", web, timeout=15); c.request("GET", "/api/state"); return c.getresponse().status == 200
                except (OSError, http.client.HTTPException): return False
            until(web_ok, "หน้าเว็บผ่าน VPN", 90); ok(True, "เปิดหน้าเว็บผ่าน VPN ได้")
            def banner():
                import socket
                try: s_ = socket.create_connection(("127.0.0.1", ssh), 15); s_.settimeout(15); return s_.recv(20).startswith(b"SSH")
                except OSError: return False
            ok(banner() == own, "SSH ของเครื่องผ่าน VPN เดิมยังใช้ได้" if own else "VPN ของ NAS ไม่เปิดทางไปถึง SSH ของเครื่อง")
            get = lambda u: (v.smbc("docs", u, U, f"get big.bin {v.work}/got", sm)[0] == 0 and sha(v.work + "/got") == h)
            ok(not get("ann") and not get("bob"), "ยังไม่ได้ให้สิทธิ์ เข้า SMB ผ่าน VPN ไม่ได้")
            v.post("user/vpn", name="ann", enabled=True); time.sleep(2)
            if peers: ok(until(lambda: get("ann"), "SMB ผ่าน VPN", 60) and not get("bob"), "SMB ผ่าน VPN เข้าได้เฉพาะคนที่มีสิทธิ์")
            else: ok(not get("ann") and not v.get("status")["host"]["smbvpn"], "เคอร์เนลนี้แยกคนไม่ได้ จึงยังไม่เปิด SMB ผ่าน VPN และหน้าผู้ดูแลบอก")
            v.post("user/vpn", name="bob", enabled=True); time.sleep(2); ok(until(lambda: get("ann"), "SMB ผ่าน VPN", 60) and get("bob") and v.get("status")["host"]["smbvpn"], "ทุกคนมีสิทธิ์แล้ว SMB ผ่าน VPN ใช้ได้ทุกเคอร์เนล")
            v.post("user/vpn", name="bob", enabled=False); time.sleep(3); ok(not get("bob") and get("ann") == peers, "ถอนสิทธิ์แล้วมีผล")
            reboot(v, 0); v.post("login", password=PW); v.wait_pool("ok"); until(web_ok, "VPN หลังรีบูต", 90); ok(True, "รีบูตเครื่องแล้ว VPN กลับมาเอง")
            r, dns = v.out("ip rule; ip route show table 52"), v.out("cat /etc/resolv.conf"); print(v.out("sh /opt/tinynas/app/uninstall.sh"))
            if own: ok(v.out("tailscale ip -4") == ip and banner(), "ถอนแล้ว Tailscale ของเครื่องยังต่ออยู่")
            else: left = v.out("ip rule | grep 52; ip route show table 52; ip link show tailscale0 2>/dev/null; command -v nft >/dev/null && nft list ruleset", check=False); ok(not left, "ถอนแล้วไม่มีเส้นทาง อุปกรณ์ หรือกฎของ VPN ค้าง " + left)
        finally: net.close()

    def ui(v):
        """หน้าผู้ดูแลจริงในเบราว์เซอร์ บนเครื่องที่ใช้พื้นที่ว่าง"""
        v.start([v.disk("a", 700)]); v.install("--port", "80"); shots = os.environ.get("SHOTS") or os.path.join(OUT, "shots"); os.makedirs(shots, exist_ok=True)
        r = subprocess.run(["node", os.path.join(ROOT, "test/hosted_ui.js"), f"http://127.0.0.1:{v.web}", PW, shots], timeout=240, capture_output=True, text=True); print(r.stdout, flush=True); ok(r.returncode == 0, "ตั้งค่าครั้งแรกในเบราว์เซอร์ " + r.stderr[-1500:])
        admin_ui(f"http://127.0.0.1:{v.web}", "test-good.run")

    def of(rel, f):
        g = lambda v: f(v); g.release = rel; return g
    return {"linuxdisk": of("noble", disk), "linuxdisk26": of("resolute", disk), "linuxfile": of("noble", file), "linuxfile26": of("resolute", file), "linuxbox": of("noble", box), "linuxbox26": of("resolute", box),
            "linuxbusy": of("busy", busy), "linuxvpn": of("noble", lambda v: vpn_(v, False)), "linuxvpn26": of("resolute", lambda v: vpn_(v, False)),
            "linuxvpnhost": of("noble", lambda v: vpn_(v, True)), "linuxui": of("resolute", ui), "linuxupdate": of("noble", update), "linuxupdate11": of("noble", update11), "linuxupdate26": of("resolute", update), "linuxupdatebad": of("noble", updatebad), "linuxupdatebad26": of("resolute", updatebad)}
