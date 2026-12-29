"""Suites for what 0.13.0 added: settings backup, two-step sign-in, share links, previews, limits per share, UPS, new versions from the internet, and Time Machine"""
import base64, hashlib, hmac, http.client, http.server, io, json, os, shutil, socket, struct, subprocess, tempfile, threading, time, urllib.parse, urllib.request, zipfile
from vm import VM, OUT, ROOT, free_port
import plugins

def totp(secret, at=None):
    k = base64.b32decode(secret + "=" * (-len(secret) % 8)); h = hmac.new(k, struct.pack(">Q", int((at or time.time()) // 30)), "sha1").digest(); o = h[19] & 15
    return f"{(struct.unpack('>I', h[o:o + 4])[0] & 0x7fffffff) % 1000000:06d}"

class Web:
    """a small server the NAS sees at 10.0.2.2"""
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
    """a version list signed with the test key, made like dist does for a release"""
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
        """Two-step sign-in and heartbeat, then moves the settings to a new USB drive, both from the disks and from a file"""
        a = v.disk("a", 900); make(v, [a], ["sda"]); v.post("user", name="bob", password=U + "b"); v.post("share", name="งาน", users=["ann"], readers=["bob"]); f, h = blob(v.work, 5); put(v, "docs", f"put {f} big.bin")
        # --- heartbeat
        w = Web(); url = f"http://10.0.2.2:{w.port}/ping/secret-1"; w.code = 500; refuses("a monitoring service that answers wrongly isn't saved", v.post, "watch", server=url); refuses("strange addresses are refused", v.post, "watch", server="file:///etc/passwd"); w.code = 200
        v.post("watch", server=url); s = v.get("status"); ok(s["watch"]["on"] and s["watch"]["host"] == f"10.0.2.2:{w.port}" and "secret-1" not in json.dumps(s) and w.hits[-1][0] == "/ping/secret-1" and w.hits[-1][1]["User-Agent"] == "TinyNAS", "the heartbeat is sent at once, and the web page doesn't show the secret link")
        # --- two-step sign-in
        t = v.post("totp/begin"); ok(t["qr"].startswith("data:image/png") and "secret=" + t["secret"] in t["url"], "gives a QR code for the authenticator app")
        refuses("a wrong password can't turn it on", v.post, "totp/enable", code=totp(t["secret"]), password="wrong-pass-1"); refuses("a wrong code can't turn it on", v.post, "totp/enable", code="000000", password=PW)
        time.sleep(max(0, time.time() % 30 - 20)); codes = v.post("totp/enable", code=totp(t["secret"], time.time() - 30), password=PW)["codes"]; ok(len(set(codes)) == 8, "turning it on gives 8 recovery codes"); ck, v.cookie = v.cookie, ""
        ok(v.get("state")["totp"], "the sign-in page knows it must ask for the code"); refuses("the password alone doesn't get in", v.post, "login", password=PW); refuses("the right code with a wrong password doesn't get in", v.post, "login", password="wrong-pass-1", code=totp(t["secret"]))
        c = totp(t["secret"]); v.post("login", password=PW, code=c); ok(v.get("status")["totp"] == dict(on=True, codes=8), "the password and the 6-digit code get in"); refuses("the same code can't be used twice", v.post, "login", password=PW, code=c)
        v.post("login", password=PW, code=codes[0].lower()); ok(v.get("status")["totp"]["codes"] == 7, "a recovery code works instead"); refuses("a recovery code only works once", v.post, "login", password=PW, code=codes[0])
        # --- backup
        r = call(v, "/api/backup", cookie=v.cookie); f = r[1]; ok(r[0] == 200 and f[:8] == b"TNASSET1" and b"ann" not in f and ".tnb" in r[2]["Content-Disposition"], f"downloading an encrypted backup file {len(f)} bytes"); ok(call(v, "/api/backup")[0] == 401 and call(v, "/api/backup/found")[0] == 401, "someone not signed in can't take it")
        time.sleep(70)  # the care round writes a copy to the disks
        n = len(w.hits); v.post("power", action="off"); v.wait_off()
        # --- a new USB drive, the same disks
        shutil.copy(os.path.join(OUT, "tinynas.img"), v.usb); before = hashlib.sha256(open(a, "rb").read()).hexdigest(); v.cookie = ""; v.start([a]); found = v.get("backup/found"); ok(len(found) == 1 and found[0]["disks"] == "sda" and abs(found[0]["time"] - time.time()) < 900, "the new USB drive sees the copy on the disks")
        b64 = base64.b64encode(f).decode(); refuses("a wrong password can't restore", v.post, "backup/restore", uuid=found[0]["uuid"], password="wrong-pass-1"); refuses("a damaged file can't be restored", v.post, "backup/restore", file=base64.b64encode(f[:-1] + b"x").decode(), password=PW)
        ok(v.get("state")["setup"], "after a failed restore a new setup is still possible"); v.post("backup/restore", uuid=found[0]["uuid"], password=PW); time.sleep(5); v.wait_up(); refuses("two-step sign-in is still on after restoring", v.post, "login", password=PW)
        v.post("login", password=PW, code=codes[1]); v.wait_pool("ok"); smb_ready(v); s = v.get("status"); ok([u["name"] for u in s["users"]] == ["ann", "bob"] and share(v, "งาน")["readers"] == ["bob"] and fetch(v, "docs", "big.bin") == h, "users, shares, rights and files are all back"); ok(s["watch"]["on"] and s["totp"]["codes"] == 6, "the heartbeat and recovery codes are back too"); until(lambda: len(w.hits) > n, "the heartbeat after restoring", 90)
        ok(call(v, "/api/backup/found")[0] == 401, "after the setup strangers can't look for copies")
        # --- restoring from a file on a machine in use, and a lost phone
        v.post("user/delete", name="bob"); refuses("restoring over it needs the current admin password", v.post, "backup/restore", file=b64, password=PW); v.post("backup/restore", file=b64, password=PW, admin=PW); time.sleep(5); v.wait_up(); v.post("login", password=PW, code=codes[2]); v.wait_pool("ok"); ok(len(v.get("status")["users"]) == 2, "restoring from a file over the old settings works")
        v.post("power", action="off"); v.wait_off(); v.usb_cmd("mcopy", "-o", "-", "::/reset-2fa.txt", input=b""); v.cookie = ""; v.start([a]); ok(not v.get("state")["totp"], "a reset-2fa file on the USB drive turns off two-step sign-in"); v.post("login", password=PW)
        ok(b"RESET" not in v.usb_cmd("mdir", "::/").upper(), "the file is deleted after use"); w.close()

    def ups(v):
        """A real power failure over USB: warns, then shuts down before the battery is empty, for both kinds, and when the cable drops during the failure"""
        from upsim import UPS
        a = v.disk("a", 900); u = UPS(); v.extra = u.args(); make(v, [a], ["sda"]); st = lambda: v.get("status")["ups"]
        s = until(lambda: (s := st()).get("state") and s, "sees the UPS", 60); ok(s["name"] == "Test Power Back-UPS 650" and s["state"]["percent"] == 100 and not s["state"]["on_battery"] and s["state"]["seconds"] == 3600, f"sees an HID UPS {s['name']}")
        refuses("wrong limits are refused", v.post, "ups", percent=99, minutes=0); v.post("ups", percent=40, minutes=0); ok(st()["stop_percent"] == 40, "limits can be set")
        u.ac, u.percent = False, 80; until(lambda: st()["state"]["on_battery"], "on battery", 30); time.sleep(12); ok(st()["state"]["percent"] == 80 and v.p.poll() is None, "power is out but the battery is fine, the machine stays on"); u.ac = True; until(lambda: not st()["state"]["on_battery"], "power is back", 30); ok(True, "back to normal when the power returns")
        f, h = blob(v.work, 5); put(v, "docs", f"put {f} big.bin"); u.ac, u.percent = False, 39; t = time.time(); v.wait_off(60); ok(True, f"the battery reached the limit, the machine shut down by itself in {time.time() - t:.0f} seconds"); u.close()
        ok("reboot: Power down" in open(v.log, errors="replace").read(), "it was a normal shutdown"); m = UPS(megatec=True); v.extra = m.args(); v.start([a]); v.post("login", password=PW); v.wait_pool("ok"); smb_ready(v); ok(fetch(v, "docs", "big.bin") == h, "the files are all there")
        s = until(lambda: (s := st()).get("state") and s, "sees the UPS", 60); ok("0665:5161" in s["name"] and s["state"]["percent"] == -1, f"sees a Megatec UPS {s['name']}"); m.ac = False; until(lambda: st()["state"]["on_battery"], "on battery", 30); m.low = True; v.wait_off(60); ok(True, "the UPS says the battery is low, the machine shuts down by itself"); m.close()
        u = UPS(); v.extra = u.args(); v.start([a]); v.post("login", password=PW); until(lambda: st().get("state"), "sees the UPS", 60); u.ac = False; until(lambda: st()["state"]["on_battery"], "on battery", 30); u.dead = True; t = time.time(); v.wait_off(120); ok(time.time() - t > 45, f"lost the UPS during a power failure, waits a minute and shuts down ({time.time() - t:.0f} seconds)"); u.close()

    def quota(v):
        """Limits per share: existing shares with files, answers that the disk is full, enlarging, restore points and reboots"""
        a = v.disk("a", 1500); make(v, [a], ["sda"]); smb_ready(v); f, h = blob(v.work, 40); put(v, "docs", f"put {f} big.bin; mkdir งาน; cd งาน; put {f} two.bin"); v.post("snapshot/create"); old = v.get("snapshots")[0]["id"]
        refuses("too small", v.post, "share", name="docs", users=[], limit=1000); refuses("less than is used", v.post, "share", name="docs", users=[], limit=10**15 * 10**5)
        v.post("share", name="docs", users=[], limit=150_000_000); s = until(lambda: (s := share(v)) and not s.get("busy") and s, "the limit works", 90); ok(80e6 < s["used"] < 90e6, f"an existing share with files can get a limit, used {s['used'] / 1e6:.0f} MB"); smb_ready(v)
        ok(fetch(v, "docs", "big.bin") == h and fetch(v, "docs", "งาน/two.bin") == h, "the old files are all there"); says("a limit below what is already used", "already uses", v.post, "share", name="docs", users=[], limit=70_000_000)
        g, _ = blob(v.work, 90, "over"); r = v.smbc("docs", "ann", U, f"put {g} over.bin"); ok("NT_STATUS_DISK_FULL" in r[1], "over the limit SMB answers that the disk is full " + r[1][-120:].strip()); v.smbc("docs", "ann", U, "del over.bin")
        ck = user(v); says("over the limit through the web page", "size set by the admin", upload, v, ck, "docs", "over.bin", open(g, "rb").read()); ls = lambda: json.loads(call(v, "/api/files/list?share=docs&path=", cookie=ck)[1]); l = until(lambda: (l := ls())["free"] > 40e6 and l, "space comes back after deleting", 45); ok(40e6 < l["free"] < 75e6 and all("over" not in e["name"] for e in l["entries"]), f"the web page shows the free space of the share {l['free'] / 1e6:.0f} MB")
        v.post("share", name="free", users=[]); put(v, "free", f"put {g} g.bin"); says("moving into a full share", "enough space", api, v, ck, "move", share="free", paths=["g.bin"], to="docs", path=""); ok(fetch(v, "free", "g.bin") == hashlib.sha256(open(g, "rb").read()).hexdigest(), "after a failed move the source is still complete")
        api(v, ck, "move", share="docs", paths=["big.bin"], to="free", path=""); ok(fetch(v, "free", "big.bin") == h, "moving out of a limited share works"); time.sleep(1.1); v.post("snapshot/create"); ids = [x["id"] for x in v.get("snapshots")]; new = next(i for i in ids if i != old)
        names = lambda i, p="": sorted(e["name"] for e in v.get("snapshots/browse?" + urllib.parse.urlencode(dict(snap=i, share="docs", path=p)))["entries"]); ok("big.bin" in names(old) and names(new) == ["งาน"] and names(new, "งาน") == ["two.bin"], "restore points from before and after the limit both open")
        v.post("snapshot/restore", snap=old, share="docs", path="big.bin", label="2026-12-24 22.00"); until(lambda: (x := v.get("status")["snaps"]["restore"]) and not x["running"] and (not x.get("error") or x), "restore"); x = v.get("status")["snaps"]["restore"]; ok(not x.get("error") and fetch(v, "docs", "big.bin") == h, f"a file from before the limit can be restored {x}")
        v.post("power", action="reboot"); time.sleep(4); v.wait_up(); v.post("login", password=PW); v.wait_pool("ok"); smb_ready(v); r = v.smbc("docs", "ann", U, f"put {g} a; put {g} b"); ok("NT_STATUS_DISK_FULL" in r[1], "the limit still works after a reboot"); v.smbc("docs", "ann", U, "del a; del b")
        v.post("share", name="docs", users=[], limit=0); time.sleep(3); smb_ready(v); r = v.smbc("docs", "ann", U, f"put {g} a; put {g} b"); ok(r[0] == 0 and "FULL" not in r[1] and not share(v).get("limit"), "without the limit writing goes on")
        v.post("snapshot/delete", snap="all")
        ok(not v.get("snapshots"), "restore points can be deleted"); v.post("share/delete", name="docs"); v.post("share", name="docs", users=[], limit=300_000_000); smb_ready(v); ok(fetch(v, "docs", "งาน/two.bin") == h, "after removing and adding the share again all files are there")
        ok("panic" not in open(v.log, errors="replace").read(), "nothing crashed")

    def pictures(work):
        from PIL import Image
        m = Image.effect_noise((3000, 2000), 90).convert("RGB"); m.paste((255, 0, 0), (0, 0, 1500, 2000)); m.paste((0, 0, 255), (1500, 0, 3000, 2000)); out = {}
        for n, k in (("a.jpg", dict(format="JPEG", quality=90)), ("b.png", dict(format="PNG")), ("c.webp", dict(format="WEBP")), ("d.gif", dict(format="GIF"))): b = io.BytesIO(); (m.convert("P") if n[0] == "d" else m).save(b, **k); out[n] = b.getvalue()
        x = m.getexif(); x[0x112] = 6; b = io.BytesIO(); m.save(b, "JPEG", exif=x); out["หมุน.jpg"] = b.getvalue(); return out

    def links(v):
        """Temporary share links and previews: they open only what was shared, end when they should, and evil pictures can't hurt the system"""
        from PIL import Image
        a = v.disk("a", 1500); make(v, [a], ["sda"]); v.post("user", name="bob", password=U); v.post("share", name="งาน", users=["ann"], readers=["bob"]); smb_ready(v); ck, bob = user(v), user(v, "bob"); f, h = blob(v.work, 20); data = open(f, "rb").read()
        [api(v, ck, "mkdir", share="งาน", path="", name="รูป"), api(v, ck, "mkdir", share="งาน", path="รูป", name="ย่อย")]
        upload(v, ck, "งาน", "big.bin", data); upload(v, ck, "งาน", "ลับ.txt", b"secret"); upload(v, ck, "งาน", "ใน.txt", b"inside", "รูป/ย่อย"); pics = pictures(v.work); [upload(v, ck, "งาน", n, d, "รูป") for n, d in pics.items()]
        one, many = api(v, ck, "link", share="งาน", path="big.bin", days=1)["link"], api(v, ck, "link", share="งาน", path="รูป", days=7)["link"]; refuses("someone who can only view can't make a link", api, v, bob, "link", share="งาน", path="big.bin", days=1); refuses("too long", api, v, ck, "link", share="งาน", path="big.bin", days=91); refuses("can't leave the share", api, v, ck, "link", share="งาน", path="../docs", days=1)
        u = one["path_url"]; r = call(v, u); ok(r[0] == 200 and "big.bin" in r[1].decode() and "default-src 'none'" in r[2]["Content-Security-Policy"] and "noindex" in r[2]["X-Robots-Tag"], "the link opens without signing in"); r = call(v, u + "/get?dl=1"); ok(hashlib.sha256(r[1]).hexdigest() == h and "attachment" in r[2]["Content-Disposition"], "a 20 MB file downloads the same"); r = call(v, u + "/get", Range="bytes=100-199"); ok(r[0] == 206 and r[1] == data[100:200], "a download can be continued")
        d = many["path_url"]; page = call(v, d)[1].decode(); ok("a.jpg" in page and "ย่อย" in page and "ลับ.txt" not in page, "a folder link only shows what is inside"); q = lambda p, w="": call(v, d + w + "?p=" + urllib.parse.quote(p)); ok(q("ย่อย/ใน.txt", "/get")[1] == b"inside" and "ใน.txt" in q("ย่อย")[1].decode(), "folders inside can be opened")
        ok(all(q(p, w)[0] == 404 for p in ("../ลับ.txt", "..", "/etc/passwd", "ย่อย/../../ลับ.txt", ".x", "ไม่มี") for w in ("", "/get", "/zip")), "can't leave the folder of the link"); z = zipfile.ZipFile(io.BytesIO(call(v, d + "/zip")[1])); ok(z.testzip() is None and z.read("รูป/ย่อย/ใน.txt") == b"inside" and z.read("รูป/a.jpg") == pics["a.jpg"], f"the whole folder as a zip {len(z.namelist())} items")
        ok(call(v, "/_s/" + "A" * 26)[0] == 404 and call(v, "/_s/")[0] == 404 and call(v, u, "POST")[0] in (404, 405) and call(v, u[:-1])[0] == 404, "links can't be guessed or written to"); l = json.loads(call(v, "/api/files/links", cookie=ck)[1]); ok(len(l["links"]) == 2 and not l["public"] and json.loads(call(v, "/api/files/links", cookie=bob)[1])["links"] == [], "everyone only sees their own links"); refuses("someone else's link can't be cancelled", api, v, bob, "unlink", id=one["id"])
        ok({x["by"] for x in v.get("status")["links"]["all"]} == {"ann"} and one["path_url"] not in json.dumps(v.get("status")), "the admin sees the list but not the links themselves")
        # --- previews
        th = lambda p, c=ck: call(v, "/api/files/thumb?" + urllib.parse.urlencode(dict(share="งาน", path=p)), cookie=c); t = time.time()
        for n in pics:
            r = th("รูป/" + n); assert r[0] == 200, (n, r); m = Image.open(io.BytesIO(r[1])); px = m.convert("RGB").getpixel((m.width // 2, 5) if n == "หมุน.jpg" else (5, m.height // 2)); ok(max(m.size) <= 160 and px[0] > 150 > px[2], f"the preview of {n} {m.size} {len(r[1])} bytes")
        first = time.time() - t; t = time.time(); [th("รูป/" + n) for n in pics]; ok(time.time() - t < first, f"the first time {first:.1f} seconds, later ones come from storage {time.time() - t:.1f} seconds"); ok(th("รูป/a.jpg", "")[0] == 401 and th("ลับ.txt")[0] == 400 and th("../a.jpg")[0] >= 400, "needs a sign-in, and only for pictures in shares")
        big = bytearray(pics["b.png"]); big[16:24] = struct.pack(">II", 60000, 60000); upload(v, ck, "งาน", "ระเบิด.png", bytes(big)); upload(v, ck, "งาน", "เสีย.jpg", pics["a.jpg"][:5000]); upload(v, ck, "งาน", "ปลอม.webp", os.urandom(50000)); m = v.get("status")["mem_used"]; ok([th(p)[0] for p in ("ระเบิด.png", "เสีย.jpg", "ปลอม.webp")] == [400] * 3 and v.get("status")["mem_used"] < m + 60e6, "pictures that are damaged or claim to be huge are refused without using memory"); ok(th("รูป/a.jpg")[0] == 200, "afterwards everything still works")
        # --- links that end
        v.post("power", action="reboot"); time.sleep(4); v.wait_up(); v.post("login", password=PW); v.wait_pool("ok"); until(lambda: call(v, u)[0] == 200, "the link after a reboot", 30); ok(True, "after a reboot the link still works"); ck = user(v)
        api(v, ck, "unlink", id=one["id"]); ok(call(v, u)[0] == 404 and call(v, u + "/get")[0] == 404, "a cancelled link stops at once"); v.post("share", name="งาน", users=["bob"], readers=["ann"]); ok(call(v, d)[0] == 404, "its creator lost access, the link stops too"); v.post("share", name="งาน", users=["ann", "bob"]); ok(call(v, d)[0] == 200, "access is back, the link is back"); v.post("links/remove", name=many["id"]); ok(call(v, d)[0] == 404 and not v.get("status")["links"]["all"], "the admin can cancel it")
        refuses("can't be opened to outsiders before VPN is on", v.post, "links/public", enabled=True)

    def release(v):
        """New versions from the internet: a list with a wrong signature isn't trusted, nothing installs by itself, and the web page does it all"""
        a = v.disk("a", 1500); short_trial(v, 60); make(v, [a], ["sda"]); base = v.get("status")["version"]; v.upload(bundle("app")); u = v.get("status")["update"]; ok(u["other"] == base + "-app" and not u["signed"], "unsigned files are still accepted, but marked")
        refuses("an unsigned version needs the admin password", v.post, "update/switch"); refuses("a wrong password can't switch", v.post, "update/switch", password="wrong-pass-1"); refuses("a signature of another key is refused", v.upload, bundle("next")); ok(v.get("status")["update"]["other"] == base + "-app", "the other slot isn't touched"); switch(v); settled(v, base + "-app"); v.wait_pool("ok"); st = lambda: v.get("status")["release"]
        w = Web(14480); releases(w); keep = dict(w.files); w.files = {"x": b""}; says("the server has no list yet", "no update list to check yet", v.post, "release/check")
        w.files = dict(keep, **{"tinynas.json": keep["tinynas.json"].replace(b"99.0.0", b"99.0.1")}); refuses("a changed list isn't trusted", v.post, "release/check"); ok(not st().get("latest"), "no version from an untrusted list is shown"); w.files = dict(keep); v.post("release/check"); s = st(); ok(s["latest"] == "99.0.0" and s["newer"] and [p["id"] for p in s["plugins"]] == ["web", "webdav"], "sees the new version and the plugin list")
        ok(all(h["User-Agent"] == "TinyNAS" and "Cookie" not in h for _, h in w.hits), "sends nothing about the machine"); n = "tinynas-99.0.0.update"; bad = bytearray(keep[n]); bad[len(bad) // 2] ^= 1; w.files[n] = bytes(bad); refuses("a file changed on the way isn't installed", v.post, "release/install", name=""); ok(v.get("status")["update"].get("other") in (None, "", base), "the other slot has no broken version"); w.files = dict(keep)
        v.post("release/auto", enabled=False); ok(not st()["auto"], "automatic checks can be turned off"); v.post("release/auto", enabled=True); w.slow = .01
        r = subprocess.run(["node", os.path.join(ROOT, "test/extra_ui.js")], input=json.dumps(dict(url=f"http://127.0.0.1:{v.web}", pw=PW, user="ann", upw=U, shots=os.environ.get("SHOTS", v.work), watch=f"http://10.0.2.2:14480/tinynas.json", backup=v.work + "/s.tnb")), capture_output=True, text=True, timeout=420)
        for l in r.stdout.splitlines(): print("  [browser]", l, flush=True)
        ok(r.returncode == 0, "everything new in the web page, in the browser " + r.stderr[-1500:]); s = settled(v, "99.0.0"); ok(s["other"] == base + "-app", "switches to the downloaded version and confirms by itself"); ok(not st()["newer"] if st().get("latest") else True, "doesn't offer the update again"); w.close()

    def timemachine(v, linux=None):
        """Time Machine: the disk a Mac sees has all properties, reading and writing work, the size is as set, and memory stays small"""
        v.fwd = [10445]; a = v.disk("a", 1500)
        if linux: linux(v, a)
        else: make(v, [a], ["sda"])
        id = v.upload(plugins.tnp("timemachine"), path="plugin/upload", limit=300)["id"]; view = lambda: next(p for p in v.get("status")["plugins"] if p["id"] == id); p = view(); ok(set(p["perms"]) == {"network", "port:tcp/10445:false", "port:udp/5353:false"} and not p["need_pass"], f"only asks for what it uses {p['perms']}")
        refuses("a short password is refused or doesn't run", lambda: (v.post("plugin/save", name=id, enabled=True, vpn=False, shares=[], settings=dict(password="", size="200", name="NAS บ้าน"))))
        v.post("plugin/save", name=id, enabled=True, vpn=False, shares=[], settings=dict(password="mac-pass-1", size="0", name="NAS บ้าน")); until(lambda: (p := view())["state"] == "error" and "50 to 100000 GB" in p["detail"], "no limit is refused, with the reason", 60); before = v.get("status")["mem_used"]
        v.post("plugin/save", name=id, enabled=True, vpn=False, shares=[], settings=dict(password="mac-pass-1", size="200", name="NAS บ้าน")); until(lambda: (p := view())["state"] == "running" and (p.get("report") or {}).get("level") == "ok", "running", 60); print("  report", view()["report"])
        sm = lambda cmd, pw="mac-pass-1", share="TimeMachine", proto="SMB3": (r := subprocess.run(["smbclient", f"//127.0.0.1/{share}", "-p", str(v.ports[10445]), "-U", f"nas%{pw}", "-m", proto, "-c", cmd], capture_output=True, text=True, timeout=90)) and (r.returncode, r.stdout + r.stderr)
        until(lambda: sm("ls")[0] == 0, "Time Machine's SMB", 40); f, h = blob(v.work, 60); t = time.time(); r = sm(f"mkdir mac.sparsebundle; cd mac.sparsebundle; put {f} band0; get band0 {v.work}/tmgot"); ok(hashlib.sha256(open(v.work + "/tmgot", "rb").read()).hexdigest() == h, f"60 MB written and read back the same ({time.time() - t:.1f} seconds)")
        r = sm("du")[1]; print("  ", r.strip().splitlines()[-1]); ok(sm("ls", "wrong-pass")[0] != 0 and sm("ls", proto="NT1")[0] != 0, "a wrong password and SMB1 don't get in"); r = subprocess.run(["smbclient", "-L", "127.0.0.1", "-p", str(v.ports[10445]), "-U", "nas%mac-pass-1"], capture_output=True, text=True).stdout; ok("TimeMachine" in r and "docs" not in r, "only the Time Machine disk is visible")
        # Bonjour: asks by unicast, because QEMU's own network doesn't carry multicast
        p = free_port(); v.monitor(f"hostfwd_add udp:127.0.0.1:{p}-:5353"); s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.settimeout(3); q = struct.pack(">6H", 77, 0, 1, 0, 0, 0) + b"\x06_adisk\x04_tcp\x05local\0" + struct.pack(">2H", 12, 1); d = b""
        for _ in range(5):
            s.sendto(q, ("127.0.0.1", p))
            try: d = s.recv(4000); break
            except OSError: pass
        ok(d[:2] == b"\0\x4d" and b"adVN=TimeMachine" in d and "NAS บ้าน".encode() in d and struct.pack(">H", 10445) in d, "announces itself over Bonjour with the name that was set and the real port")
        time.sleep(5); used = (v.get("status")["mem_used"] - before) / 1e6; print(f"  memory grew by {used:.0f} MB"); ok(used < 200, "memory stays within what is reasonable")
        v.post("plugin/save", name=id, enabled=False, vpn=False, shares=[], settings={}); time.sleep(2); v.post("plugin/save", name=id, enabled=True, vpn=False, shares=[], settings={}); until(lambda: sm(f"cd mac.sparsebundle; get band0 {v.work}/tmgot")[0] == 0, "on again", 60); ok(hashlib.sha256(open(v.work + "/tmgot", "rb").read()).hexdigest() == h, "after turning it off and on the old data and password still work")
        v.post("plugin/save", name=id, enabled=False, vpn=False, shares=[], settings={}); v.post("plugin/remove", name=id); ok(all(p["id"] != id for p in v.get("status")["plugins"]), "the plugin can be deleted")

    def boot(v, a, run=None):
        """a real Ubuntu with TinyNAS installed, a pool, a user and a share"""
        v.start([a]); v.install(**({"run": run} if run else {})); up(v); v.post("setup", password=PW); v.post("pool", disks=v.pick("sda"), confirm="sda"); v.post("user", name="ann", password=U); v.post("share", name="docs", users=[]); smb_ready(v, limit=40)
    def up(v):
        def answers():
            try: return not v.get("state")["fatal"]
            except (OSError, ValueError, http.client.HTTPException): return False
        until(answers, "TinyNAS answers", 90)

    def linux(v):
        """everything new on an existing Linux, except the UPS, which is up to the machine's owner"""
        a = v.disk("a", 1500); boot(v, a); base = v.get("status")["version"]; ok(not v.get("status")["ups"]["can"], "the UPS is left to Linux"); f, h = blob(v.work, 40); put(v, "docs", f"put {f} big.bin")
        # --- limits
        v.post("share", name="docs", users=[], limit=100_000_000); s = until(lambda: (s := share(v)) and not s.get("busy") and s, "the limit works", 90); smb_ready(v); ok(fetch(v, "docs", "big.bin") == h and 40e6 < s["used"] < 50e6, "a limit for a share that already has files"); g, _ = blob(v.work, 70, "over"); r = v.smbc("docs", "ann", U, f"put {g} over.bin"); print("  SMB answers", r[1][-160:].strip().splitlines()[-1:]); v.smbc("docs", "ann", U, "del over.bin"); ck = user(v); says("the web page says the share is full", "size set by the admin", upload, v, ck, "docs", "over.bin", open(g, "rb").read())
        # --- links and previews
        l = api(v, ck, "link", share="docs", path="big.bin", days=1)["link"]; ok(hashlib.sha256(call(v, l["path_url"] + "/get")[1]).hexdigest() == h, "share link"); pics = pictures(v.work); upload(v, ck, "docs", "a.webp", pics["c.webp"]); r = call(v, "/api/files/thumb?share=docs&path=a.webp", cookie=ck); ok(r[0] == 200 and r[1][:2] == b"\xff\xd8", "previews in a box apart from the system")
        # --- two-step sign-in, and resetting it with a file
        t = v.post("totp/begin"); codes = v.post("totp/enable", code=totp(t["secret"]), password=PW)["codes"]; refuses("two-step sign-in works", v.post, "login", password=PW); v.post("login", password=PW, code=codes[0]); bk = call(v, "/api/backup", cookie=v.cookie)[1]
        v.sh("touch /var/lib/tinynas/reset-2fa; systemctl restart tinynas"); up(v); v.post("login", password=PW); ok(v.sh("test -e /var/lib/tinynas/reset-2fa", check=False)[0] != 0, "the reset-2fa file turns off two-step sign-in and disappears"); v.wait_pool("ok"); time.sleep(70)
        # --- a new installation, the same disks
        v.sh("systemctl stop tinynas; mv /var/lib/tinynas /root/old; systemctl start tinynas"); v.cookie = ""; up(v); ok(v.get("state")["setup"] and (b := v.get("backup/found")) and b[0]["disks"] == "sda", "a new installation sees the copy on the disks"); v.post("backup/restore", uuid=b[0]["uuid"], password=PW); time.sleep(4); up(v); v.post("login", password=PW); v.wait_pool("ok"); smb_ready(v, limit=40); ok(fetch(v, "docs", "big.bin") == h and share(v)["limit"] == 100_000_000, "works right after restoring")
        v.post("backup/restore", file=base64.b64encode(bk).decode(), password=PW, admin=PW); time.sleep(4); up(v); v.post("login", password=PW, code=codes[1]); v.wait_pool("ok"); ok(v.get("status")["totp"]["on"], "restoring from a file works too"); v.post("totp/disable", password=PW, code=codes[2])
        # --- new versions from the internet
        v.upload(open(os.path.join(OUT, "test-app.run"), "rb").read()); u = v.get("status")["update"]; ok(not u["signed"], "a .run file without a signature gets a warning"); refuses("a signature of another key is refused", v.upload, open(os.path.join(OUT, "test-next.run"), "rb").read()); switch(v); settled(v, base + "-app"); v.wait_pool("ok"); w = Web(14480); releases(w); v.post("release/check"); r = v.get("status")["release"]; ok(r["latest"] == "99.0.0" and r["can"], "sees the new version")
        n = "tinynas-99.0.0-linux.run"; keep = w.files[n]; bad = bytearray(keep); bad[-9] ^= 1; w.files[n] = bytes(bad); refuses("a file changed on the way isn't installed", v.post, "release/install", name=""); w.files[n] = keep; v.post("release/install", name=""); ok(v.get("status")["update"]["signed"], "downloaded, and the signature checked"); refuses("on Linux the admin password is still needed", v.post, "update/switch"); switch(v); settled(v, "99.0.0"); v.wait_pool("ok"); smb_ready(v, limit=40); ok(fetch(v, "docs", "big.bin") == h, "after updating from the internet all files are there"); w.close()
        left = v.out("sh /opt/tinynas/app/uninstall.sh >/dev/null; ls -d /opt/tinynas /etc/systemd/system/tinynas* /sys/fs/cgroup/*/tinynas* 2>/dev/null", check=False); ok(not left, "nothing left after uninstalling " + left)

    def of(rel, f):
        g = lambda v: f(v); g.release = rel; return g
    out = dict(linuxextra=of("noble", linux), linuxextra26=of("resolute", linux), linuxtime=of("noble", lambda v: timemachine(v, boot)), settings=settings, ups=ups, quota=quota, links=links, release=release, timemachine=timemachine)
    return out
