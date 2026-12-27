"""ชุดทดสอบของ 0.13.0: สำรองการตั้งค่า รหัสสองชั้น ลิงก์แชร์ ภาพตัวอย่าง ขีดจำกัดต่อแชร์ UPS รุ่นใหม่จากอินเทอร์เน็ต และ Time Machine"""
import base64, hashlib, hmac, http.client, http.server, io, json, os, shutil, socket, struct, subprocess, tempfile, threading, time, urllib.parse, urllib.request, zipfile
from vm import VM, OUT, ROOT, free_port
import plugins

def totp(secret, at=None):
    k = base64.b32decode(secret + "=" * (-len(secret) % 8)); h = hmac.new(k, struct.pack(">Q", int((at or time.time()) // 30)), "sha1").digest(); o = h[19] & 15
    return f"{(struct.unpack('>I', h[o:o + 4])[0] & 0x7fffffff) % 1000000:06d}"

class Web:
    """เซิร์ฟเวอร์เล็ก ๆ ที่ NAS มองเห็นที่ 10.0.2.2"""
    def __init__(self, port=0):
        self.files, self.hits, self.code, self.slow = {}, [], 200, 0; me = self
        class H(http.server.BaseHTTPRequestHandler):
            def do_GET(s):
                me.hits.append((s.path, dict(s.headers))); b = me.files.get(s.path.lstrip("/")); code = me.code if b is not None or not me.files else 404
                s.send_response(code); s.send_header("Content-Length", str(len(b or b""))); s.end_headers(); b = b or b""
                try:
                    for i in range(0, len(b), 1 << 16): s.wfile.write(b[i:i + (1 << 16)]); time.sleep(me.slow)
                except OSError: pass
            def log_message(s, *a): pass
        self.s = http.server.ThreadingHTTPServer(("0.0.0.0", port), H); self.port = self.s.server_address[1]; threading.Thread(target=self.s.serve_forever, daemon=True).start()
    def close(self): self.s.shutdown(); self.s.server_close()

def releases(web, version="99.0.0"):
    """รายการรุ่นที่เซ็นด้วยกุญแจทดสอบ เหมือนที่ dist ทำตอนออกรุ่น"""
    with tempfile.TemporaryDirectory() as d:
        shutil.copy(os.path.join(OUT, "test-next.update"), f"{d}/tinynas-{version}.update"); shutil.copy(os.path.join(OUT, "test-next.run"), f"{d}/tinynas-{version}-linux.run")
        for n in ("web", "webdav"): open(f"{d}/{n}.tnp", "wb").write(plugins.tnp(n))
        subprocess.run(["go", "run", "build/sign.go", "catalog", os.path.join(OUT, "testsign.key"), d, version], cwd=ROOT, check=True)
        web.files = {n: open(f"{d}/{n}", "rb").read() for n in os.listdir(d)}

def suites(ok, refuses, make, put, fetch, blob, until, smb_ready, bundle, switch, settled, short_trial, PW, U):
    def call(v, path, method="GET", body=None, cookie="", timeout=60, port=None, **hdr):
        c = http.client.HTTPConnection(v.addr, port or v.web, timeout=timeout)
        try: c.request(method, path, body, dict(hdr, Cookie=cookie)); r = c.getresponse(); return r.status, r.read(), r.headers
        finally: c.close()
    def user(v, name="ann", pw=U):
        r = call(v, "/api/files/login", "POST", json.dumps(dict(name=name, password=pw)), **{"Content-Type": "application/json"}); assert r[0] == 200, r; return r[2]["Set-Cookie"].split(";")[0]
    def api(v, ck, path, /, **b):
        r = call(v, "/api/files/" + path, "POST", json.dumps(b), ck, **{"Content-Type": "application/json"}); j = json.loads(r[1])
        if r[0] != 200: raise ValueError(j["error"])
        return j
    def upload(v, ck, share, name, data, path=""):
        r = call(v, "/api/files/put?" + urllib.parse.urlencode(dict(share=share, path=path, name=name)), "POST", data, ck, 180, **{"Content-Type": "application/octet-stream"})
        if r[0] != 200: raise ValueError(r[1].decode())
    def share(v, name="docs"): return next(s for s in v.get("status")["shares"] if s["name"] == name)
    def says(what, words, f, *a, **k):
        try: f(*a, **k)
        except ValueError as e: return ok(words in str(e), f"{what}: {e}")
        ok(False, what)

    def settings(v):
        """รหัสสองชั้น สัญญาณชีพ แล้วย้ายการตั้งค่าไป USB ใหม่ ทั้งจากดิสก์และจากไฟล์"""
        a = v.disk("a", 900); make(v, [a], ["sda"]); v.post("user", name="bob", password=U + "b"); v.post("share", name="งาน", users=["ann"], readers=["bob"]); f, h = blob(v.work, 5); put(v, "docs", f"put {f} big.bin")
        # --- สัญญาณชีพ
        w = Web(); url = f"http://10.0.2.2:{w.port}/ping/secret-1"; w.code = 500; refuses("บริการเฝ้าดูที่ตอบผิดไม่ถูกบันทึก", v.post, "watch", server=url); refuses("ไม่รับที่อยู่แปลก", v.post, "watch", server="file:///etc/passwd"); w.code = 200
        v.post("watch", server=url); s = v.get("status"); ok(s["watch"]["on"] and s["watch"]["host"] == f"10.0.2.2:{w.port}" and "secret-1" not in json.dumps(s) and w.hits[-1][0] == "/ping/secret-1" and w.hits[-1][1]["User-Agent"] == "TinyNAS", "ส่งสัญญาณชีพทันที และหน้าเว็บไม่เปิดเผยลิงก์ลับ")
        # --- รหัสสองชั้น
        t = v.post("totp/begin"); ok(t["qr"].startswith("data:image/png") and "secret=" + t["secret"] in t["url"], "ได้ QR สำหรับแอปยืนยันตัวตน")
        refuses("รหัสผ่านผิดเปิดไม่ได้", v.post, "totp/enable", code=totp(t["secret"]), password="wrong-pass-1"); refuses("เลขผิดเปิดไม่ได้", v.post, "totp/enable", code="000000", password=PW)
        codes = v.post("totp/enable", code=totp(t["secret"], time.time() - 30), password=PW)["codes"]; ok(len(set(codes)) == 8, "เปิดแล้วได้รหัสกู้คืน 8 ชุด"); ck, v.cookie = v.cookie, ""
        ok(v.get("state")["totp"], "หน้าเข้าสู่ระบบรู้ว่าต้องถามรหัส"); refuses("รหัสผ่านอย่างเดียวเข้าไม่ได้", v.post, "login", password=PW); refuses("เลขถูกแต่รหัสผ่านผิดเข้าไม่ได้", v.post, "login", password="wrong-pass-1", code=totp(t["secret"]))
        c = totp(t["secret"]); v.post("login", password=PW, code=c); ok(v.get("status")["totp"] == dict(on=True, codes=8), "รหัสผ่านกับเลข 6 หลักเข้าได้"); refuses("เลขเดิมใช้ซ้ำไม่ได้", v.post, "login", password=PW, code=c)
        v.post("login", password=PW, code=codes[0].lower()); ok(v.get("status")["totp"]["codes"] == 7, "รหัสกู้คืนใช้แทนได้"); refuses("รหัสกู้คืนใช้ได้ครั้งเดียว", v.post, "login", password=PW, code=codes[0])
        # --- สำรอง
        r = call(v, "/api/backup", cookie=v.cookie); f = r[1]; ok(r[0] == 200 and f[:8] == b"TNASSET1" and b"ann" not in f and ".tnb" in r[2]["Content-Disposition"], f"ดาวน์โหลดไฟล์สำรองที่เข้ารหัส {len(f)} ไบต์"); ok(call(v, "/api/backup")[0] == 401 and call(v, "/api/backup/found")[0] == 401, "คนที่ไม่ได้เข้าสู่ระบบเอาไปไม่ได้")
        time.sleep(70)  # รอบดูแลเขียนสำเนาลงดิสก์
        n = len(w.hits); v.post("power", action="off"); v.wait_off()
        # --- USB ใหม่ ดิสก์เดิม
        shutil.copy(os.path.join(OUT, "tinynas.img"), v.usb); before = hashlib.sha256(open(a, "rb").read()).hexdigest(); v.cookie = ""; v.start([a]); found = v.get("backup/found"); ok(len(found) == 1 and found[0]["disks"] == "sda" and abs(found[0]["time"] - time.time()) < 900, "USB ใหม่เห็นสำเนาในดิสก์เดิม")
        b64 = base64.b64encode(f).decode(); refuses("รหัสผิดกู้ไม่ได้", v.post, "backup/restore", uuid=found[0]["uuid"], password="wrong-pass-1"); refuses("ไฟล์เสียกู้ไม่ได้", v.post, "backup/restore", file=base64.b64encode(f[:-1] + b"x").decode(), password=PW)
        ok(v.get("state")["setup"], "กู้ไม่สำเร็จแล้วยังตั้งค่าใหม่ได้"); v.post("backup/restore", uuid=found[0]["uuid"], password=PW); time.sleep(5); v.wait_up(); refuses("กู้แล้วรหัสสองชั้นยังเปิดอยู่", v.post, "login", password=PW)
        v.post("login", password=PW, code=codes[1]); v.wait_pool("ok"); smb_ready(v); s = v.get("status"); ok([u["name"] for u in s["users"]] == ["ann", "bob"] and share(v, "งาน")["readers"] == ["bob"] and fetch(v, "docs", "big.bin") == h, "ผู้ใช้ แชร์ สิทธิ์ และไฟล์กลับมาครบ"); ok(s["watch"]["on"] and s["totp"]["codes"] == 6, "สัญญาณชีพและรหัสกู้คืนกลับมาด้วย"); until(lambda: len(w.hits) > n, "สัญญาณชีพหลังกู้", 90)
        ok(call(v, "/api/backup/found")[0] == 401, "ตั้งค่าแล้วคนนอกหาสำเนาไม่ได้")
        # --- กู้จากไฟล์ในเครื่องที่ใช้อยู่ และลืมโทรศัพท์
        v.post("user/delete", name="bob"); refuses("กู้ทับต้องใส่รหัสผู้ดูแลปัจจุบัน", v.post, "backup/restore", file=b64, password=PW); v.post("backup/restore", file=b64, password=PW, admin=PW); time.sleep(5); v.wait_up(); v.post("login", password=PW, code=codes[2]); v.wait_pool("ok"); ok(len(v.get("status")["users"]) == 2, "กู้จากไฟล์ทับของเดิมได้")
        v.post("power", action="off"); v.wait_off(); v.usb_cmd("mcopy", "-o", "-", "::/reset-2fa.txt", input=b""); v.cookie = ""; v.start([a]); ok(not v.get("state")["totp"], "วางไฟล์ reset-2fa ใน USB แล้วปิดรหัสสองชั้น"); v.post("login", password=PW)
        ok(b"RESET" not in v.usb_cmd("mdir", "::/").upper(), "ไฟล์นั้นถูกลบหลังใช้"); w.close()

    def ups(v):
        """ไฟดับจริงทาง USB: เตือน แล้วปิดเครื่องเองก่อนแบตหมด ทั้งสองชนิด และเมื่อสายหลุดกลางไฟดับ"""
        from upsim import UPS
        a = v.disk("a", 900); u = UPS(); v.extra = u.args(); make(v, [a], ["sda"]); st = lambda: v.get("status")["ups"]
        s = until(lambda: (s := st()).get("state") and s, "เห็น UPS", 60); ok(s["name"] == "Test Power Back-UPS 650" and s["state"]["percent"] == 100 and not s["state"]["on_battery"] and s["state"]["seconds"] == 3600, f"เห็น UPS แบบ HID {s['name']}")
        refuses("เกณฑ์ผิดไม่รับ", v.post, "ups", percent=99, minutes=0); v.post("ups", percent=40, minutes=0); ok(st()["stop_percent"] == 40, "ตั้งเกณฑ์ได้")
        u.ac, u.percent = False, 80; until(lambda: st()["state"]["on_battery"], "ใช้แบต", 30); time.sleep(12); ok(st()["state"]["percent"] == 80 and v.p.poll() is None, "ไฟดับแต่แบตยังเยอะ เครื่องไม่ปิด"); u.ac = True; until(lambda: not st()["state"]["on_battery"], "ไฟมา", 30); ok(True, "ไฟกลับมาแล้วกลับเป็นปกติ")
        f, h = blob(v.work, 5); put(v, "docs", f"put {f} big.bin"); u.ac, u.percent = False, 39; t = time.time(); v.wait_off(60); ok(True, f"แบตถึงเกณฑ์ เครื่องปิดเองใน {time.time() - t:.0f} วินาที"); u.close()
        ok("reboot: Power down" in open(v.log, errors="replace").read(), "เป็นการปิดตามขั้นตอน"); m = UPS(megatec=True); v.extra = m.args(); v.start([a]); v.post("login", password=PW); v.wait_pool("ok"); smb_ready(v); ok(fetch(v, "docs", "big.bin") == h, "ไฟล์อยู่ครบ")
        s = until(lambda: (s := st()).get("state") and s, "เห็น UPS", 60); ok("0665:5161" in s["name"] and s["state"]["percent"] == -1, f"เห็น UPS แบบ Megatec {s['name']}"); m.ac = False; until(lambda: st()["state"]["on_battery"], "ใช้แบต", 30); m.low = True; v.wait_off(60); ok(True, "UPS บอกว่าแบตต่ำ เครื่องปิดเอง"); m.close()
        u = UPS(); v.extra = u.args(); v.start([a]); v.post("login", password=PW); until(lambda: st().get("state"), "เห็น UPS", 60); u.ac = False; until(lambda: st()["state"]["on_battery"], "ใช้แบต", 30); u.dead = True; t = time.time(); v.wait_off(120); ok(time.time() - t > 45, f"ติดต่อ UPS ไม่ได้ระหว่างไฟดับ รอหนึ่งนาทีแล้วปิด ({time.time() - t:.0f} วินาที)"); u.close()

    def quota(v):
        """ขีดจำกัดต่อแชร์: ของเดิมที่มีไฟล์อยู่ เต็มแล้วตอบว่าดิสก์เต็ม ขยาย จุดกู้คืน และรีบูต"""
        a = v.disk("a", 1500); make(v, [a], ["sda"]); smb_ready(v); f, h = blob(v.work, 40); put(v, "docs", f"put {f} big.bin; mkdir งาน; cd งาน; put {f} two.bin"); v.post("snapshot/create"); old = v.get("snapshots")[0]["id"]
        refuses("น้อยเกินไป", v.post, "share", name="docs", users=[], limit=1000); refuses("น้อยกว่าที่ใช้", v.post, "share", name="docs", users=[], limit=10**15 * 10**5)
        v.post("share", name="docs", users=[], limit=150_000_000); s = until(lambda: (s := share(v)) and not s.get("busy") and s, "ขีดจำกัดมีผล", 90); ok(80e6 < s["used"] < 90e6, f"แชร์เดิมที่มีไฟล์ตั้งขีดจำกัดได้ ใช้ไป {s['used'] / 1e6:.0f} MB"); smb_ready(v)
        ok(fetch(v, "docs", "big.bin") == h and fetch(v, "docs", "งาน/two.bin") == h, "ไฟล์เดิมอยู่ครบ"); says("ตั้งน้อยกว่าที่ใช้ไปแล้ว", "ใช้ไปแล้ว", v.post, "share", name="docs", users=[], limit=70_000_000)
        g, _ = blob(v.work, 90, "over"); r = v.smbc("docs", "ann", U, f"put {g} over.bin"); ok("NT_STATUS_DISK_FULL" in r[1], "เกินขีดจำกัดผ่าน SMB ตอบว่าดิสก์เต็ม " + r[1][-120:].strip()); v.smbc("docs", "ann", U, "del over.bin")
        ck = user(v); says("เกินขีดจำกัดผ่านหน้าเว็บ", "เต็ม", upload, v, ck, "docs", "over.bin", open(g, "rb").read()); ls = lambda: json.loads(call(v, "/api/files/list?share=docs&path=", cookie=ck)[1]); l = until(lambda: (l := ls())["free"] > 40e6 and l, "คืนที่ว่างหลังลบ", 45); ok(40e6 < l["free"] < 75e6 and all("over" not in e["name"] for e in l["entries"]), f"หน้าเว็บบอกที่ว่างของแชร์ {l['free'] / 1e6:.0f} MB")
        v.post("share", name="free", users=[]); put(v, "free", f"put {g} g.bin"); says("ย้ายเข้าแชร์ที่เต็ม", "ไม่พอ", api, v, ck, "move", share="free", paths=["g.bin"], to="docs", path=""); ok(fetch(v, "free", "g.bin") == hashlib.sha256(open(g, "rb").read()).hexdigest(), "ย้ายไม่สำเร็จแล้วต้นทางยังอยู่ครบ")
        api(v, ck, "move", share="docs", paths=["big.bin"], to="free", path=""); ok(fetch(v, "free", "big.bin") == h, "ย้ายออกจากแชร์ที่จำกัดได้"); time.sleep(1.1); v.post("snapshot/create"); ids = [x["id"] for x in v.get("snapshots")]; new = next(i for i in ids if i != old)
        names = lambda i, p="": sorted(e["name"] for e in v.get("snapshots/browse?" + urllib.parse.urlencode(dict(snap=i, share="docs", path=p)))["entries"]); ok("big.bin" in names(old) and names(new) == ["งาน"] and names(new, "งาน") == ["two.bin"], "จุดกู้คืนก่อนและหลังตั้งขีดจำกัดเปิดได้ทั้งคู่")
        v.post("snapshot/restore", snap=old, share="docs", path="big.bin", label="2026-12-24 22.00"); until(lambda: (x := v.get("status")["snaps"]["restore"]) and not x["running"] and (not x.get("error") or x), "กู้คืน"); x = v.get("status")["snaps"]["restore"]; ok(not x.get("error") and fetch(v, "docs", "big.bin") == h, f"กู้ไฟล์จากจุดก่อนตั้งขีดจำกัดได้ {x}")
        v.post("power", action="reboot"); time.sleep(4); v.wait_up(); v.post("login", password=PW); v.wait_pool("ok"); smb_ready(v); r = v.smbc("docs", "ann", U, f"put {g} a; put {g} b"); ok("NT_STATUS_DISK_FULL" in r[1], "รีบูตแล้วขีดจำกัดยังมีผล"); v.smbc("docs", "ann", U, "del a; del b")
        v.post("share", name="docs", users=[], limit=0); time.sleep(3); smb_ready(v); r = v.smbc("docs", "ann", U, f"put {g} a; put {g} b"); ok(r[0] == 0 and "FULL" not in r[1] and not share(v).get("limit"), "เลิกจำกัดแล้วเขียนต่อได้")
        v.post("snapshot/delete", snap="all")
        ok(not v.get("snapshots"), "ลบจุดกู้คืนได้"); v.post("share/delete", name="docs"); v.post("share", name="docs", users=[], limit=300_000_000); smb_ready(v); ok(fetch(v, "docs", "งาน/two.bin") == h, "เลิกแชร์แล้วแชร์ใหม่ ไฟล์อยู่ครบ")
        ok("panic" not in open(v.log, errors="replace").read(), "ไม่มีอะไรล้ม")

    def pictures(work):
        from PIL import Image
        m = Image.effect_noise((3000, 2000), 90).convert("RGB"); m.paste((255, 0, 0), (0, 0, 1500, 2000)); m.paste((0, 0, 255), (1500, 0, 3000, 2000)); out = {}
        for n, k in (("a.jpg", dict(format="JPEG", quality=90)), ("b.png", dict(format="PNG")), ("c.webp", dict(format="WEBP")), ("d.gif", dict(format="GIF"))): b = io.BytesIO(); (m.convert("P") if n[0] == "d" else m).save(b, **k); out[n] = b.getvalue()
        x = m.getexif(); x[0x112] = 6; b = io.BytesIO(); m.save(b, "JPEG", exif=x); out["หมุน.jpg"] = b.getvalue(); return out

    def links(v):
        """ลิงก์แชร์ชั่วคราวและภาพตัวอย่าง: เปิดได้เท่าที่แชร์ ตายเมื่อควรตาย และรูปร้ายทำอะไรระบบไม่ได้"""
        from PIL import Image
        a = v.disk("a", 1500); make(v, [a], ["sda"]); v.post("user", name="bob", password=U); v.post("share", name="งาน", users=["ann"], readers=["bob"]); smb_ready(v); ck, bob = user(v), user(v, "bob"); f, h = blob(v.work, 20); data = open(f, "rb").read()
        [api(v, ck, "mkdir", share="งาน", path="", name="รูป"), api(v, ck, "mkdir", share="งาน", path="รูป", name="ย่อย")]
        upload(v, ck, "งาน", "big.bin", data); upload(v, ck, "งาน", "ลับ.txt", b"secret"); upload(v, ck, "งาน", "ใน.txt", b"inside", "รูป/ย่อย"); pics = pictures(v.work); [upload(v, ck, "งาน", n, d, "รูป") for n, d in pics.items()]
        one, many = api(v, ck, "link", share="งาน", path="big.bin", days=1)["link"], api(v, ck, "link", share="งาน", path="รูป", days=7)["link"]; refuses("คนดูอย่างเดียวสร้างลิงก์ไม่ได้", api, v, bob, "link", share="งาน", path="big.bin", days=1); refuses("นานเกินไป", api, v, ck, "link", share="งาน", path="big.bin", days=91); refuses("ออกนอกแชร์ไม่ได้", api, v, ck, "link", share="งาน", path="../docs", days=1)
        u = one["path_url"]; r = call(v, u); ok(r[0] == 200 and "big.bin" in r[1].decode() and "default-src 'none'" in r[2]["Content-Security-Policy"] and "noindex" in r[2]["X-Robots-Tag"], "เปิดลิงก์ได้โดยไม่ต้องเข้าสู่ระบบ"); r = call(v, u + "/get?dl=1"); ok(hashlib.sha256(r[1]).hexdigest() == h and "attachment" in r[2]["Content-Disposition"], "โหลดไฟล์ 20 MB ตรงกัน"); r = call(v, u + "/get", Range="bytes=100-199"); ok(r[0] == 206 and r[1] == data[100:200], "โหลดต่อจากที่ค้างได้")
        d = many["path_url"]; page = call(v, d)[1].decode(); ok("a.jpg" in page and "ย่อย" in page and "ลับ.txt" not in page, "ลิงก์โฟลเดอร์เห็นเฉพาะข้างใน"); q = lambda p, w="": call(v, d + w + "?p=" + urllib.parse.quote(p)); ok(q("ย่อย/ใน.txt", "/get")[1] == b"inside" and "ใน.txt" in q("ย่อย")[1].decode(), "เปิดโฟลเดอร์ย่อยได้")
        ok(all(q(p, w)[0] == 404 for p in ("../ลับ.txt", "..", "/etc/passwd", "ย่อย/../../ลับ.txt", ".x", "ไม่มี") for w in ("", "/get", "/zip")), "ออกนอกโฟลเดอร์ของลิงก์ไม่ได้"); z = zipfile.ZipFile(io.BytesIO(call(v, d + "/zip")[1])); ok(z.testzip() is None and z.read("รูป/ย่อย/ใน.txt") == b"inside" and z.read("รูป/a.jpg") == pics["a.jpg"], f"โหลดทั้งโฟลเดอร์เป็น zip {len(z.namelist())} รายการ")
        ok(call(v, "/_s/" + "A" * 26)[0] == 404 and call(v, "/_s/")[0] == 404 and call(v, u, "POST")[0] in (404, 405) and call(v, u[:-1])[0] == 404, "เดาลิงก์และเขียนไม่ได้"); l = json.loads(call(v, "/api/files/links", cookie=ck)[1]); ok(len(l["links"]) == 2 and not l["public"] and json.loads(call(v, "/api/files/links", cookie=bob)[1])["links"] == [], "แต่ละคนเห็นเฉพาะลิงก์ของตัวเอง"); refuses("ยกเลิกลิงก์ของคนอื่นไม่ได้", api, v, bob, "unlink", id=one["id"])
        ok({x["by"] for x in v.get("status")["links"]["all"]} == {"ann"} and one["path_url"] not in json.dumps(v.get("status")), "ผู้ดูแลเห็นรายการแต่ไม่เห็นตัวลิงก์")
        # --- ภาพตัวอย่าง
        th = lambda p, c=ck: call(v, "/api/files/thumb?" + urllib.parse.urlencode(dict(share="งาน", path=p)), cookie=c); t = time.time()
        for n in pics:
            r = th("รูป/" + n); assert r[0] == 200, (n, r); m = Image.open(io.BytesIO(r[1])); px = m.convert("RGB").getpixel((m.width // 2, 5) if n == "หมุน.jpg" else (5, m.height // 2)); ok(max(m.size) <= 160 and px[0] > 150 > px[2], f"ภาพตัวอย่างของ {n} {m.size} {len(r[1])} ไบต์")
        first = time.time() - t; t = time.time(); [th("รูป/" + n) for n in pics]; ok(time.time() - t < first, f"ครั้งแรก {first:.1f} วินาที ครั้งต่อไปใช้ของที่เก็บไว้ {time.time() - t:.1f} วินาที"); ok(th("รูป/a.jpg", "")[0] == 401 and th("ลับ.txt")[0] == 400 and th("../a.jpg")[0] >= 400, "ต้องเข้าสู่ระบบ และทำเฉพาะรูปในแชร์")
        big = bytearray(pics["b.png"]); big[16:24] = struct.pack(">II", 60000, 60000); upload(v, ck, "งาน", "ระเบิด.png", bytes(big)); upload(v, ck, "งาน", "เสีย.jpg", pics["a.jpg"][:5000]); upload(v, ck, "งาน", "ปลอม.webp", os.urandom(50000)); m = v.get("status")["mem_used"]; ok([th(p)[0] for p in ("ระเบิด.png", "เสีย.jpg", "ปลอม.webp")] == [400] * 3 and v.get("status")["mem_used"] < m + 60e6, "รูปที่เสียหรือหลอกว่าใหญ่ถูกปฏิเสธโดยไม่กินแรม"); ok(th("รูป/a.jpg")[0] == 200, "หลังจากนั้นยังทำงานปกติ")
        # --- ลิงก์ตาย
        v.post("power", action="reboot"); time.sleep(4); v.wait_up(); v.post("login", password=PW); v.wait_pool("ok"); until(lambda: call(v, u)[0] == 200, "ลิงก์หลังรีบูต", 30); ok(True, "รีบูตแล้วลิงก์ยังใช้ได้"); ck = user(v)
        api(v, ck, "unlink", id=one["id"]); ok(call(v, u)[0] == 404 and call(v, u + "/get")[0] == 404, "ยกเลิกแล้วเปิดไม่ได้ทันที"); v.post("share", name="งาน", users=["bob"], readers=["ann"]); ok(call(v, d)[0] == 404, "คนสร้างเสียสิทธิ์ ลิงก์ตายตาม"); v.post("share", name="งาน", users=["ann", "bob"]); ok(call(v, d)[0] == 200, "ได้สิทธิ์คืน ลิงก์กลับมา"); v.post("links/remove", name=many["id"]); ok(call(v, d)[0] == 404 and not v.get("status")["links"]["all"], "ผู้ดูแลยกเลิกได้")
        refuses("เปิดให้คนนอกก่อนเปิด VPN ไม่ได้", v.post, "links/public", enabled=True)

    def release(v):
        """รุ่นใหม่จากอินเทอร์เน็ต: ไม่เชื่อรายการที่ลายเซ็นไม่ตรง ไม่ติดตั้งเอง และหน้าเว็บทำได้ครบ"""
        a = v.disk("a", 1500); short_trial(v, 60); make(v, [a], ["sda"]); base = v.get("status")["version"]; v.upload(bundle("app")); u = v.get("status")["update"]; ok(u["other"] == base + "-app" and not u["signed"], "ไฟล์ที่ไม่มีลายเซ็นยังรับได้ แต่บอกไว้")
        refuses("รุ่นที่ไม่มีลายเซ็นต้องใส่รหัสผู้ดูแล", v.post, "update/switch"); refuses("รหัสผิดเปลี่ยนไม่ได้", v.post, "update/switch", password="wrong-pass-1"); refuses("ลายเซ็นของกุญแจอื่นไม่รับ", v.upload, bundle("next")); ok(v.get("status")["update"]["other"] == base + "-app", "ช่องสำรองไม่ถูกแตะ"); switch(v); settled(v, base + "-app"); v.wait_pool("ok"); st = lambda: v.get("status")["release"]
        w = Web(14480); releases(w); keep = dict(w.files); w.files = {"x": b""}; says("เซิร์ฟเวอร์ยังไม่มีรายการ", "ยังไม่มีรายการ", v.post, "release/check")
        w.files = dict(keep, **{"tinynas.json": keep["tinynas.json"].replace(b"99.0.0", b"99.0.1")}); refuses("รายการที่ถูกแก้ไม่เชื่อ", v.post, "release/check"); ok(not st().get("latest"), "ไม่แสดงรุ่นจากรายการที่ไม่เชื่อ"); w.files = dict(keep); v.post("release/check"); s = st(); ok(s["latest"] == "99.0.0" and s["newer"] and [p["id"] for p in s["plugins"]] == ["web", "webdav"], "เห็นรุ่นใหม่และรายการปลั๊กอิน")
        ok(all(h["User-Agent"] == "TinyNAS" and "Cookie" not in h for _, h in w.hits), "ไม่ส่งข้อมูลของเครื่องไปด้วย"); n = "tinynas-99.0.0.update"; bad = bytearray(keep[n]); bad[len(bad) // 2] ^= 1; w.files[n] = bytes(bad); refuses("ไฟล์ที่ถูกแก้กลางทางไม่ติดตั้ง", v.post, "release/install", name=""); ok(v.get("status")["update"].get("other") in (None, "", base), "ช่องสำรองไม่มีรุ่นที่เสีย"); w.files = dict(keep)
        v.post("release/auto", enabled=False); ok(not st()["auto"], "ปิดการตรวจอัตโนมัติได้"); v.post("release/auto", enabled=True); w.slow = .01
        r = subprocess.run(["node", os.path.join(ROOT, "test/extra_ui.js")], input=json.dumps(dict(url=f"http://127.0.0.1:{v.web}", pw=PW, user="ann", upw=U, shots=os.environ.get("SHOTS", v.work), watch=f"http://10.0.2.2:14480/tinynas.json", backup=v.work + "/s.tnb")), capture_output=True, text=True, timeout=420)
        for l in r.stdout.splitlines(): print("  [เบราว์เซอร์]", l, flush=True)
        ok(r.returncode == 0, "หน้าเว็บของใหม่ทั้งหมดในเบราว์เซอร์ " + r.stderr[-1500:]); s = settled(v, "99.0.0"); ok(s["other"] == base + "-app", "เปลี่ยนเป็นรุ่นที่โหลดมาแล้วยืนยันเอง"); ok(not st()["newer"] if st().get("latest") else True, "ไม่ชวนอัปเดตซ้ำ"); w.close()

    def timemachine(v, linux=None):
        """Time Machine: ดิสก์ที่ Mac เห็นมีคุณสมบัติครบ เขียนอ่านได้ พื้นที่ตามที่ตั้ง และแรมไม่บาน"""
        v.fwd = [10445]; a = v.disk("a", 1500)
        if linux: linux(v, a)
        else: make(v, [a], ["sda"])
        id = v.upload(plugins.tnp("timemachine"), path="plugin/upload", limit=300)["id"]; view = lambda: next(p for p in v.get("status")["plugins"] if p["id"] == id); p = view(); ok(set(p["perms"]) == {"network", "port:tcp/10445:false", "port:udp/5353:false"} and not p["need_pass"], f"ขอสิทธิ์เท่าที่ใช้ {p['perms']}")
        refuses("รหัสสั้นไม่รับหรือไม่ทำงาน", lambda: (v.post("plugin/save", name=id, enabled=True, vpn=False, shares=[], settings=dict(password="", size="200", name="NAS บ้าน")))); before = v.get("status")["mem_used"]
        v.post("plugin/save", name=id, enabled=True, vpn=False, shares=[], settings=dict(password="mac-pass-1", size="200", name="NAS บ้าน")); until(lambda: (p := view())["state"] == "running" and (p.get("report") or {}).get("level") == "ok", "ทำงาน", 60); print("  รายงาน", view()["report"])
        sm = lambda cmd, pw="mac-pass-1", share="TimeMachine", proto="SMB3": (r := subprocess.run(["smbclient", f"//127.0.0.1/{share}", "-p", str(v.ports[10445]), "-U", f"nas%{pw}", "-m", proto, "-c", cmd], capture_output=True, text=True, timeout=90)) and (r.returncode, r.stdout + r.stderr)
        until(lambda: sm("ls")[0] == 0, "SMB ของ Time Machine", 40); f, h = blob(v.work, 60); t = time.time(); r = sm(f"mkdir mac.sparsebundle; cd mac.sparsebundle; put {f} band0; get band0 {v.work}/tmgot"); ok(hashlib.sha256(open(v.work + "/tmgot", "rb").read()).hexdigest() == h, f"เขียนอ่าน 60 MB ตรงกัน ({time.time() - t:.1f} วินาที)")
        r = sm("du")[1]; print("  ", r.strip().splitlines()[-1]); ok(sm("ls", "wrong-pass")[0] != 0 and sm("ls", proto="NT1")[0] != 0, "รหัสผิดและ SMB1 เข้าไม่ได้"); r = subprocess.run(["smbclient", "-L", "127.0.0.1", "-p", str(v.ports[10445]), "-U", "nas%mac-pass-1"], capture_output=True, text=True).stdout; ok("TimeMachine" in r and "docs" not in r, "เห็นเฉพาะดิสก์ Time Machine")
        # Bonjour: ถามแบบ unicast เพราะเครือข่ายในตัวของ QEMU ไม่ส่ง multicast
        p = free_port(); v.monitor(f"hostfwd_add udp:127.0.0.1:{p}-:5353"); s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.settimeout(3); q = struct.pack(">6H", 77, 0, 1, 0, 0, 0) + b"\x06_adisk\x04_tcp\x05local\0" + struct.pack(">2H", 12, 1); d = b""
        for _ in range(5):
            s.sendto(q, ("127.0.0.1", p))
            try: d = s.recv(4000); break
            except OSError: pass
        ok(d[:2] == b"\0\x4d" and b"adVN=TimeMachine" in d and "NAS บ้าน".encode() in d and struct.pack(">H", 10445) in d, "ประกาศตัวผ่าน Bonjour ด้วยชื่อที่ตั้ง และพอร์ตที่ใช้จริง")
        time.sleep(5); used = (v.get("status")["mem_used"] - before) / 1e6; print(f"  แรมเพิ่มขึ้น {used:.0f} MB"); ok(used < 200, "แรมไม่เกินที่ควร")
        v.post("plugin/save", name=id, enabled=False, vpn=False, shares=[], settings={}); time.sleep(2); v.post("plugin/save", name=id, enabled=True, vpn=False, shares=[], settings={}); until(lambda: sm(f"cd mac.sparsebundle; get band0 {v.work}/tmgot")[0] == 0, "เปิดใหม่", 60); ok(hashlib.sha256(open(v.work + "/tmgot", "rb").read()).hexdigest() == h, "ปิดแล้วเปิดใหม่ ข้อมูลและรหัสผ่านเดิมยังใช้ได้")
        v.post("plugin/save", name=id, enabled=False, vpn=False, shares=[], settings={}); v.post("plugin/remove", name=id); ok(all(p["id"] != id for p in v.get("status")["plugins"]), "ลบปลั๊กอินได้")

    def boot(v, a, run=None):
        """Ubuntu จริงที่ติดตั้ง TinyNAS แล้ว มีพูล ผู้ใช้ และแชร์"""
        v.start([a]); v.install(**({"run": run} if run else {})); up(v); v.post("setup", password=PW); v.post("pool", disks=v.pick("sda"), confirm="sda"); v.post("user", name="ann", password=U); v.post("share", name="docs", users=[]); smb_ready(v, limit=40)
    def up(v):
        def answers():
            try: return not v.get("state")["fatal"]
            except (OSError, ValueError, http.client.HTTPException): return False
        until(answers, "TinyNAS ตอบ", 90)

    def linux(v):
        """ของใหม่ทั้งหมดบน Linux ที่มีอยู่แล้ว ยกเว้น UPS ซึ่งเป็นเรื่องของเจ้าของเครื่อง"""
        a = v.disk("a", 1500); boot(v, a); base = v.get("status")["version"]; ok(not v.get("status")["ups"]["can"], "UPS ปล่อยให้ Linux ดูแล"); f, h = blob(v.work, 40); put(v, "docs", f"put {f} big.bin")
        # --- ขีดจำกัด
        v.post("share", name="docs", users=[], limit=100_000_000); s = until(lambda: (s := share(v)) and not s.get("busy") and s, "ขีดจำกัดมีผล", 90); smb_ready(v); ok(fetch(v, "docs", "big.bin") == h and 40e6 < s["used"] < 50e6, "ขีดจำกัดกับแชร์ที่มีไฟล์อยู่แล้ว"); g, _ = blob(v.work, 70, "over"); r = v.smbc("docs", "ann", U, f"put {g} over.bin"); print("  SMB ตอบ", r[1][-160:].strip().splitlines()[-1:]); v.smbc("docs", "ann", U, "del over.bin"); ck = user(v); says("หน้าเว็บบอกว่าแชร์เต็ม", "เต็ม", upload, v, ck, "docs", "over.bin", open(g, "rb").read())
        # --- ลิงก์ และภาพตัวอย่าง
        l = api(v, ck, "link", share="docs", path="big.bin", days=1)["link"]; ok(hashlib.sha256(call(v, l["path_url"] + "/get")[1]).hexdigest() == h, "ลิงก์แชร์"); pics = pictures(v.work); upload(v, ck, "docs", "a.webp", pics["c.webp"]); r = call(v, "/api/files/thumb?share=docs&path=a.webp", cookie=ck); ok(r[0] == 200 and r[1][:2] == b"\xff\xd8", "ภาพตัวอย่างในกล่องที่แยกจากระบบ")
        # --- รหัสสองชั้น และรีเซ็ตด้วยไฟล์
        t = v.post("totp/begin"); codes = v.post("totp/enable", code=totp(t["secret"]), password=PW)["codes"]; refuses("รหัสสองชั้นมีผล", v.post, "login", password=PW); v.post("login", password=PW, code=codes[0]); bk = call(v, "/api/backup", cookie=v.cookie)[1]
        v.sh("touch /var/lib/tinynas/reset-2fa; systemctl restart tinynas"); up(v); v.post("login", password=PW); ok(v.sh("test -e /var/lib/tinynas/reset-2fa", check=False)[0] != 0, "ไฟล์ reset-2fa ปิดรหัสสองชั้นแล้วหายไป"); v.wait_pool("ok"); time.sleep(70)
        # --- ลงเครื่องใหม่ ดิสก์เดิม
        v.sh("systemctl stop tinynas; mv /var/lib/tinynas /root/old; systemctl start tinynas"); v.cookie = ""; up(v); ok(v.get("state")["setup"] and (b := v.get("backup/found")) and b[0]["disks"] == "sda", "ลงใหม่แล้วเห็นสำเนาในดิสก์"); v.post("backup/restore", uuid=b[0]["uuid"], password=PW); time.sleep(4); up(v); v.post("login", password=PW); v.wait_pool("ok"); smb_ready(v, limit=40); ok(fetch(v, "docs", "big.bin") == h and share(v)["limit"] == 100_000_000, "กู้คืนแล้วใช้ต่อได้ทันที")
        v.post("backup/restore", file=base64.b64encode(bk).decode(), password=PW, admin=PW); time.sleep(4); up(v); v.post("login", password=PW, code=codes[1]); v.wait_pool("ok"); ok(v.get("status")["totp"]["on"], "กู้จากไฟล์ก็ได้"); v.post("totp/disable", password=PW, code=codes[2])
        # --- รุ่นใหม่จากอินเทอร์เน็ต
        v.upload(open(os.path.join(OUT, "test-app.run"), "rb").read()); u = v.get("status")["update"]; ok(not u["signed"], "ไฟล์ .run ที่ไม่มีลายเซ็นมีคำเตือน"); refuses("ลายเซ็นของกุญแจอื่นไม่รับ", v.upload, open(os.path.join(OUT, "test-next.run"), "rb").read()); switch(v); settled(v, base + "-app"); v.wait_pool("ok"); w = Web(14480); releases(w); v.post("release/check"); r = v.get("status")["release"]; ok(r["latest"] == "99.0.0" and r["can"], "เห็นรุ่นใหม่")
        n = "tinynas-99.0.0-linux.run"; keep = w.files[n]; bad = bytearray(keep); bad[-9] ^= 1; w.files[n] = bytes(bad); refuses("ไฟล์ที่ถูกแก้กลางทางไม่ติดตั้ง", v.post, "release/install", name=""); w.files[n] = keep; v.post("release/install", name=""); ok(v.get("status")["update"]["signed"], "โหลดและตรวจลายเซ็นแล้ว"); refuses("บน Linux ยังต้องใส่รหัสผู้ดูแล", v.post, "update/switch"); switch(v); settled(v, "99.0.0"); v.wait_pool("ok"); smb_ready(v, limit=40); ok(fetch(v, "docs", "big.bin") == h, "อัปเดตจากอินเทอร์เน็ตแล้วไฟล์อยู่ครบ"); w.close()
        left = v.out("sh /opt/tinynas/app/uninstall.sh >/dev/null; ls -d /opt/tinynas /etc/systemd/system/tinynas* /sys/fs/cgroup/*/tinynas* 2>/dev/null", check=False); ok(not left, "ถอนแล้วไม่มีของค้าง " + left)

    def of(rel, f):
        g = lambda v: f(v); g.release = rel; return g
    out = dict(linuxextra=of("noble", linux), linuxextra26=of("resolute", linux), linuxtime=of("noble", lambda v: timemachine(v, boot)), settings=settings, ups=ups, quota=quota, links=links, release=release, timemachine=timemachine)
    return out
