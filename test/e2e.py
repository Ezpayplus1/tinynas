"""ทดสอบอิมเมจจริงใน QEMU:  python3 test/e2e.py [ชื่อชุด ...]   ไม่ใส่ชื่อ = ทุกชุดพร้อมกัน"""
import hashlib, http.client, http.server, json, os, shutil, socket, subprocess, sys, tempfile, threading, time, urllib.parse, urllib.request
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from vm import VM, OUT, ROOT

PW, U = "admin-pass-1", "user-pass-1"

def ok(cond, what):
    if not cond: raise AssertionError(what)
    print(f"  ผ่าน [{sys.argv[1]}] {what}", flush=True)

def refuses(what, f, *a, **k):
    try: f(*a, **k)
    except ValueError: return ok(True, what)
    ok(False, what)

def blob(work, mb, name="big.bin"):
    p = os.path.join(work, name)
    with open(p, "wb") as f: f.write(os.urandom(mb << 20))
    return p, hashlib.sha256(open(p, "rb").read()).hexdigest()

def smb_ready(v, share="docs", limit=15):
    """พูลขึ้นสถานะ ok ก่อน SMB เริ่มรับการเชื่อมต่อเล็กน้อย"""
    t = time.time()
    while v.smbc(share, "ann", U, "ls")[0]:
        if time.time() - t > limit: raise AssertionError("SMB ไม่เปิด")
        time.sleep(.5)

def put(v, share, cmd):
    code, out = v.smbc(share, "ann", U, cmd)
    if code or "putting file" not in out: raise AssertionError("เขียนไฟล์ไม่สำเร็จ: " + out)

def fetch(v, share, name, user="ann", pw=U):
    out = os.path.join(v.work, "got"); open(out, "wb").close()
    v.smbc(share, user, pw, f'get "{name}" {out}')
    return hashlib.sha256(open(out, "rb").read()).hexdigest()

def make(v, disks, names):
    v.start(disks); v.post("setup", password=PW)
    v.post("pool", disks=v.pick(*names), confirm=" ".join(names))
    v.post("user", name="ann", password=U); v.post("share", name="docs", users=[])

def access(v):
    a, b = v.disk("a"), v.disk("b")
    v.start([a, b])
    refuses("ใช้ API ไม่ได้ก่อนเข้าสู่ระบบ", v.get, "status")
    v.post("setup", password=PW)
    refuses("ตั้งรหัสผู้ดูแลซ้ำไม่ได้", v.post, "setup", password="attacker-1")
    refuses("พิมพ์ยืนยันผิด ไม่ฟอร์แมต", v.post, "pool", disks=v.pick("sda", "sdb"), confirm="sda")
    refuses("ฟอร์แมต USB บูตไม่ได้", v.post, "pool", disks=v.pick("sdc"), confirm="sdc")
    ok(open(a, "rb").read(1 << 20).count(0) == 1 << 20, "ดิสก์ยังไม่ถูกแตะหลังคำสั่งที่ถูกปฏิเสธ")
    v.post("pool", disks=v.pick("sda", "sdb"), confirm="sda sdb")
    p = v.get("status")["pool"]; ok(p["raid"] == "raid1" and p["spare"] == 1, "สองลูกไม่ระบุแบบ ได้ RAID 1 สองสำเนา")
    refuses("สร้างพูลทับพูลที่ใช้อยู่ไม่ได้", v.post, "pool", disks=v.pick("sda"), confirm="sda")
    v.post("user", name="ann", password=U); v.post("user", name="bob", password=U + "b")
    v.post("share", name="รูปครอบครัว", users=[]); v.post("share", name="ann-only", users=["ann"])
    f, h = blob(v.work, 20)
    put(v, "รูปครอบครัว", f'put {f} "วันหยุด.bin"')
    ok(fetch(v, "รูปครอบครัว", "วันหยุด.bin", "bob", U + "b") == h, "ไฟล์ 20 MB และชื่อไทยไปกลับตรงกัน คนละผู้ใช้")
    ok(v.smbc("ann-only", "ann", U, "ls")[0] == 0, "เจ้าของเข้าแชร์ส่วนตัวได้")
    ok(v.smbc("ann-only", "bob", U + "b", "ls")[0] != 0, "คนอื่นเข้าแชร์ส่วนตัวไม่ได้")
    ok(v.smbc("รูปครอบครัว", "ann", "wrong-pass", "ls")[0] != 0, "รหัสผิดเข้าไม่ได้")
    ok(v.smbc("รูปครอบครัว", "", "", "ls")[0] != 0 and v.smbc("รูปครอบครัว", "ghost", "x", "ls")[0] != 0, "ไม่มีบัญชีเข้าไม่ได้")
    refuses("ลบคนสุดท้ายของแชร์ไม่ได้", v.post, "user/delete", name="ann")
    v.post("user", name="ann", password="changed-pass")
    ok(v.smbc("ann-only", "ann", U, "ls")[0] != 0 and v.smbc("ann-only", "ann", "changed-pass", "ls")[0] == 0, "เปลี่ยนรหัสแล้วรหัสเก่าใช้ไม่ได้")
    v.post("user/delete", name="bob")
    ok(v.smbc("รูปครอบครัว", "bob", U + "b", "ls")[0] != 0, "ลบผู้ใช้แล้วเข้าไม่ได้")
    v.post("share/delete", name="ann-only")
    ok(v.smbc("ann-only", "ann", "changed-pass", "ls")[0] != 0, "เลิกแชร์แล้วเข้าไม่ได้")
    time.sleep(8)
    m = v.get("status")["mem_used"] / 1e6
    print(f"  แรมตอนว่าง พูลและ SMB เปิดอยู่: {m:.0f} MB")
    ok(m <= 100, "แรมตอนว่างไม่เกิน 100 MB")

def rot(v):
    a, b = v.disk("a"), v.disk("b")
    make(v, [a, b], ["sda", "sdb"])
    f, h = blob(v.work, 30); put(v, "docs", f"put {f} big.bin")
    v.post("power", action="off"); v.wait_off()
    ok(True, "ปิดเครื่องจากหน้าเว็บ")
    # Btrfs เลือกลูกที่อ่านตามเลข process จึงทำเสียทั้งสองลูกคนละตำแหน่ง อ่านลูกไหนก็ต้องเจอ
    chunk = open(f, "rb").read(65536)
    for disk, skip in ((a, 0), (b, 32 << 10)):
        raw = open(disk, "rb").read(); i = raw.find(chunk); del raw
        if i <= 0: raise AssertionError("ไม่พบเนื้อไฟล์ในดิสก์")
        with open(disk, "r+b") as d:
            d.seek(i + skip)
            for _ in range(64): d.write(os.urandom(4096)); d.seek(60 << 10, 1)
    v.start([a, b]); v.post("login", password=PW); v.wait_pool("ok"); smb_ready(v)
    ok(all(fetch(v, "docs", "big.bin") == h for _ in range(3)), "ข้อมูลเสียทั้งสองลูกคนละจุด แต่อ่านไฟล์ได้ถูกต้อง")
    n = v.get("status")["pool"]["errors"]; ok(n > 0, f"หน้าเว็บนับข้อผิดพลาดของดิสก์ ({n})")

def degraded(v):
    a, b, c = v.windows_disk("a"), v.disk("b"), v.windows_disk("c")
    make(v, [a, b], ["sda", "sdb"])
    f, h = blob(v.work, 40); put(v, "docs", f"put {f} big.bin")
    v.post("power", action="off"); v.wait_off()
    v.start([b, c], slow=c); v.post("login", password=PW)
    ok(v.wait_pool("degraded")["state"] == "degraded", "ดิสก์หายหนึ่งลูกยังบูตได้และเตือน"); smb_ready(v)
    ok(fetch(v, "docs", "big.bin") == h, "อ่านไฟล์ได้ครบจากลูกที่เหลือ")
    v.smbc("docs", "ann", U, f"put {f} new.bin")
    ok("new.bin" not in v.smbc("docs", "ann", U, "ls")[1], "ไม่รับเขียนระหว่างขาดสำเนา")
    ds = v.get("status")["disks"]; print("  ชื่อดิสก์:", [(d["name"], d.get("use"), d["size"]) for d in ds], flush=True)
    new = next(d["name"] for d in ds if not d.get("use"))  # USB อาจได้ชื่อก่อนดิสก์ตัวช้า
    v.post("pool/replace", disks=v.pick(new), confirm=new)
    time.sleep(5); p = v.get("status")["pool"]
    ok(p["state"] == "rebuilding", f"กำลังคัดลอก {p.get('progress')}")
    v.kill()
    v.start([b, c]); v.post("login", password=PW); v.wait_pool("ok"); smb_ready(v)
    ok(True, "ไฟดับกลางการคัดลอก บูตใหม่แล้วทำต่อจนเสร็จ")
    put(v, "docs", f"put {f} new.bin")
    v.post("power", action="off"); v.wait_off()
    v.start([c]); v.post("login", password=PW); v.wait_pool("degraded"); smb_ready(v)
    ok(fetch(v, "docs", "big.bin") == h and fetch(v, "docs", "new.bin") == h, "ดิสก์ใหม่ลูกเดียวมีข้อมูลครบ")
    ok(all(not any(open(d, "rb").read(512)) for d in (a, c)), "ตารางพาร์ทิชันเดิมไม่ค้าง ทั้งตอนสร้างและตอนเปลี่ยนดิสก์")

def raid_done(v, want, limit=240):
    t = time.time(); seen = set()
    while time.time() - t < limit:
        p = v.get("status")["pool"]; seen.add(p.get("progress", ""))
        if p["state"] == "ok" and not p["busy"]:
            if p["raid"] == want and not p.get("note"): return seen
            raise AssertionError(f"จัดข้อมูลจบแต่ไม่ได้ {want}: {p}")
        time.sleep(1)
    raise AssertionError(f"จัดข้อมูลไม่จบ: {p}")

def back(v, *states, disks=None):
    """เปิดเครื่องอีกครั้งแล้วรอพูล"""
    if disks: v.start(disks)
    v.post("login", password=PW); p = v.wait_pool(*states); smb_ready(v, limit=30); return p

def raid(v):
    """เริ่มจากดิสก์เดียว เพิ่มดิสก์และเปลี่ยนแบบโดยไม่ล้างข้อมูล รีบูตและไฟดับระหว่างแปลง แล้วเสียสองลูกพร้อมกัน"""
    a, b, c, d = (v.disk(x, 1500) for x in "abcd"); make(v, [a, b, c, d], ["sda"]); f, h = blob(v.work, 150); put(v, "docs", f"put {f} big.bin")
    p = v.get("status")["pool"]; ok(p["raid"] == "single" and p["spare"] == 0, "ดิสก์เดียว ไม่มีสำเนา")
    refuses("RAID 1 ต้องมีสองลูก", v.post, "pool/raid", raid="raid1"); refuses("ไม่รับ RAID 5", v.post, "pool/raid", raid="raid5", disks=v.pick("sdb", "sdc"), confirm="sdb sdc")
    refuses("เพิ่มดิสก์ต้องพิมพ์ยืนยัน", v.post, "pool/raid", raid="raid1", disks=v.pick("sdb"), confirm="sda"); refuses("เพิ่ม USB บูตไม่ได้", v.post, "pool/raid", raid="raid1", disks=v.pick("sde"), confirm="sde"); refuses("เพิ่มดิสก์ที่อยู่ในพูลแล้วไม่ได้", v.post, "pool/raid", raid="raid1", disks=v.pick("sda"), confirm="sda")
    t = v.get("status")["pool"]["total"]; v.post("pool/raid", raid="raid1", disks=v.pick("sdb"), confirm="sdb"); ok(v.get("status")["pool"]["busy"], "กำลังจัดข้อมูล"); smb_ready(v); refuses("สั่งซ้อนไม่ได้", v.post, "pool/raid", raid="raid0")
    print("  ความคืบหน้าที่เห็น", raid_done(v, "raid1")); p = v.get("status")["pool"]; ok(p["spare"] == 1 and abs(p["total"] - t) < t * .1 and fetch(v, "docs", "big.bin") == h, "ดิสก์เดียวกลายเป็น RAID 1 ไฟล์อยู่ครบ")
    v.post("pool/raid", raid="raid10", disks=v.pick("sdc", "sdd"), confirm="sdc sdd"); time.sleep(3); busy = v.get("status")["pool"]; v.post("power", action="reboot"); v.wait_up(); back(v, "ok"); print("  ตอนสั่งรีบูต", busy)
    raid_done(v, "raid10"); ok(fetch(v, "docs", "big.bin") == h and v.get("status")["pool"]["total"] > t * 1.8, "รีบูตระหว่างจัดเป็น RAID 10 สี่ลูก แล้วทำต่อเองจนเสร็จ ได้พื้นที่เพิ่ม")
    v.post("pool/raid", raid="raid1c3"); time.sleep(4); print("  ตอนไฟดับ", v.get("status")["pool"]); v.kill(); back(v, "ok", disks=[a, b, c, d]); raid_done(v, "raid1c3")
    ok(v.get("status")["pool"]["spare"] == 2 and fetch(v, "docs", "big.bin") == h, "ไฟดับระหว่างแปลงเป็นสามสำเนา แล้วทำต่อเองจนเสร็จ")
    v.post("power", action="off"); v.wait_off(); e, g = v.disk("e", 1700), v.disk("g", 1700); p = back(v, "degraded", disks=[b, d, e, g]); p = v.get("status")["pool"]
    ok(p["fixable"] and p["spare"] == 0 and "2 ลูก" in p["detail"], "เสียสองลูกพร้อมกัน: " + p["detail"]); ok(fetch(v, "docs", "big.bin") == h, "อ่านไฟล์ได้ครบ")
    free = [x["name"] for x in v.get("status")["disks"] if not x.get("use")]; v.post("pool/replace", disks=v.pick(free[0]), confirm=free[0]); t = time.time()
    while v.get("status")["pool"]["state"] == "rebuilding" and time.time() - t < 200: time.sleep(1)
    p = v.get("status")["pool"]; ok(p["state"] == "degraded" and p["fixable"] and "1 ลูก" in p["detail"], f"เปลี่ยนลูกแรกแล้ว ยังเตือนว่าขาดอีกลูก {p}"); smb_ready(v); v.smbc("docs", "ann", U, f"put {f} no.bin"); ok("no.bin" not in v.smbc("docs", "ann", U, "ls")[1], "ยังไม่รับเขียน")
    v.post("pool/replace", disks=v.pick(free[1]), confirm=free[1]); v.wait_pool("ok", limit=200); raid_done(v, "raid1c3"); smb_ready(v); ok(v.get("status")["pool"]["spare"] == 2 and fetch(v, "docs", "big.bin") == h, "เปลี่ยนครบสองลูก กลับมาสามสำเนา"); put(v, "docs", f"put {f} new.bin")
    v.post("power", action="off"); v.wait_off(); back(v, "degraded", disks=[e, g]); ok(fetch(v, "docs", "big.bin") == h and fetch(v, "docs", "new.bin") == h, "ดิสก์ใหม่สองลูกมีข้อมูลครบ")

def admin_ui(url, file, *more):
    shots = os.environ.get("SHOTS") or os.path.join(OUT, "shots"); os.makedirs(shots, exist_ok=True)
    r = subprocess.run(["node", os.path.join(ROOT, "test/admin_ui.js"), url, PW, os.path.join(OUT, file), shots, *more], timeout=600, capture_output=True, text=True); print(r.stdout, flush=True); ok(r.returncode == 0, "อัปเดตและย้อนรุ่นในเบราว์เซอร์ " + r.stderr[-1500:])

def raidui(v):
    """เลือก RAID เปลี่ยน RAID อัปเดต และย้อนรุ่นในเบราว์เซอร์"""
    v.start([v.disk(x) for x in "abcd"]); v.post("setup", password=PW); admin_ui(f"http://127.0.0.1:{v.web}", "test-good.update", "raid"); v.post("login", password=PW); ok(v.get("status")["pool"]["raid"] == "raid10", "ยังเป็น RAID 10 หลังเปลี่ยนรุ่นสองครั้ง")

def raidfull(v):
    """เพิ่มดิสก์เพราะที่เกือบเต็ม: ดิสก์เดิมไม่เหลือที่ว่างให้แปลง ต้องขยับข้อมูลไปลูกใหม่ก่อน"""
    ds = [v.disk(x, 1500) for x in "abcde"]; v.start(ds); v.post("setup", password=PW); v.post("pool", raid="raid1", disks=v.pick("sda", "sdb"), confirm="sda sdb"); v.post("user", name="ann", password=U); v.post("share", name="docs", users=[]); v.wait_pool("ok"); smb_ready(v)
    f, h = blob(v.work, 100); n = 10; [put(v, "docs", f"put {f} f{i}.bin") for i in range(n)]
    p = until(lambda: (p := v.get("status")["pool"])["free"] < 350e6 and p, "เขียนลงดิสก์ครบ", 60)
    keep = list(range(n)); same = lambda: all(fetch(v, "docs", f"f{i}.bin") == h for i in keep); ok(True, f"ใส่ {n} ไฟล์จนเหลือ {p['free'] / 1e6:.0f} จาก {p['total'] / 1e6:.0f} MB")
    def settle():
        while (q := v.get("status")["pool"])["busy"]: time.sleep(1)
        return q
    v.post("pool/raid", raid="raid1", disks=v.pick("sdc"), confirm="sdc"); q = settle(); note = q.get("note", "")
    if note:  # ดิสก์จำลองเล็กจนไม่เหลือที่พอให้ขยับแม้แต่ก้อนเดียว
        ok("ลบไฟล์หรือจุดกู้คืน" in note and same(), "เต็มจนขยับไม่ได้ บอกทางแก้: " + note)
        v.post("power", action="reboot"); v.wait_up(); back(v, "ok"); settle(); [v.smbc("docs", "ann", U, f"del f{i}.bin") for i in (1, 4, 7)]; [keep.remove(i) for i in (1, 4, 7)]
        v.post("snapshot/delete", snap="all"); time.sleep(35); v.post("pool/raid", raid="raid1"); q = settle(); ok(not q.get("note") and same(), f"ลบสามไฟล์แล้วสั่งซ้ำได้ {q.get('note', '')}")
    ok(q["free"] > q["total"] * .35, f"เพิ่มหนึ่งลูกเข้า RAID 1 ที่เกือบเต็ม ว่าง {p['free'] / 1e6:.0f} -> {q['free'] / 1e6:.0f} จาก {q['total'] / 1e6:.0f} MB")
    v.post("pool/raid", raid="raid10", disks=v.pick("sdd", "sde"), confirm="sdd sde"); raid_done(v, "raid10"); ok(same(), "เพิ่มอีกสองลูกแล้วเปลี่ยนเป็น RAID 10 ไฟล์อยู่ครบ")
    refuses("สั่งซ้ำแบบเดิมที่เสร็จแล้ว", v.post, "pool/raid", raid="raid10")

def raidbad(v):
    """แบบไม่มีสำเนา: พื้นที่ไม่พอแปลง ดิสก์หาย แล้วเริ่มใหม่"""
    a, b, c, d = (v.disk(x) for x in "abcd"); v.start([a, b, c]); v.post("setup", password=PW)
    refuses("RAID 10 ต้องมีสี่ลูก", v.post, "pool", raid="raid10", disks=v.pick("sda", "sdb", "sdc"), confirm="sda sdb sdc"); ok(not any(open(a, "rb").read(1 << 20)), "คำสั่งที่ถูกปฏิเสธไม่แตะดิสก์")
    v.post("pool", raid="raid0", disks=v.pick("sda", "sdb"), confirm="sda sdb"); v.post("user", name="ann", password=U); v.post("share", name="docs", users=[]); p = v.get("status")["pool"]; ok(p["raid"] == "raid0" and p["spare"] == 0 and p["total"] > 1.1e9, "RAID 0 ได้พื้นที่เต็มสองลูก")
    f, h = blob(v.work, 340); [put(v, "docs", f"put {f} big{i}.bin") for i in range(2)]; refuses("ข้อมูล 700 MB แปลงเป็น RAID 1 สองลูกไม่ได้", v.post, "pool/raid", raid="raid1"); ok(v.get("status")["pool"]["raid"] == "raid0", "ยังเป็น RAID 0")
    v.post("power", action="off"); v.wait_off(); back(v, "degraded", disks=[a, d]); p = v.get("status")["pool"]; ok(not p["fixable"] and "ไม่มีสำเนา" in p["detail"], p["detail"]); ok("big1.bin" in v.smbc("docs", "ann", U, "ls")[1], "ยังเห็นรายชื่อไฟล์"); refuses("เปลี่ยนดิสก์ไม่ช่วย จึงไม่รับ", v.post, "pool/replace", disks=v.pick("sdb"), confirm="sdb")
    v.post("pool/forget"); v.wait_up(); v.post("login", password=PW); s = v.get("status"); ok(s["pool"]["state"] == "none" and len(s["shares"]) == 1 and len(s["users"]) == 1 and s["found"], "เลิกใช้แล้วรีบูต ชื่อผู้ใช้และแชร์อยู่ครบ ดิสก์เดิมยังเลือกกลับมาได้")
    v.post("pool", raid="single", disks=v.pick("sda", "sdb"), confirm="sda sdb"); p = v.wait_pool("ok"); ok(p["raid"] == "single" and p["total"] > 1.1e9, "สร้างใหม่แบบรวมพื้นที่"); smb_ready(v); g, k = blob(v.work, 60, "one"); [put(v, "docs", f"put {g} f{i}.bin") for i in range(8)]
    v.post("power", action="off"); v.wait_off(); back(v, "degraded", disks=[a]); n = sum(fetch(v, "docs", f"f{i}.bin") == k for i in range(8)); ok(0 < n < 8, f"ดิสก์หายหนึ่งลูกจากแบบรวมพื้นที่ ยังอ่านได้ {n} จาก 8 ไฟล์")
    v.post("power", action="off"); v.wait_off(); back(v, "ok", disks=[a, d]); ok(all(fetch(v, "docs", f"f{i}.bin") == k for i in range(8)), "เสียบดิสก์เดิมกลับ ได้ครบทุกไฟล์")

def uefi(v):
    v.uefi = True
    a = v.disk("a")
    make(v, [a], ["sda"])
    ok(True, "บูตผ่าน UEFI")
    f, h = blob(v.work, 10); put(v, "docs", f"put {f} big.bin")
    v.monitor("system_powerdown"); v.wait_off()
    ok(True, "กดปุ่มเปิดปิดแล้วปิดเครื่องเอง")
    v.start([a]); v.post("login", password=PW); v.wait_pool("ok"); smb_ready(v)
    ok(fetch(v, "docs", "big.bin") == h, "การตั้งค่า ผู้ใช้ และไฟล์อยู่ครบหลังรีบูต")
    v.post("user", name="bob", password=U); v.kill()
    v.start([a]); v.post("login", password=PW)
    ok("bob" in [u["name"] for u in v.get("status")["users"]], "ไฟดับทันทีหลังบันทึก ค่าไม่หาย")
    v.kill()
    n = VM(v.work + "/new", 512); n.start([a])  # USB ใหม่ ไม่มีการตั้งค่าเดิม
    try:
        n.post("setup", password=PW); s = n.get("status")
        ok(len(s["found"]) == 1 and s["pool"]["state"] == "none", "USB ใหม่มองเห็นพูลเดิม")
        n.post("pool/import", uuid=list(s["found"])[0]); n.post("user", name="ann", password=U); n.post("share", name="docs", users=[])
        ok(fetch(n, "docs", "big.bin") == h, "นำพูลเดิมมาใช้ต่อโดยไม่ฟอร์แมต ไฟล์ครบ")
    finally: n.kill()

def lowmem(v):
    v.mem = 128
    a = v.disk("a"); make(v, [a], ["sda"])
    f, h = blob(v.work, 60); put(v, "docs", f"put {f} big.bin")
    ok(fetch(v, "docs", "big.bin") == h, "เครื่องแรม 128 MB รับส่งไฟล์ 60 MB ได้")
    hd = {"Content-Type": "application/json"}; base = f"http://127.0.0.1:{v.web}/api/files/"
    with urllib.request.urlopen(urllib.request.Request(base + "login", json.dumps(dict(name="ann", password=U)).encode(), hd), timeout=30) as x: ck = x.headers["Set-Cookie"].split(";")[0]
    with urllib.request.urlopen(urllib.request.Request(base + "put?share=docs&path=&name=web.bin", open(f, "rb").read(), {"Content-Type": "application/octet-stream", "Cookie": ck}), timeout=90) as x: x.read()
    with urllib.request.urlopen(urllib.request.Request(base + "get?share=docs&path=web.bin", headers={"Cookie": ck}), timeout=90) as x: ok(hashlib.sha256(x.read()).hexdigest() == h, "เครื่องแรม 128 MB ส่งและโหลด 60 MB ผ่านเว็บไฟล์ได้")
    try: r = "รับได้ รุ่น " + v.upload(bundle("good"))
    except ValueError as e: r = str(e); ok("แรมไม่พอ" in r, "ปฏิเสธเพราะแรมไม่พอ")
    ok(fetch(v, "docs", "big.bin") == h, "ส่งไฟล์อัปเดตเข้าเครื่องแรม 128 MB แล้วเครื่องยังทำงาน: " + r)

def vpn(v):
    from tailnet import Tailnet
    a = v.disk("a"); make(v, [a], ["sda"]); v.post("user", name="bob", password=U)
    v.post("user/vpn", name="ann", enabled=True)
    f, h = blob(v.work, 10); put(v, "docs", f"put {f} big.bin")
    time.sleep(5); base = v.get("status")["mem_used"]
    net = Tailnet(v.work + "/net")
    def wait(state, limit=60):
        t = time.time()
        while (s := v.get("status")["vpn"])["state"] != state or state == "login" and not s.get("url"):
            if time.time() - t > limit: raise AssertionError(f"VPN ค้างที่ {s}")
            time.sleep(.5)
        return s
    def vfetch(user, port):
        out = os.path.join(v.work, "vgot"); open(out, "wb").close()
        v.last = (time.time(), v.smbc("docs", user, U, f"get big.bin {out}", port), os.path.getsize(out))
        return hashlib.sha256(open(out, "rb").read()).hexdigest() == h
    def web_ok(port):
        try:
            with urllib.request.urlopen(f"http://127.0.0.1:{port}/api/state", timeout=15) as r: return r.status == 200
        except OSError: return False
    try:
        refuses("ไม่รับที่อยู่เซิร์ฟเวอร์แปลก", v.post, "vpn", enabled=True, server="file:///etc/passwd")
        v.post("vpn", enabled=True, server=net.url); s = wait("login")
        ok(s["qr"].startswith("data:image/png"), "เปิด VPN แล้วได้ลิงก์และ QR")
        net.approve(s["url"]); s = wait("on"); ip = s["ip"]
        ok(True, f"เชื่อมต่อแล้ว {ip} {s['name']}")
        smb, web = net.forward(ip, 445), net.forward(ip, 80)
        def web_soon(limit=20):  # หลังขึ้นว่าเชื่อมต่อแล้ว สองฝั่งยังใช้เวลาหากันราว 2 วินาที
            t = time.time()
            while not (r := web_ok(web)) and time.time() - t < limit: time.sleep(1)
            return r
        ok(web_soon(), "เปิดหน้าเว็บผ่าน VPN ได้")
        for n in range(1, 5):
            if vfetch("ann", smb): break
            print("  ลองใหม่:", v.last[1][1].strip()[:120], v.last[2])
        else: ok(False, "โหลดไฟล์ผ่าน VPN")
        ok(True, f"ผู้ใช้ที่อนุญาตโหลดไฟล์ 10 MB ผ่าน VPN ตรงกัน (ครั้งที่ {n})")
        def weblogin(n):
            r = urllib.request.Request(f"http://127.0.0.1:{web}/api/files/login", json.dumps(dict(name=n, password=U)).encode(), {"Content-Type": "application/json"})
            try:
                with urllib.request.urlopen(r, timeout=20) as x: return x.status == 200
            except urllib.error.HTTPError: return False
        ok(weblogin("ann") and not weblogin("bob"), "เว็บไฟล์ผ่าน VPN เข้าได้เฉพาะคนที่เปิดสิทธิ์ VPN")
        ok(not vfetch("bob", smb) and fetch(v, "docs", "big.bin", "bob") == h, "ผู้ใช้ที่ไม่ได้อนุญาตเข้าได้เฉพาะในบ้าน")
        time.sleep(5); m = v.get("status")["mem_used"]
        print(f"  แรม: ปิด VPN {base / 1e6:.0f} MB, เปิด VPN {m / 1e6:.0f} MB")
        v.post("user/vpn", name="ann", enabled=False)
        ok(not vfetch("ann", smb), "ถอนสิทธิ์ VPN แล้วเข้าไม่ได้")
        v.post("user/vpn", name="ann", enabled=True)
        v.post("power", action="off"); v.wait_off()
        # เสียบเข้าเครือข่ายที่ใช้ IP สาธารณะ: ในแลนต้องเข้าไม่ได้ แต่ VPN ต้องกลับมาเอง
        v.start([a], net=",net=8.8.8.0/24", wait=False); t = time.time()
        while not web_ok(web):
            if time.time() - t > 80: raise AssertionError("VPN ไม่กลับมาหลังรีบูต")
            time.sleep(1)
        ok(True, "รีบูตแล้ว VPN กลับมาเองโดยไม่ต้องเข้าสู่ระบบใหม่")
        t = time.time()
        while not vfetch("ann", smb) and time.time() - t < 20: time.sleep(1)
        ok(vfetch("ann", smb), "โหลดไฟล์ผ่าน VPN ได้หลังรีบูต")
        ok(not web_ok(v.web) and v.smbc("docs", "ann", U, "ls")[0] != 0, "จาก IP สาธารณะ เข้าเว็บและ SMB ไม่ได้")
        v.kill(); v.start([a]); v.post("login", password=PW); wait("on")
        new = v.get("status")["version"] + "-good"; v.upload(bundle("good")); switch(v); settled(v, new); wait("on")
        t = time.time(); until(lambda: web_ok(web), "หน้าเว็บผ่าน VPN หลังอัปเดต", 60); print(f"  เข้าเว็บผ่าน VPN ได้ใน {time.time() - t:.0f} วินาทีหลังยืนยันรุ่น")
        ok(until(lambda: vfetch("ann", smb), "SMB ผ่าน VPN หลังอัปเดต", 30), "อัปเดตขณะเปิด VPN อยู่ VPN กลับมาก่อนรุ่นใหม่จะถูกยืนยัน")
        v.post("vpn", enabled=False); time.sleep(4); s = v.get("status")
        ok(s["vpn"]["state"] == "off" and not web_ok(web), "ปิด VPN แล้วเข้าผ่าน VPN ไม่ได้")
        ok(s["mem_used"] < base + 12e6, f"ปิด VPN แล้วคืนแรม ({s['mem_used'] / 1e6:.0f} MB)")
        v.post("vpn", enabled=True, server=net.url); wait("on"); v.post("vpn/logout")
        v.post("vpn", enabled=True, server=net.url); s = wait("login")
        ok(True, "ออกจากบัญชีแล้วต้องเข้าสู่ระบบใหม่")
    except BaseException:
        print("SMB ครั้งล่าสุด", getattr(v, "last", None))
        for n in ("client.log", "hs.log"): print(n, open(v.work + "/net/" + n).read()[-1500:])
        raise
    finally: net.close()

class Ntfy:
    """เซิร์ฟเวอร์แจ้งเตือนจำลอง"""
    def __init__(self):
        got = self.got = []; self.down = False; me = self
        class H(http.server.BaseHTTPRequestHandler):
            def do_POST(self):
                b = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                if not me.down: got.append(b)
                self.send_response(500 if me.down else 200); self.end_headers()
            def log_message(self, *a): pass
        self.s = http.server.ThreadingHTTPServer(("0.0.0.0", 0), H); threading.Thread(target=self.s.serve_forever, daemon=True).start()
        self.url = f"http://10.0.2.2:{self.s.server_port}"
    def wait(self, text, limit=100):
        t = time.time()
        while time.time() - t < limit:
            for m in self.got:
                if text in m["title"] + m["message"]: return m
            time.sleep(.5)
        raise AssertionError(f"ไม่ได้รับแจ้งเตือน {text}: {self.got}")

def until(f, what, limit=60):
    t = time.time()
    while not (r := f()):
        if time.time() - t > limit: raise AssertionError("รอนานเกินไป: " + what)
        time.sleep(.5)
    return r

def restore(v):
    a = v.disk("a"); make(v, [a], ["sda"])
    f, h = blob(v.work, 10); g, h2 = blob(v.work, 10, "new.bin")
    put(v, "docs", f'mkdir งาน; put {f} "งาน/ลบ.bin"; put {f} แก้.bin; put {f} "งาน/อยู่.bin"')
    v.post("snapshot/create"); used = v.get("status")["pool"]["free"]
    put(v, "docs", f'del "งาน/ลบ.bin"; put {g} แก้.bin'); time.sleep(2)
    snap = v.get("snapshots")[0]["id"]
    q = lambda **k: "snapshots/browse?" + urllib.parse.urlencode(k)
    st = {e["name"]: e["state"] for e in v.get(q(snap=snap, share="docs", path="งาน"))["entries"]}
    st |= {e["name"]: e["state"] for e in v.get(q(snap=snap, share="docs", path=""))["entries"]}
    ok(st == {"ลบ.bin": "deleted", "อยู่.bin": "same", "แก้.bin": "changed", "งาน": "same"}, "หน้าเว็บบอกได้ว่าไฟล์ไหนถูกลบหรือถูกแก้")
    for k in (dict(snap=snap, share="docs", path="../.."), dict(snap="..", share="docs", path=""), dict(snap=snap, share="..", path=""), dict(snap=snap, share="docs", path="/etc")):
        refuses(f"ไม่ให้ออกนอกแชร์ {k['snap'][:2]} {k['share']} {k['path']}", v.get, q(**k))
    def back(path):
        v.post("snapshot/restore", snap=snap, share="docs", path=path, label="2026-12-24 22.00")
        r = until(lambda: (x := v.get("status")["snaps"]["restore"]) and not x["running"] and x, "กู้คืน")
        if r.get("error"): raise AssertionError(r)
        return r["result"]
    ok(back("งาน/ลบ.bin") == "docs/งาน/ลบ.bin" and fetch(v, "docs", "งาน/ลบ.bin") == h, "ไฟล์ที่ลบกลับมาที่เดิม เนื้อหาตรง")
    copy = back("แก้.bin").split("/", 1)[1]
    ok(copy != "แก้.bin" and fetch(v, "docs", copy) == h and fetch(v, "docs", "แก้.bin") == h2, "ไฟล์ที่แก้ได้สำเนาเก่าข้าง ๆ ไฟล์ปัจจุบันไม่ถูกทับ")
    whole = back("").split("/", 1)[1]
    ok(fetch(v, "docs", whole + "/งาน/อยู่.bin") == h, "กู้ทั้งแชร์ได้")
    put(v, "docs", f'del "งาน/ลบ.bin"; put {g} "งาน/ใหม่.bin"')
    ok(True, "แก้และลบไฟล์ที่กู้มาได้ตามปกติ")
    ok(v.get("status")["pool"]["free"] > used - 45e6, "การกู้คืนไม่กินพื้นที่ซ้ำ")
    ok(v.smbc("docs", "ann", U, "cd ../.snapshots; ls")[1].count(snap) == 0 and v.smbc(".snapshots", "ann", U, "ls")[0] != 0, "จุดกู้คืนเข้าผ่าน SMB ไม่ได้")
    n = len(v.get("snapshots")); v.post("power", action="off"); v.wait_off()
    v.start([a], rtc=3700); v.post("login", password=PW); v.wait_pool("ok")
    until(lambda: len(v.get("snapshots")) == n + 1, "จุดอัตโนมัติ", 100)
    ok(True, "ผ่านไปหนึ่งชั่วโมง ระบบสร้างจุดกู้คืนเอง")
    v.post("power", action="off"); v.wait_off()
    v.start([a], rtc=10 * 366 * 86400); v.post("login", password=PW); v.wait_pool("ok")
    until(lambda: len(v.get("snapshots")) == n + 2, "จุดหลังนาฬิกาเพี้ยน", 100)
    ok(snap in [x["id"] for x in v.get("snapshots")], "นาฬิกาเพี้ยนไป 10 ปี จุดเดิมไม่หาย")
    v.post("snapshot/delete", snap="all"); ok(v.get("snapshots") == [], "ลบจุดกู้คืนทั้งหมดได้")

def care(v):
    a, b, nv = v.disk("a"), v.disk("b"), v.disk("nv")
    n = Ntfy(); make(v, [a, b], ["sda", "sdb"])
    f, h = blob(v.work, 30); put(v, "docs", f"put {f} big.bin"); v.post("power", action="off"); v.wait_off()
    chunk = open(f, "rb").read(65536); raw = open(a, "rb").read(); i = raw.find(chunk); del raw
    ok(i > 0, "พบเนื้อไฟล์ในดิสก์")
    with open(a, "r+b") as d: d.seek(i); d.write(os.urandom(1 << 20))
    v.start([a, b], nvme=nv); v.post("login", password=PW); v.wait_pool("ok")
    v.post("notify", enabled=True, server=n.url); v.post("notify/test")
    m = n.wait("ใช้งานได้", 10); topic = v.get("status")["notify"]["topic"]
    ok(m["topic"] == topic and len(topic) > 30, "ข้อความทดสอบถึงมือถือ หัวข้อเดาไม่ได้")
    until(lambda: v.get("status")["scrub"]["last"][:4] != "0001", "โหลดสถานะการตรวจ", 100)
    def scrub():
        v.post("scrub", action="start")
        return until(lambda: (x := v.get("status")["scrub"]) and not x["running"] and x, "ตรวจข้อมูล")
    s = scrub(); ok(s["corrected"] >= 200 and s["uncorrectable"] == 0, f"ตรวจพบและซ่อมข้อมูลเสีย {s['corrected']} จุด")
    ok(scrub()["corrected"] == 0, "ตรวจซ้ำไม่พบความเสียหายแล้ว")
    n.wait("ข้อผิดพลาด"); ok(True, "แจ้งเตือนข้อผิดพลาดของดิสก์")
    v.post("pool/clearerrors"); ok(v.get("status")["pool"]["errors"] == 0, "ล้างตัวนับได้")
    v.post("health"); x = v.get("status")["health"]
    ok(x["sda"]["level"] == "ok" and x["nvme0n1"]["level"] == "ok", f"อ่าน SMART ได้ทั้ง SATA และ NVMe {x['nvme0n1']}")
    n.down = True; v.monitor("qom-set /machine/peripheral/nv0 smart_critical_warning 4"); v.post("health")
    ok(v.get("status")["health"]["nvme0n1"]["level"] == "fail", "ดิสก์แจ้งว่าจะพัง หน้าเว็บขึ้นเตือน")
    until(lambda: v.get("status")["notify"].get("error"), "รายงานว่าส่งไม่ได้", 20); n.down = False
    m = n.wait("กำลังจะพัง"); ok(m["priority"] == 5, "เซิร์ฟเวอร์แจ้งเตือนล่มแล้วกลับมา ข้อความไม่หาย")
    v.post("power", action="off"); v.wait_off(); n.got.clear()
    v.start([b]); n.wait("ในที่เก็บข้อมูลหายไป"); ok(True, "ดิสก์หายหลังบูต แจ้งเตือนเอง")

def space(v):
    a = v.disk("a", 1500); make(v, [a], ["sda"])
    f, h = blob(v.work, 200); put(v, "docs", f"put {f} old.bin"); v.post("snapshot/create")
    put(v, "docs", f"put {f} x; del old.bin; del x") ; keep = []
    for i in range(3):
        time.sleep(1.1); g, _ = blob(v.work, 1, f"s{i}"); put(v, "docs", f"put {g} s{i}"); v.post("snapshot/create")
    ids = [x["id"] for x in v.get("snapshots")]
    p = v.get("status")["pool"]; g, h2 = blob(v.work, int(p["free"] - p["total"] * .08) >> 20, "live"); put(v, "docs", f"put {g} live.bin")
    p = until(lambda: (x := v.get("status")["pool"]) and x["free"] * 10 < x["total"] and x, "ข้อมูลลงดิสก์"); ok(True, f"พื้นที่เหลือไม่ถึง 10% ({p['free'] >> 20} MB)")
    t = time.time(); seen = []
    def back():
        x = (len(v.get("snapshots")), v.get("status")["pool"]["free"] >> 20)
        if not seen or seen[-1][1:] != x: seen.append((round(time.time() - t),) + x)
        return x[1] << 20 > p["free"] + 150e6
    try: until(back, "คืนพื้นที่", 240)
    finally: print("  (วินาที, จำนวนจุด, ว่าง MB):", seen, "จุดตอนเริ่ม", ids, flush=True)
    now = [x["id"] for x in v.get("snapshots")]
    ok(ids[-1] not in now and set(ids[:3]) <= set(now), "ลบเฉพาะจุดเก่าสุด เก็บสามจุดล่าสุด แล้วพื้นที่คืนจริง")
    ok(fetch(v, "docs", "live.bin") == h2, "ไฟล์ปัจจุบันไม่ถูกกระทบ")

def bundle(kind): return open(os.path.join(OUT, f"test-{kind}.update"), "rb").read()

def short_trial(v, sec):
    cfg = v.usb_cmd("mtype", "::/grub/grub.cfg").replace(b"trial=300", b"trial=%d" % sec)
    v.usb_cmd("mcopy", "-o", "-", "::/grub/grub.cfg", input=cfg)

def settled(v, ver, limit=240):
    """รอจนรุ่นนี้ตอบ และไม่ได้อยู่ระหว่างทดลอง"""
    t = time.time(); last = None
    while time.time() - t < limit:
        try:
            v.post("login", password=PW); s = v.get("status"); last = (s["version"], s["update"])
            if s["version"] == ver and not s["update"]["trial"]: return s["update"]
        except (OSError, ValueError, http.client.HTTPException): pass
        time.sleep(1)
    raise AssertionError(f"ไม่กลับมาเป็นรุ่น {ver}: {last}")

def switch(v): v.post("update/switch", password=PW); time.sleep(4)  # รุ่นที่ไม่มีลายเซ็นต้องใส่รหัส รุ่นที่มีไม่ใช้ช่องนี้

def update(v):
    short_trial(v, 50)
    a = v.disk("a"); make(v, [a], ["sda"]); base = v.get("status")["version"]
    f, h = blob(v.work, 10); put(v, "docs", f"put {f} big.bin")
    good = bundle("good"); bad = bytearray(good); bad[9 << 20] ^= 1
    refuses("ไม่รับไฟล์ที่เพี้ยนหนึ่งบิต", v.upload, bytes(bad))
    refuses("ไม่รับไฟล์ที่มาไม่ครบ", v.upload, good[:12 << 20])
    refuses("ไม่รับไฟล์อื่น", v.upload, os.urandom(1 << 20))
    refuses("ยังไม่มีรุ่นสำรอง เปลี่ยนรุ่นไม่ได้", v.post, "update/switch")
    ok(v.upload(bundle("nosmb")) == base + "-nosmb", "รับรุ่นที่ SMB เสีย (ไฟล์ถูกต้องแต่ทำงานไม่ครบ)")
    switch(v); u = settled(v, base)
    ok("SMB" in u["notice"], "SMB ไม่ขึ้น เครื่องกลับรุ่นเดิมเองและบอกเหตุผล: " + u["notice"])
    v.wait_pool("ok"); smb_ready(v); ok(fetch(v, "docs", "big.bin") == h, "ไฟล์และการตั้งค่าอยู่ครบหลังย้อนรุ่น")
    v.upload(good); switch(v); u = settled(v, base + "-good")
    ok(u["other"] == base and "เรียบร้อย" in u["notice"], "อัปเดตเป็นรุ่นใหม่และยืนยันเอง (BIOS)")
    smb_ready(v); ok(fetch(v, "docs", "big.bin") == h, "รุ่นใหม่เห็นไฟล์เดิม")
    v.post("power", action="off"); v.wait_off(); v.start([a]); settled(v, base + "-good")
    ok(True, "ปิดเปิดใหม่ ยังเป็นรุ่นใหม่")
    switch(v); settled(v, base); ok(True, "ย้อนกลับรุ่นเดิมด้วยปุ่มได้")

def updatebad(v):
    v.uefi = True
    a = v.disk("a"); make(v, [a], ["sda"]); base = v.get("status")["version"]
    v.upload(bundle("panic")); switch(v); u = settled(v, base)
    ok("panic" in open(v.log, errors="replace").read() and base + "-panic" in u["notice"], "รุ่นใหม่ล้มทั้งเคอร์เนล เครื่องกลับรุ่นเดิมเอง (UEFI)")
    t = threading.Thread(target=lambda: quiet(v.upload, bundle("good"))); t.start()
    n = os.stat(v.usb).st_mtime; until(lambda: os.stat(v.usb).st_mtime > n, "เริ่มเขียน USB"); time.sleep(.3); v.kill(); t.join()
    v.start([a]); u = settled(v, base); ok(True, f"ไฟดับระหว่างเขียนรุ่นใหม่ รุ่นเดิมบูตได้ (ช่องสำรอง: {u.get('other')})")
    v.upload(bundle("good")); switch(v)
    def trying():  # ถามสั้น ๆ คำขอที่ส่งไประหว่างรีบูตค้างได้นานจนรุ่นใหม่ยืนยันตัวเองไปก่อน
        c = http.client.HTTPConnection(v.addr, v.web, timeout=2); c.request("GET", "/api/state"); c.getresponse().read(); c.close()
        v.post("login", password=PW); s = v.get("status"); return s["version"] == base + "-good" and s["update"]["trial"]
    until(lambda: quiet(trying), "รุ่นใหม่เริ่มทดลอง", 90); v.kill()
    v.start([a]); u = settled(v, base); ok("ก่อนยืนยัน" in u["notice"], "ไฟดับก่อนยืนยันรุ่นใหม่ กลับรุ่นเดิม")
    switch(v); settled(v, base + "-good"); ok(True, "ลองอีกครั้งแล้วเปลี่ยนรุ่นสำเร็จ (UEFI)")

def quiet(f, *a):
    try: return f(*a)
    except (OSError, ValueError, http.client.HTTPException): return None

def static(v):
    a = v.disk("a"); make(v, [a], ["sda"]); f, h = blob(v.work, 5); put(v, "docs", f"put {f} big.bin")
    want = dict(ip="10.0.2.50/24", gateway="10.0.2.2", dns=["10.0.2.3"])
    refuses("IP ที่เครื่องอื่นใช้อยู่ ไม่รับ", v.post, "net", net=dict(want, ip="10.0.2.3/24"))
    refuses("เราเตอร์ที่ไม่มีอยู่จริง ไม่รับ", v.post, "net", net=dict(want, gateway="10.0.2.77"))
    refuses("เราเตอร์คนละวง ไม่รับ", v.post, "net", net=dict(want, gateway="10.0.9.1"))
    ok(v.get("status")["net"]["config"] == {}, "คำสั่งที่ถูกปฏิเสธไม่เปลี่ยนอะไร")
    ok(v.post("net", net=want)["ip"] == "10.0.2.50", "เริ่มลองใช้ IP คงที่"); t = time.time(); time.sleep(8)
    ok(not quiet(v.get, "status"), "ที่อยู่เดิมปิดแล้ว")
    v.kill(); v.start([a]); v.post("login", password=PW); ok(v.get("status")["net"]["config"] == {}, "ไฟดับก่อนยืนยัน กลับเป็น DHCP")
    v.post("net", net=want); t = time.time(); time.sleep(8); v.swap(); old, v.cookie = v.cookie, ""
    until(lambda: quiet(v.get, "state"), "ที่อยู่ใหม่ตอบ"); time.sleep(1); v.swap(); v.cookie = old  # เปิดหน้าได้แต่ไม่เข้าสู่ระบบ ไม่นับ
    s = until(lambda: quiet(v.get, "status"), "คืนค่าเดิม", 150)
    ok(time.time() - t > 100 and s["net"]["notice"] and s["net"]["config"] == {}, f"ไม่มีใครยืนยัน กลับค่าเดิมเองใน {time.time() - t:.0f} วินาที")
    v.post("net", net=want); time.sleep(5); v.swap(); until(lambda: quiet(v.get, "state"), "ที่อยู่ใหม่ตอบ"); v.post("login", password=PW)
    v.get("status"); s = until(lambda: (x := v.get("status")) and "trial" not in x["net"] and x, "ยืนยัน", 10)
    ok(s["net"]["config"]["ip"] == want["ip"] and s["net"]["ports"][0]["gateway"] == "10.0.2.2", "เข้าสู่ระบบผ่านที่อยู่ใหม่ = ยืนยัน"); time.sleep(1)
    v.post("power", action="off"); v.wait_off(); v.guest = "10.0.2.50"; v.start([a]); v.post("login", password=PW); v.wait_pool("ok"); smb_ready(v)
    ok(fetch(v, "docs", "big.bin") == h, "บูตใหม่ใช้ IP คงที่ทันที เปิดไฟล์ผ่าน SMB ได้")
    r = v.post("net", net={}); ok(r["ip"] == "10.0.2.15", "ขากลับ DHCP บอก IP ใหม่ล่วงหน้า"); time.sleep(5); v.swap()
    until(lambda: quiet(v.get, "state"), "กลับ DHCP"); v.post("login", password=PW); v.get("status"); time.sleep(2)
    ok(v.get("status")["net"]["config"] == {}, "กลับไปใช้ DHCP ได้"); v.post("net", net=want); time.sleep(5); v.swap()
    until(lambda: quiet(v.get, "state"), "IP คงที่อีกครั้ง"); v.post("login", password=PW); v.get("status"); time.sleep(2)
    v.post("power", action="off"); v.wait_off(); v.usb_cmd("mcopy", "-", "::/Reset-Network.txt", input=b"x"); v.guest = "10.0.2.15"
    v.start([a]); v.post("login", password=PW); s = v.get("status")
    ok(s["net"]["config"] == {} and s["users"], "วางไฟล์ reset-network บน USB แล้วกลับเป็น DHCP ผู้ใช้ยังอยู่")
    v.post("power", action="off"); v.wait_off(); ok(b"eset" not in v.usb_cmd("mdir", "-b", "::/"), "ไฟล์ reset-network ถูกลบ ไม่ล้างซ้ำทุกบูต")

def upgrade(v):
    """USB รุ่น 0.3.0 ที่ส่งให้ผู้ใช้จริง → เขียน USB ใหม่แล้วคัดลอกค่าเดิมกลับ"""
    new = v.usb; v.usb = os.path.join(v.work, "old.img")
    subprocess.run(f"gzip -dc {os.path.join(ROOT, 'dist/tinynas-0.3.0.img.gz')} > {v.usb}", shell=True, check=True)
    a = v.disk("a"); make(v, [a], ["sda"]); ok(v.get("status")["version"] == "0.3.0", "เริ่มจาก 0.3.0")
    f, h = blob(v.work, 10); put(v, "docs", f"put {f} big.bin"); v.post("snapshot/create"); v.post("notify", enabled=True, server="http://10.0.2.2:9")
    topic = v.get("status")["notify"]["topic"]; v.post("power", action="off"); v.wait_off()
    cfg = v.usb_cmd("mtype", "::/config.json"); v.usb = new; v.usb_cmd("mcopy", "-", "::/config.json", input=cfg)
    v.start([a]); v.post("login", password=PW); v.wait_pool("ok"); smb_ready(v); s = v.get("status")
    ok(s["version"] != "0.3.0" and fetch(v, "docs", "big.bin") == h and s["snaps"]["count"] >= 1 and s["notify"]["topic"] == topic, "ผู้ใช้ ไฟล์ จุดกู้คืน และหัวข้อแจ้งเตือนอยู่ครบ")

ISO = os.path.join(OUT, "tinynas.iso")

def install(v, name):
    d = next(d for d in v.get("state")["disks"] if d["name"] == name)
    v.post("install", disks=[dict(name=name, seq=d["seq"])], confirm=name)
    refuses("สั่งปิดเครื่องระหว่างติดตั้งไม่ได้", v.post, "power", action="off")
    s = until(lambda: (x := v.get("state")) and x["state"] in ("done", "error") and x, "ติดตั้ง", 120)
    ok(s["state"] == "done", f"ติดตั้งลง {name} และอ่านกลับมาตรงกัน {s['error']}")

def blank_usb(v, mb=200):
    v.usb = os.path.join(v.work, "stick.img")
    with open(v.usb, "wb") as f: f.truncate(mb << 20)

def iso_cd(v, uefi):
    v.uefi = uefi; a = v.disk("a"); make(v, [a], ["sda"]); f, h = blob(v.work, 5); put(v, "docs", f"put {f} big.bin"); v.post("power", action="off"); v.wait_off()
    blank_usb(v); v.start([a], cd=ISO); s = v.get("state")
    ok(s.get("installer") and s["disks"][0]["name"] == "sdb" and not s["disks"][0].get("blocked"), "บูตตัวติดตั้งจาก CD")
    refuses("ไม่ยอมล้างดิสก์ข้อมูลของ TinyNAS", v.post, "install", disks=[dict(name="sda", seq=next(d["seq"] for d in s["disks"] if d["name"] == "sda"))], confirm="sda")
    refuses("ไม่มี API อื่นในโหมดติดตั้ง", v.post, "setup", password=PW)
    install(v, "sdb"); v.post("power", action="off"); v.wait_off(); v.start([a]); v.post("setup", password=PW)
    v.post("pool/import", uuid=list(v.get("status")["found"])[0]); v.post("user", name="ann", password=U); v.post("share", name="docs", users=[])
    smb_ready(v); ok(fetch(v, "docs", "big.bin") == h, "ระบบที่ติดตั้งบูตได้ และเปิดข้อมูลเดิมในดิสก์ได้ครบ")

def iso_usb(v, uefi):
    v.uefi = uefi; blank_usb(v)
    with open(v.usb, "r+b") as f: f.write(open(ISO, "rb").read())
    a = v.disk("a"); v.start([a]); ok(v.get("state").get("installer"), "เขียน ISO ลง USB แล้วบูตตัวติดตั้งได้")
    install(v, "sdb"); v.post("power", action="reboot")
    until(lambda: quiet(lambda: v.get("state").get("setup")), "ระบบที่ติดตั้งทับ USB ตัวเอง", 90)
    v.post("setup", password=PW); v.post("pool", disks=v.pick("sda"), confirm="sda"); v.kill(); v.start([a]); v.post("login", password=PW)
    ok(v.wait_pool("ok"), "ติดตั้งทับ USB ที่บูตอยู่ รีบูตแล้วใช้งานและจำค่าได้")

def isocd(v): iso_cd(v, False)
def isocdefi(v): iso_cd(v, True)
def isousb(v): iso_usb(v, False)
def isousbefi(v): iso_usb(v, True)

def shipped(v, old="0.4.0", more=None, spare=()):
    """อัปเดตจากอิมเมจที่ส่งให้ผู้ใช้จริง"""
    v.usb = os.path.join(v.work, "old.img")
    img = next(p for p in (os.path.join(ROOT, "dist", d, f"tinynas-{old}.img.gz") for d in ("", "v" + old)) if os.path.exists(p))
    subprocess.run(f"gzip -dc {img} > {v.usb}", shell=True, check=True)
    make(v, [v.disk("a", 2500 if spare else 600), *spare], ["sda"]); f, h = blob(v.work, 5); put(v, "docs", f"put {f} big.bin"); ok(v.get("status")["version"] == old, "เริ่มจาก " + old)
    new = v.upload(open(os.path.join(OUT, "tinynas.update"), "rb").read()); switch(v); settled(v, new); smb_ready(v)
    ok(fetch(v, "docs", "big.bin") == h, f"อัปเดตเป็น {new} ผ่านหน้าเว็บ ไฟล์และผู้ใช้ครบ")
    if more: more(new, old)
    switch(v); settled(v, old); ok(True, f"ย้อนกลับ {old} ได้")

def shipped5(v): shipped(v, "0.5.0")
def shipped6(v): shipped(v, "0.6.0")
def shipped7(v): shipped(v, "0.7.0")
def shipped8(v): shipped(v, "0.8.0")
def shipped9(v): shipped(v, "0.9.0", lambda new, old: perms.rollback(v, ok, until, switch, settled, new, old, U))
def shipped10(v):
    """ของใหม่ใน 0.11 (RAID แบบใหม่, Docker) ต้องไม่ทำให้รุ่นเก่าเปิดไม่ขึ้น และกลับมาแล้วใช้ต่อได้"""
    def more(new, old):
        want = fetch(v, "docs", "big.bin"); same = lambda: fetch(v, "docs", "big.bin") == want
        new3 = [d["name"] for d in v.get("status")["disks"] if not d.get("use")]; v.post("pool/raid", raid="raid1c3", disks=v.pick(*new3), confirm=" ".join(new3)); raid_done(v, "raid1c3")
        v.upload(plugins.tnp("docker"), path="plugin/upload"); docker.suites.on(v); docker.suites.ready(v)
        switch(v); settled(v, old); smb_ready(v); p = v.get("status"); d = next(x for x in p["plugins"] if x["id"] == "docker"); print("  Docker ในรุ่นเก่า", {k: d.get(k) for k in ("state", "detail", "report")})
        ok(p["pool"]["state"] == "ok" and same(), f"ย้อนกลับ {old} แล้ว RAID 1 สามสำเนายังเปิดได้"); v.post("user", name="new", password="new-pass-1")
        switch(v); settled(v, new); smb_ready(v); p = v.get("status"); ok(p["pool"]["raid"] == "raid1c3" and same() and len(p["users"]) == 2, "กลับมารุ่นใหม่ ข้อมูลครบ"); docker.suites.ready(v); ok(True, "Docker กลับมาทำงานเอง")
    v.mem, v.fwd = 2048, [8200]; shipped(v, "0.10.0", more, [v.disk(x, 2500) for x in "bcd"])

def shipped11(v):
    """ปลั๊กอินเว็บรุ่นเดิมอัปเดตเป็นรุ่นที่เปิดสาธารณะได้โดยไม่ต้องตั้งใหม่ และย้อนรุ่นแล้วยังทำงาน"""
    def more(new, old):
        web = lambda: next(p for p in v.get("status")["plugins"] if p["id"] == "web"); on = lambda what: until(lambda: web()["state"] == "running", what, 40)
        v.upload(open(os.path.join(ROOT, "dist/v0.11.0/web-1.0.0.tnp"), "rb").read(), path="plugin/upload"); v.post("plugin/save", name="web", enabled=True, vpn=True, public=True, shares=[], settings=dict(site="docs")); on("เว็บ 1.0.0")
        ok(not web()["public"] and "site" not in web(), "ปลั๊กอินรุ่นเดิมเปิดสาธารณะไม่ได้ แม้สั่งตรงผ่าน API"); v.upload(plugins.tnp("web"), path="plugin/upload"); on("เว็บ 1.1.0"); p = web()
        ok(p["version"] == "1.1.0" and p["enabled"] and not p["new_perms"] and not p["public"] and p["values"]["site"] == "docs", "อัปเดตปลั๊กอินแล้วทำงานต่อด้วยค่าเดิม และยังไม่เป็นสาธารณะ")
        v.post("plugin/save", name="web", enabled=True, vpn=True, public=True, shares=[], settings=dict(site="docs")); ok(web()["public"], "เลือกเปิดสาธารณะได้")
        switch(v); settled(v, old); smb_ready(v); on("เว็บในรุ่นเก่า"); ok(True, f"ย้อนกลับ {old} แล้วเว็บในบ้านยังทำงาน"); switch(v); settled(v, new); smb_ready(v); on("เว็บ"); ok(web()["public"], "กลับมารุ่นใหม่ ค่าที่ตั้งไว้ยังอยู่")
    v.fwd = [8080]; shipped(v, "0.11.0", more)

def shipped12(v):
    """ตั้งขีดจำกัด (แชร์กลายเป็น subvolume) แล้วย้อนไปรุ่นที่ไม่รู้จัก ไฟล์ต้องอยู่ครบและเขียนได้ กลับมาแล้วขีดจำกัดต้องยังมีผล"""
    def more(new, old):
        f, h = blob(v.work, 30, "q.bin"); lim = lambda: next(s for s in v.get("status")["shares"] if s["name"] == "docs"); v.post("share", name="docs", users=[], limit=100_000_000); until(lambda: not lim().get("busy"), "ขีดจำกัดมีผล", 90); smb_ready(v); put(v, "docs", f"put {f} q.bin"); v.post("snapshot/create")
        t = v.post("totp/begin"); codes = v.post("totp/enable", code=extra.totp(t["secret"]), password=PW)["codes"]; v.post("totp/disable", password=PW, code=codes[0])
        switch(v); settled(v, old); smb_ready(v); ok(fetch(v, "docs", "q.bin") == h, f"ย้อนไป {old} ไฟล์ในแชร์ที่เคยจำกัดยังเปิดได้"); put(v, "docs", f"put {f} r.bin"); v.post("user", name="new", password=U + "n"); switch(v); settled(v, new); smb_ready(v)
        s = until(lambda: (s := lim()) and not s.get("busy") and s, "พร้อม", 90); print("  ขีดจำกัดหลังย้อนไปกลับ", s.get("limit"), s.get("used")); v.post("share", name="docs", users=[], limit=100_000_000); until(lambda: not lim().get("busy"), "ขีดจำกัดมีผล", 90); smb_ready(v)
        ok("NT_STATUS_DISK_FULL" in v.smbc("docs", "ann", U, f"put {f} s.bin; put {f} t.bin")[1] and fetch(v, "docs", "r.bin") == h, "กลับมารุ่นใหม่ ขีดจำกัดบังคับใช้ได้ และไฟล์ที่เขียนในรุ่นเก่าอยู่ครบ")
    shipped(v, "0.12.0", more)

def access2(v):
    """สิทธิ์รายคนและการย้ายไฟล์"""
    make(v, [v.disk("a", 900)], ["sda"]); perms.check(v, ok, refuses, until, blob)

def usbio(v):
    """ส่งไฟล์อัปเดตต้องเขียน USB บูตไม่กี่ร้อยครั้ง ไม่ใช่ครั้งละ 2 KB และไฟดับหลังการเขียนครั้งไหนก็ได้ ระบบไฟล์ต้องสมบูรณ์และรุ่นที่ใช้อยู่ไม่ถูกแตะ"""
    import fatcut
    from term import Term
    a = v.disk("a", 900); make(v, [a], ["sda"])
    for kind, what in (("good", "ช่องว่าง"), ("app", "ช่องที่มีรุ่นเดิม")):
        v.post("power", action="off"); v.wait_off(); shutil.copy(v.usb, v.work + "/before"); v.usblog = v.work + "/usb.log"; open(v.usblog, "w").close(); v.start([a]); v.post("login", password=PW)
        t = time.time(); v.upload(bundle(kind), limit=400); t = time.time() - t; term = Term(v, PW); m = term.run("grep ' /boot ' /proc/mounts").split()[3].split(","); term.close(); v.post("power", action="off"); v.wait_off()
        n, bad, lost = fatcut.check(v.work + "/before", v.usblog, "a", "b"); v.usblog = None
        ok(n < 1500, f"อัปเดตลง{what} เขียน USB {n} ครั้งใน {t:.1f} วินาที"); ok(not bad, f"ไฟดับหลังการเขียนครั้งไหนก็ไม่ทำให้ USB เสีย {bad[:3]}"); ok(not lost, f"ไม่มีที่ว่างรั่ว {lost}")
        ok("ro" in m and "sync" in m, "เขียนเสร็จแล้ว USB กลับเป็นอ่านอย่างเดียว"); v.start([a]); v.post("login", password=PW)

def filesui(v):
    """ลากย้ายไฟล์ รายละเอียด และหน้าของคนดูอย่างเดียว ในเบราว์เซอร์จริง"""
    make(v, [v.disk("a", 900)], ["sda"]); v.post("user", name="bob", password=U + "b")
    v.post("share", name="งาน", users=["ann"], readers=["bob"]); v.post("share", name="รูปครอบครัว", users=["ann", "bob"]); v.post("share", name="หนัง", users=["bob"], readers=["ann"]); v.post("share/delete", name="docs")
    r = subprocess.run(["node", os.path.join(ROOT, "test/files_ui.js")], input=json.dumps(dict(url=f"http://127.0.0.1:{v.web}/", pw=dict(ann=U, bob=U + "b"), shots=os.environ.get("SHOTS", v.work))), capture_output=True, text=True, timeout=300)
    for l in r.stdout.splitlines(): print("  [เบราว์เซอร์]", l, flush=True)
    ok(r.returncode == 0, "หน้าเว็บไฟล์ในเบราว์เซอร์ " + r.stderr[-800:])

def files(v):
    a, b = v.disk("a", 900), v.disk("b", 900); make(v, [a, b], ["sda", "sdb"])
    v.post("user", name="bob", password=U + "b"); v.post("share", name="ลับ", users=["bob"])
    def req(m, path, body=None, typ="application/json", ck=None, hdr={}, raw=False):
        if isinstance(body, dict): body = json.dumps(body).encode()
        r = urllib.request.Request(f"http://127.0.0.1:{v.web}/api/files/{path}", body, {"Content-Type": typ, "Cookie": ck or "", **hdr}, method=m)
        try:
            with urllib.request.urlopen(r, timeout=90) as f: d = f.read(); return (f.status, d if raw else json.loads(d), f.headers)
        except urllib.error.HTTPError as e: return (e.code, e.read().decode(), e.headers)
    def login(n, p):
        c, d, h = req("POST", "login", dict(name=n, password=p)); return h["Set-Cookie"].split(";")[0] if c == 200 else None
    qs = lambda **k: urllib.parse.urlencode(k); put_ = lambda ck, data, **k: req("POST", "put?" + qs(**k), data, "application/octet-stream", ck)
    ok(not login("ann", "wrong-pass") and not login("ann", PW) and not login("nobody", ""), "รหัสผิด รหัสผู้ดูแล และชื่อที่ไม่มี เข้าเว็บไฟล์ไม่ได้")
    ann, bob = login(" Ann ", U), login("bob", U + "b"); ok(ann and bob, "เข้าเว็บไฟล์ด้วยชื่อที่มือถือเติมตัวใหญ่และเว้นวรรคได้")
    ok(v.smbc("docs", "Ann", U, "ls")[0] == 0 and v.smbc("docs", "ANN", U + "x", "ls")[0] != 0 and v.smbc("ลับ", "Ann", U, "ls")[0] != 0, "SMB รับ Ann ได้ แต่รหัสและสิทธิ์ยังตรวจเหมือนเดิม")
    ok(req("GET", "me", ck=ann)[1]["shares"] == ["docs"], "เห็นเฉพาะแชร์ที่มีสิทธิ์")
    bad = [req("GET", "list?" + qs(share="ลับ", path=""), ck=ann), req("GET", "list?" + qs(share="../..", path=""), ck=ann), req("GET", "list?" + qs(share=".snapshots", path=""), ck=ann),
           req("GET", "get?" + qs(share="docs", path="../ลับ"), ck=ann), req("GET", "get?" + qs(share="docs", path="/etc/passwd"), ck=ann), put_(ann, b"x", share="ลับ", path="", name="x"), put_(ann, b"x", share="docs", path="..", name="x")]
    ok(all(r[0] == 400 for r in bad), "เข้าแชร์คนอื่นหรือออกนอกแชร์ไม่ได้")
    s0 = v.cookie; v.cookie = ann; refuses("คุกกี้ผู้ใช้ใช้กับหน้าผู้ดูแลไม่ได้", v.get, "status"); v.cookie = s0
    ok(req("GET", "me", ck=s0)[0] == 401 and req("GET", "list?share=docs")[0] == 401, "ต้องเข้าสู่ระบบด้วยผู้ใช้ก่อน")
    f, h = blob(v.work, 40); data = open(f, "rb").read()
    n1, n2 = (put_(ann, data, share="docs", path="", name="รูป.jpg", mtime="1700000000000")[1]["name"] for _ in range(2))
    ok((n1, n2) == ("รูป.jpg", "รูป (2).jpg") and fetch(v, "docs", n1) == h == fetch(v, "docs", n2), "อัปโหลดชื่อซ้ำได้สองไฟล์ ไม่ทับกัน และเปิดผ่าน SMB ได้ตรงกัน")
    e = {x["name"]: x for x in req("GET", "list?share=docs&path=", ck=ann)[1]["entries"]}; ok(e["รูป.jpg"]["mtime"] == 1700000000, "วันที่ของรูปยังเป็นวันเดิม")
    c, d, hh = req("GET", "get?" + qs(share="docs", path="รูป.jpg"), ck=ann, hdr={"Range": "bytes=1000000-1999999"}, raw=True)
    ok(c == 206 and d == data[1000000:2000000], "โหลดเฉพาะช่วงได้ (เลื่อนวิดีโอได้)")
    put_(ann, b"<script>alert(1)</script>", share="docs", path="", name="x.html"); hh = req("GET", "get?" + qs(share="docs", path="x.html"), ck=ann, raw=True)[2]
    ok(hh["Content-Disposition"].startswith("attachment") and "octet" in hh["Content-Type"] and "sandbox" in hh["Content-Security-Policy"], "ไฟล์ HTML ถูกดาวน์โหลด ไม่ถูกเปิดเป็นหน้าเว็บ")
    ok(req("POST", "mkdir", dict(share="docs", path="", name="งาน"), ck=ann)[0] == 200 and req("POST", "rename", dict(share="docs", path="x.html", name="รูป.jpg"), ck=ann)[0] == 400 and fetch(v, "docs", n1) == h, "เปลี่ยนชื่อทับไฟล์เดิมไม่ได้")
    put(v, "docs", f'put {f} "งาน/จากคอม.bin"; rename "งาน/จากคอม.bin" "งาน/ข.bin"; put {f} "งาน/ค.bin"; del "งาน/ค.bin"'); ok(True, "โฟลเดอร์ที่สร้างจากเว็บ เขียนและลบผ่าน SMB ได้")
    ok(req("POST", "delete", dict(share="docs", paths=["งาน", ""]), ck=ann)[0] == 400 and req("POST", "delete", dict(share="docs", paths=["งาน", "x.html"]), ck=ann)[0] == 200, "ลบหลายรายการได้ แต่ลบทั้งแชร์ไม่ได้")
    s = socket.create_connection(("127.0.0.1", v.web)); s.sendall((f"POST /api/files/put?{qs(share='docs', path='', name='half.bin')} HTTP/1.1\r\nHost: 127.0.0.1\r\nCookie: {ann}\r\nContent-Type: application/octet-stream\r\nContent-Length: 50000000\r\n\r\n").encode() + data[:9000000]); time.sleep(1); s.close(); time.sleep(1)
    ok("half" not in v.smbc("docs", "ann", U, "ls")[1] and "tinynas-upload" not in v.smbc("docs", "ann", U, "ls")[1], "สายหลุดระหว่างส่ง ไม่เหลือไฟล์ครึ่งเดียว")
    ok(put_(ann, None, share="docs", path="", name="z")[0] in (200, 400), "คำขอว่างไม่ทำให้ระบบล้ม")
    n = 24 << 20; s = socket.create_connection(("127.0.0.1", v.web)); s.sendall((f"POST /api/files/put?{qs(share='docs', path='', name='ช้า.bin')} HTTP/1.1\r\nHost: 127.0.0.1\r\nCookie: {ann}\r\nContent-Type: application/octet-stream\r\nContent-Length: {n}\r\n\r\n").encode())
    for i in range(12): s.sendall(data[i * n // 12:(i + 1) * n // 12]); time.sleep(3.2)
    s.settimeout(30); r = s.recv(4096); ok(b" 200 " in r.split(b"\r\n")[0] and fetch(v, "docs", "ช้า.bin") == hashlib.sha256(data[:n]).hexdigest(), "เน็ตช้า ส่งไฟล์นานเกิน 30 วินาทีได้ครบ")
    rs = [put_(ann, data, share="ลับ", path="", name="x") for _ in range(5)]; ok(all(r[0] == 400 and "ไม่มีสิทธิ์" in r[1] for r in rs), "ไฟล์ใหญ่ที่ถูกปฏิเสธ ได้เหตุผลกลับมาทุกครั้ง ไม่ใช่แค่สายขาด")
    time.sleep(8); m = v.get("status")["mem_used"] / 1e6; ok(m <= 105, f"แรมหลังใช้งานเว็บไฟล์ {m:.0f} MB")
    v.post("user", name="ann", password="new-pass-1"); ok(req("GET", "me", ck=ann)[0] == 401 and req("GET", "me", ck=bob)[0] == 200, "เปลี่ยนรหัสแล้วเครื่องที่ล็อกอินค้างไว้หลุดทันที คนอื่นไม่กระทบ")
    v.post("share", name="docs", users=["ann"]); ok(req("GET", "list?share=docs&path=", ck=bob)[0] == 400, "ถอนสิทธิ์แชร์มีผลทันที")
    ann = login("ann", "new-pass-1"); s = socket.create_connection(("127.0.0.1", v.web)); s.sendall((f"POST /api/files/put?{qs(share='docs', path='', name='half.bin')} HTTP/1.1\r\nHost: 127.0.0.1\r\nCookie: {ann}\r\nContent-Type: application/octet-stream\r\nContent-Length: 50000000\r\n\r\n").encode() + data[:3000000])
    g = socket.create_connection(("127.0.0.1", v.web)); g.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, 4096); g.sendall(f"GET /api/files/get?{qs(share='docs', path=n1)} HTTP/1.1\r\nHost: 127.0.0.1\r\nCookie: {ann}\r\n\r\n".encode()); g.recv(1000); time.sleep(1)
    t = time.time(); v.post("power", action="off"); v.wait_off(); log = open(v.log, errors="replace").read(); ok(time.time() - t < 20, f"ปิดเครื่องระหว่างมีคนส่งและโหลดไฟล์ค้างอยู่ ใช้ {time.time() - t:.0f} วินาที")
    v.start([b]); v.post("login", password=PW); v.wait_pool("degraded"); ann = login("ann", "new-pass-1"); r = put_(ann, b"x", share="docs", path="", name="x"); smb_ready_as(v, "new-pass-1")
    ok(r[0] == 400 and "อ่านได้อย่างเดียว" in r[1] and req("GET", "me", ck=ann)[1]["readonly"], "ดิสก์หายหนึ่งลูก ดูได้แต่อัปโหลดไม่ได้ พร้อมบอกเหตุผล")
    names = v.smbc("docs", "ann", "new-pass-1", "ls")[1]; ok("half" not in names and "tinynas-upload" not in names, "ปิดเครื่องกลางการอัปโหลด ไม่เหลือไฟล์ครึ่งเดียว")

def smb_ready_as(v, pw):
    until(lambda: v.smbc("docs", "ann", pw, "ls")[0] == 0, "SMB", 20)

def app(v):
    """แอปบนมือถือ: ใบรับรองผ่าน ACME จริง (Pebble), HTTPS ผ่าน VPN, แจ้งเตือน Web Push และอยู่ในระบบต่อหลังรีบูต"""
    import ssl
    from tailnet import Tailnet
    from push import Pebble, PushService
    short_trial(v, 60)
    a, b = v.disk("a"), v.disk("b"); make(v, [a, b], ["sda", "sdb"]); v.post("user", name="bob", password=U); v.post("user/vpn", name="ann", enabled=True)
    refuses("เปิดแอปบนมือถือก่อนเปิด VPN ไม่ได้", v.post, "vpn/https", enabled=True)
    net, ca, push = Tailnet(v.work + "/net"), Pebble(v.work + "/ca"), PushService()
    st = lambda: quiet(lambda: v.get("status")["app"]["https"]) or {"state": ""}
    def req(path, body=None, ck="", web=None, tls=True):
        c = http.client.HTTPSConnection("127.0.0.1", web, timeout=30, context=ctx) if tls else http.client.HTTPConnection("127.0.0.1", web, timeout=30)
        if tls: c._context.check_hostname = False; c.sock = ctx.wrap_socket(socket.create_connection(("127.0.0.1", web), 30), server_hostname=name)  # ตรวจใบกับชื่อจริงแม้ต่อผ่านพอร์ตส่งต่อ
        c.request("GET" if body is None else "POST", path, None if body is None else json.dumps(body), {"Host": name, "Content-Type": "application/json", "Cookie": ck})
        r = c.getresponse(); d = r.read(); c.close(); return r.status, d.decode(errors="replace"), r.headers
    try:
        v.post("vpn", enabled=True, server=net.url); s = until(lambda: (x := v.get("status")["vpn"]) and x.get("url") and x, "ลิงก์"); net.approve(s["url"])
        s = until(lambda: (x := v.get("status")["vpn"]) and x["state"] == "on" and x, "VPN"); name = s["name"]; ip = s["ip"]
        v.post("vpn/https", enabled=True); until(lambda: st()["state"] == "enable", "ขั้นตอนเปิด HTTPS"); ok(True, "บัญชีที่ยังไม่เปิดใบรับรอง หน้าเว็บบอกขั้นตอนที่เหลือ")
        new = v.get("status")["version"] + "-app"; v.upload(bundle("app")); switch(v); settled(v, new)
        x = until(lambda: (x := st()) and x["state"] in ("on", "error") and x, "ใบรับรอง", 90); ok(x["state"] == "on" and x["url"] == "https://" + name, f"ได้ใบรับรองของ {name} ผ่าน ACME {x.get('detail', '')}")
        ctx = ssl.create_default_context(cafile=ca.root); w443, w80 = net.forward(ip, 443), net.forward(ip, 80)
        def tls_ok():
            with socket.create_connection(("127.0.0.1", w443), 20) as c, ctx.wrap_socket(c, server_hostname=name) as t: return t.version()
        t = time.time(); until(lambda: all(quiet(lambda: net.dial(ip, x).close() or 1) for x in (443, 80) * 3), "เส้นทาง VPN นิ่ง", 60)  # เพิ่งบูต: Tailscale สลับเส้นทางอยู่ครู่หนึ่ง ทุกพอร์ตขาดพร้อมกัน
        print(f"  เส้นทาง VPN นิ่งใน {time.time() - t:.0f} วินาที"); ok(tls_ok(), "เปิด HTTPS ผ่าน VPN และใบรับรองตรงกับชื่อ")
        r = req("/", web=w80, tls=False); ok(r[0] == 302 and r[2]["Location"] == f"https://{name}/", "เปิดชื่อเดิมด้วย HTTP แล้วถูกพาไป HTTPS")
        v.monitor(f"hostfwd_add tcp:127.0.0.1:{(p := __import__('vm').free_port())}-:443")
        def lan():
            with socket.create_connection(("127.0.0.1", p), 4) as c, ctx.wrap_socket(c, server_hostname=name): return True
        ok(not quiet(lan), "พอร์ต HTTPS ปิดจากในแลน")
        login = lambda n, w=w443: (r := req("/api/files/login", dict(name=n, password=U), web=w))[0] == 200 and r[2]["Set-Cookie"].split(";")[0]
        ann = login("Ann"); ok(ann and ann.startswith("__Host-u=") and not login("bob"), "เข้าสู่ระบบในแอปได้เฉพาะผู้ใช้ที่เปิดสิทธิ์ VPN")
        f, h = blob(v.work, 20); d = open(f, "rb").read(); c = ctx.wrap_socket(socket.create_connection(("127.0.0.1", w443), 60), server_hostname=name)
        c.sendall(f"POST /api/files/put?share=docs&path=&name=app.bin HTTP/1.1\r\nHost: {name}\r\nCookie: {ann}\r\nContent-Type: application/octet-stream\r\nContent-Length: {len(d)}\r\n\r\n".encode() + d); r = c.recv(4096); c.close()
        ok(b" 200 " in r.split(b"\r\n")[0] and fetch(v, "docs", "app.bin") == h, "อัปโหลด 20 MB ผ่าน HTTPS และ VPN ตรงกัน")
        p1, p2 = push.phone("p1"), push.phone("p2")
        ok(req("/api/app/subscribe", dict(sub=p1.sub()), web=w443)[0] == 401 and req("/api/app/subscribe", dict(sub=dict(p1.sub(), endpoint="https://10.0.2.2/x")), ann, w443)[0] == 400, "ลงทะเบียนรับแจ้งเตือนต้องเข้าสู่ระบบ และรับเฉพาะบริการจริง")
        for p_ in (p1, p2): r = req("/api/app/subscribe", dict(sub=p_.sub(), label=p_.name), ann, w443); ok(r[0] == 200 and len(p_.got) == 1, f"ลงทะเบียน {p_.name} แล้วได้ข้อความยืนยันทันที {r[1][:200]} {push.errors}")
        dv = v.get("status")["app"]["devices"]; ok([x["label"] for x in dv] == ["p1", "p2"], "หน้าผู้ดูแลเห็นเครื่องที่รับแจ้งเตือน")
        ui(v, name, w443, ca.root, p1)
        time.sleep(5); print(f"  แรมเมื่อเปิด VPN, HTTPS และแจ้งเตือน {v.get('status')['mem_used'] / 1e6:.0f} MB")
        n = ca.issued(); v.post("power", action="off"); v.wait_off(); p2.status = 503
        v.start([b]); v.post("login", password=PW)
        until(lambda: any("ดิสก์ในที่เก็บข้อมูลหายไป" in g["title"] for g in p1.got), "แจ้งเตือนดิสก์หาย", 150); g = p1.got[-1]
        ok(g["urgent"] and g["urgency"] == "high", "ดิสก์หาย แจ้งเตือนเข้าแอปเองแบบเร่งด่วน แม้อีกเครื่องส่งไม่ได้")
        p2.status = 201; until(lambda: any("ดิสก์ในที่เก็บข้อมูลหายไป" in g["title"] for g in p2.got), "ส่งซ้ำ", 90); time.sleep(65)
        ok([sum("ดิสก์ในที่เก็บข้อมูลหายไป" in g["title"] for g in p.got) for p in (p1, p2)] == [1, 1], "เครื่องที่ส่งไม่ได้ ได้รับภายหลัง และไม่มีใครได้ซ้ำ")
        until(lambda: st()["state"] == "on", "HTTPS หลังรีบูต", 90); until(lambda: quiet(tls_ok), "HTTPS ผ่าน VPN", 60)
        ok(ca.issued() == n == 1, "รีบูตแล้วใช้ใบเดิม ไม่ขอใหม่"); r = req("/api/files/me", ck=ann, web=w443); ok(r[0] == 200, "รีบูต NAS แล้วแอปยังเข้าสู่ระบบอยู่")
        r = req("/api/app/alerts", ck=ann, web=w443); j = json.loads(r[1]); ok(any("ดิสก์ในที่เก็บข้อมูลหายไป" in x["title"] for x in j["active"]) and any("ดิสก์ในที่เก็บข้อมูลหายไป" in x["title"] for x in j["history"]), "กระดิ่งในแอปแสดงเรื่องที่ค้างและประวัติ")
        ids = {d["label"]: d["id"] for d in v.get("status")["app"]["devices"]}; v.post("app/remove", name=ids["p2"]); k = len(p1.got)
        v.post("user", name="ann", password="new-pass-1"); until(lambda: len(p1.got) > k, "ข้อความบอกลา", 90)
        ok("เข้าสู่ระบบใหม่" in p1.got[-1]["title"] and req("/api/files/me", ck=ann, web=w443)[0] == 401 and not v.get("status")["app"]["devices"], "เปลี่ยนรหัสแล้วแอปหลุด เลิกรับแจ้งเตือน และบอกเหตุผล")
        v.post("vpn/https", enabled=False); ok(st()["state"] == "off", "ปิดแอปบนมือถือได้"); time.sleep(4); ok(not quiet(tls_ok) and req("/", web=w80, tls=False)[0] == 200, "ปิดแล้วกลับไปใช้ HTTP ได้")
        ok(not push.errors, f"ข้อความทุกฉบับถอดรหัสได้และลายเซ็นถูกต้อง {push.errors}")
    finally: push.close(); ca.close(); net.close()

def ui(v, name, port, root, phone):
    """เบราว์เซอร์จริงขนาดมือถือ เชื่อใบรับรองผ่าน CA ที่ติดตั้ง ไม่ได้ปิดการตรวจ"""
    home = v.work + "/home"; db = home + "/.pki/nssdb"; os.makedirs(db)
    subprocess.run(["certutil", "-d", "sql:" + db, "-N", "--empty-password"], check=True); subprocess.run(["certutil", "-d", "sql:" + db, "-A", "-t", "C,,", "-n", "test", "-i", root], check=True)
    r = subprocess.run(["node", os.path.join(ROOT, "test/app_ui.js")], input=json.dumps(dict(name=name, port=port, home=home, user="ann", password=U, sub=phone.sub(), push=phone.got[0]["raw"], shots=os.environ.get("SHOTS", v.work), admin=f"http://127.0.0.1:{v.web}/admin", adminpw=PW)), capture_output=True, text=True, timeout=150)
    for l in r.stdout.splitlines(): print("  [เบราว์เซอร์]", l, flush=True)
    ok(r.returncode == 0, "แอปในเบราว์เซอร์ " + r.stderr[-800:])

ALL = dict(raid=raid, raidbad=raidbad, raidfull=raidfull, raidui=raidui, app=app, files=files, isocd=isocd, isocdefi=isocdefi, isousb=isousb, isousbefi=isousbefi, shipped=shipped, shipped5=shipped5, shipped6=shipped6, shipped7=shipped7, shipped8=shipped8, shipped9=shipped9, shipped10=shipped10, shipped11=shipped11, shipped12=shipped12, access2=access2, filesui=filesui, usbio=usbio, upgrade=upgrade, update=update, updatebad=updatebad, static=static, space=space, restore=restore, care=care, vpn=vpn, access=access, rot=rot, degraded=degraded, uefi=uefi, lowmem=lowmem)
import net6, wifi, plugins, term, hosted, perms, docker, funnel, extra
ALL.update(plugins.suites(ok, refuses, make, put, fetch, blob, until, smb_ready, PW, U))
ALL.update(term.suites(ok, refuses, make, put, fetch, blob, until, PW, U))
ALL.update(wifi.suites(ok, refuses, make, put, fetch, blob, until, smb_ready, PW, U))
ALL.update(extra.suites(ok, refuses, make, put, fetch, blob, until, smb_ready, bundle, switch, settled, short_trial, PW, U))
ALL.update(docker.suites(ok, refuses, make, put, fetch, blob, until, smb_ready, PW, U))
ALL.update(net6.suites(ok, refuses, make, put, fetch, blob, until, smb_ready, PW, U))
ALL.update(funnel.suites(ok, refuses, make, blob, until, smb_ready, bundle, switch, settled, short_trial, PW, U))
ALL.update(hosted.suites(ok, refuses, make, put, fetch, blob, until, PW, U, admin_ui))
if len(sys.argv) == 2:
    with tempfile.TemporaryDirectory(prefix="tinynas-") as w:
        rel = getattr(ALL[sys.argv[1]], "release", None); v = hosted.Linux(w, rel) if rel else VM(w)  # Ubuntu จริง หรือ TinyNAS OS
        try: ALL[sys.argv[1]](v)
        except BaseException:
            print("--- จอของ NAS ---\n" + open(v.log, errors="replace").read()[-1500:], flush=True); raise
        finally: v.kill()
else:
    todo = sys.argv[1:] or list(ALL); run = []; bad = []
    while todo or run:  # ไม่เกิน 3 เครื่องพร้อมกัน
        while todo and len(run) < 3:
            n = todo.pop(0); run.append((n, subprocess.Popen([sys.executable, __file__, n]), time.time()))
        for r in run[:]:
            if r[1].poll() is not None:
                run.remove(r); print(f"{'ผ่าน' if r[1].returncode == 0 else 'ไม่ผ่าน'}: {r[0]} ({time.time() - r[2]:.0f} วินาที)", flush=True)
                if r[1].returncode: bad.append(r[0])
        time.sleep(.3)
    sys.exit(bool(bad))
