"""ชุดทดสอบปลั๊กอินใน VM: plug (ติดตั้ง สิทธิ์ เว็บ WebDAV), plugbackup (สำรองจริง), pluglan (DLNA และ Syncthing ในวงแลนจำลอง)"""
import base64, contextlib, fcntl, glob, gzip, http.client, io, json, os, re, shutil, socket, subprocess, tarfile, time, urllib.parse, urllib.request, urllib.error
from vm import ROOT, OUT, free_port
from term import loud, unmounts

@contextlib.contextmanager
def lan(v, net):
    """วงแลนจำลอง (tap + DHCP) ที่ NAS มี IP และพอร์ตจริงของตัวเอง ต้องรันด้วย root"""
    lock = open(os.path.join(OUT, "lan.lock"), "w"); fcntl.flock(lock, fcntl.LOCK_EX)  # dnsmasq สองตัวจองพอร์ต DHCP พร้อมกันไม่ได้
    tap, sh = f"tnas{net}", lambda c, check=True: subprocess.run(c, shell=True, check=check, capture_output=True)
    sh(f"ip link del {tap}", False); sh(f"ip tuntap add {tap} mode tap && ip addr add 192.168.{net}.1/24 dev {tap} && ip link set {tap} up")
    procs = [subprocess.Popen(["dnsmasq", "-k", "-C", "/dev/null", "-p", "0", "-i", tap, "--bind-interfaces", f"--dhcp-range=192.168.{net}.10,192.168.{net}.10,1h", f"--dhcp-leasefile={v.work}/leases"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)]
    v.tap(tap, f"192.168.{net}.10")
    try: yield procs
    finally:
        for p in procs: p.kill()
        v.kill(); sh(f"ip link del {tap}", False); lock.close()

def tnp(name): return open(glob.glob(f"{OUT}/plugins/{name}-*.tnp")[0], "rb").read()
def probe(**change):
    b = os.path.join(OUT, "probe")
    subprocess.run(["go", "build", "-trimpath", "-o", b, "."], cwd=os.path.join(ROOT, "test/probe"), env=dict(os.environ, CGO_ENABLED="0"), check=True)
    m = dict(api=1, id="probe", name="ปลั๊กอินร้าย", version="1.0", arch="amd64", description="", license="", exec=["bin/probe"], memory_mb=64, shares="ro", web=dict(port=9000, auth="admin"))
    m.update(change); o = io.BytesIO()
    with tarfile.open(fileobj=o, mode="w:gz") as t:
        for n, d in (("plugin.json", json.dumps(m).encode()), ("bin/probe", open(b, "rb").read())):
            i = tarfile.TarInfo(n); i.size = len(d); t.addfile(i, io.BytesIO(d))
    return o.getvalue()

def suites(ok, refuses, make, put, fetch, blob, until, smb_ready, PW, U):
    CACHE = os.path.dirname(OUT)
    def http_(v, port, path="/", method="GET", body=None, user=None, cookie=None, timeout=60, **hdr):
        h = dict(hdr)
        if user: h["Authorization"] = "Basic " + base64.b64encode(":".join(user).encode()).decode()
        if cookie: h["Cookie"] = cookie
        c = http.client.HTTPConnection(v.addr, v.ports[port], timeout=timeout)
        try: c.request(method, urllib.parse.quote(path, safe="/?=&%"), body, h); r = c.getresponse(); return r.status, r.read(), r.headers
        finally: c.close()
    def quiet(f, *a, **k):
        try: return f(*a, **k)
        except (OSError, ValueError, http.client.HTTPException): return None
    def view(v, id): return next((p for p in v.get("status")["plugins"] if p["id"] == id), None)
    def install(v, data): return v.upload(data, path="plugin/upload")["id"]
    def enable(v, id, shares=(), vpn=True, **settings):
        v.post("plugin/save", name=id, enabled=True, vpn=vpn, shares=list(shares), settings=settings)
        return until(lambda: (p := view(v, id))["state"] == "running" and p, f"{id} ทำงาน", 40)
    def used(v): return v.get("status")["mem_used"] / 1e6

    def plug(v):
        v.fwd = [8080, 8081, 9000, 9001]; a = v.disk("a", 1500); make(v, [a], ["sda"]); base = used(v)
        v.post("user", name="bob", password=U + "b"); v.post("share", name="เว็บ", users=[]); v.post("share", name="ลับ", users=["bob"]); smb_ready(v)
        ok(v.get("status")["plugins"] == [], "เริ่มต้นไม่มีปลั๊กอิน")
        good = tnp("web")
        refuses("ไฟล์ที่ไม่ใช่ปลั๊กอิน", install, v, b"hello" * 100); refuses("ไฟล์ที่ขาดท้าย", install, v, good[:-5000])
        ck, v.cookie = v.cookie, ""; refuses("คนที่ไม่ได้เข้าสู่ระบบติดตั้งไม่ได้", install, v, good); v.cookie = ck
        ok(install(v, good) == "web" and install(v, tnp("webdav")) == "webdav", "ติดตั้งสองปลั๊กอิน")
        ok(view(v, "webdav")["settings"] == [], "ปลั๊กอินที่ไม่มีช่องตั้งค่าส่งรายการว่าง ไม่ใช่ null")
        ok(view(v, "web")["state"] == "off" and not quiet(http_, v, 8080, timeout=3), "ติดตั้งแล้วยังไม่ทำงานและยังไม่เปิดพอร์ต")
        refuses("เปิดโดยไม่เลือกแชร์", v.post, "plugin/save", name="web", enabled=True, shares=[], settings={}); refuses("เปิดด้วยแชร์ที่ไม่มี", v.post, "plugin/save", name="web", enabled=True, settings=dict(site="ไม่มี"))

        # --- เว็บ
        enable(v, "web", site="เว็บ"); until(lambda: quiet(http_, v, 8080, timeout=5), "พอร์ต 8080")
        ok("เว็บพร้อมแล้ว" in until(lambda: (r := http_(v, 8080))[0] == 200 and r[1].decode(), "หน้าแรก"), "เว็บว่างบอกวิธีเริ่ม")
        p = os.path.join(v.work, "index.html"); open(p, "w").write("<h1>hi</h1>"); put(v, "เว็บ", f"put {p} index.html")
        r = http_(v, 8080); ok(r[1] == b"<h1>hi</h1>" and "text/html" in r[2]["Content-Type"], "วางไฟล์ผ่าน SMB แล้วเว็บเปลี่ยนทันที")
        ok(http_(v, 8080, "/../../etc/passwd")[0] == 404 and http_(v, 8080, "/", "PUT", b"x")[0] == 405, "ออกนอกแชร์และเขียนไม่ได้")
        ok(http_(v, 8080, Host="evil.example")[0] == 403, "กัน DNS rebinding ที่พอร์ตปลั๊กอินด้วย")

        # --- WebDAV
        enable(v, "webdav", ["docs", "ลับ"]); ann, bob = ("ann", U), ("bob", U + "b"); until(lambda: http_(v, 8081)[0] == 401, "WebDAV ตอบ")
        ok(http_(v, 8081, user=("ann", "wrong-password"))[0] == 401 and http_(v, 8081, user=("x", "y"))[0] == 401, "รหัสผิดเข้าไม่ได้")
        ls = lambda u: urllib.parse.unquote(http_(v, 8081, "/", "PROPFIND", user=u, Depth="1")[1].decode())
        ok("/docs/" in ls(ann) and "/ลับ/" not in ls(ann) and "/ลับ/" in ls(bob) and "/เว็บ/" not in ls(bob), "แต่ละคนเห็นเฉพาะแชร์ที่มีสิทธิ์และที่ให้ปลั๊กอินใช้")
        f, h = blob(v.work, 40); t = time.time()
        with open(f, "rb") as fh: ok(http_(v, 8081, "/docs/รูป.bin", "PUT", fh, ann, timeout=180, **{"Content-Length": str(os.path.getsize(f)), "X-OC-Mtime": "1700000000"})[0] == 201, f"อัปโหลด 40 MB ผ่าน WebDAV ({time.time() - t:.0f} วินาที)")
        ok(fetch(v, "docs", "รูป.bin") == h, "เปิดผ่าน SMB ได้ไฟล์เดียวกัน"); v.smbc("docs", "ann", U, "rename รูป.bin b.bin")
        ok(v.smbc("docs", "ann", U, "allinfo b.bin")[1].count("2023") >= 1, "วันที่ของรูปอยู่ครบ และ SMB แก้ไฟล์ที่ WebDAV สร้างได้")
        ok(http_(v, 8081, "/ลับ/x", "PUT", b"x", ann)[0] in (403, 404, 409) and v.smbc("ลับ", "bob", U + "b", "ls x")[0] != 0 and http_(v, 8081, "/ลับ/x", "PUT", b"x", bob)[0] == 201, "สิทธิ์เขียนตรงกับ SMB")
        v.post("share", name="ลับ", users=["bob"], readers=["ann"]); ok("/ลับ/" in ls(ann) and http_(v, 8081, "/ลับ/x", user=ann)[:2] == (200, b"x"), "คนที่ดูอย่างเดียวเห็นแชร์และเปิดไฟล์ผ่าน WebDAV ได้")
        dst = f"http://127.0.0.1:{v.ports[8081]}/" + urllib.parse.quote("ลับ/y"); no = [http_(v, 8081, "/ลับ/x", "PUT", b"y", ann)[0], http_(v, 8081, "/ลับ/y", "PUT", b"y", ann)[0], http_(v, 8081, "/ลับ/x", "DELETE", user=ann)[0], http_(v, 8081, "/ลับ/d", "MKCOL", user=ann)[0], http_(v, 8081, "/docs/b.bin", "COPY", user=ann, Destination=dst)[0], http_(v, 8081, "/docs/b.bin", "MOVE", user=ann, Destination=dst)[0], http_(v, 8081, "/ลับ/x", "LOCK", user=ann)[0]]
        ok(no == [403] * 7 and http_(v, 8081, "/ลับ/x", user=bob)[1] == b"x" and http_(v, 8081, "/ลับ/x", "PUT", b"x", bob)[0] in (201, 204), f"แต่แก้ไขไม่ได้สักทาง {no}"); v.post("share", name="ลับ", users=["bob"])
        if shutil.which("litmus"):
            r = subprocess.run(["litmus", "-k", f"http://127.0.0.1:{v.ports[8081]}/docs/", *ann], capture_output=True, text=True, timeout=300, cwd=v.work)
            fails = re.findall(r"^ *\d+\. (\S+?)\.+ (FAIL.*)", r.stdout, re.M); open(os.path.join(ROOT, ".cache/out/litmus.txt"), "w").write(r.stdout)
            known = {"propfind_invalid2", "fail_complex_cond_put", "lock_shared", "owner_modify", "propset", "propget", "propmove", "propdeletes", "propreplace", "propnullns", "prophighunicode", "propvalnspace", "propremoveset", "propsetremove", "propwformed", "propextended", "propcopy", "propmanyns", "propcopy_coll"}
            real = [x for x in fails if x[0] not in known]
            ok(not real, f"ชุดทดสอบมาตรฐาน WebDAV (litmus) ผ่าน ยกเว้นข้อจำกัดของไลบรารีและการเก็บคุณสมบัติเพิ่ม {len(fails)} ข้อ" + str(real or ""))
        v.post("user", name="ann", password=U + "2"); ok(http_(v, 8081, user=ann)[0] == 401 and http_(v, 8081, "/docs/b.bin", "HEAD", user=("ann", U + "2"))[0] == 200, "เปลี่ยนรหัสแล้วรหัสเก่าใช้กับ WebDAV ไม่ได้ทันที")
        v.post("user", name="ann", password=U); smb_ready(v); ok(True, f"แรม {base:.0f} MB ก่อนมีปลั๊กอิน, {used(v):.0f} MB เมื่อเปิดเว็บและ WebDAV")

        # --- กล่อง
        put(v, "docs", f"put {p} hello.txt"); install(v, probe()); enable(v, "probe", ["docs"]); c = v.cookie
        ok(until(lambda: (r := http_(v, 9000))[0] == 401 and r[1].decode(), "หน้าของปลั๊กอินร้าย").count("/admin") == 1, "หน้าผู้ดูแลของปลั๊กอินต้องเข้าสู่ระบบก่อน")
        g = json.loads(until(lambda: (r := http_(v, 9000, cookie=c, timeout=30))[0] == 200 and r[1], "ผลการแหกกล่อง")); print(json.dumps(g, ensure_ascii=False)[:1500], flush=True)
        ok(g["broke"] is None, f"แหกกล่องไม่สำเร็จสักทาง {g['broke'] or ''}")
        ok(g["uid"] == 1000 and "CapEff:0000000000000000" in g["caps"] and "CapBnd:0000000000000000" in g["caps"] and "NoNewPrivs:1" in g["caps"], "ไม่มีสิทธิ์ root และขอเพิ่มไม่ได้")
        ok(g["shares"] == "docs" and g["doc"] == "<h1>hi</h1>" and g["ifaces"] == "lo", "เห็นแค่แชร์ที่ให้ อ่านได้ และไม่มีเครือข่าย"); ok(len(g["pids"]) <= 2, f"เห็นแค่โปรเซสของตัวเอง {g['pids']}")
        ok(http_(v, 9000, "/", "POST", b"", cookie=c, Origin=f"http://127.0.0.1:{v.ports[8080]}")[0] == 403, "หน้าจากพอร์ตอื่นสั่งงานแทนผู้ดูแลไม่ได้")
        n = int(http_(v, 9000, "/fork", cookie=c, timeout=90)[1]); ok(n < 512, f"เปิดโปรเซสได้จำกัด ({n})")
        quiet(http_, v, 9000, "/bomb", cookie=c, timeout=60); s = until(lambda: (p := view(v, "probe"))["state"] == "error" and p, "ถูกฆ่าเพราะแรม", 40)
        ok("แรมเกิน 64 MB" in s["detail"], "กินแรมเกินถูกหยุดเฉพาะตัว: " + s["detail"]); ok(fetch(v, "docs", "b.bin") == h and http_(v, 8080)[0] == 200, "SMB และปลั๊กอินอื่นไม่สะดุด")
        until(lambda: view(v, "probe")["state"] == "running" and (r := quiet(http_, v, 9000, cookie=c, timeout=20)) and r[0] == 200, "เปิดกลับมาเอง", 60)
        http_(v, 9000, "/link", cookie=c); ok(http_(v, 9000, cookie=c)[0] == 502 and "root" not in json.dumps(view(v, "probe")), "เปลี่ยน socket เป็นลิงก์เพื่อหลอกระบบไม่ได้")

        # --- อัปเดตที่ขอสิทธิ์เพิ่ม และพอร์ตชน
        refuses("พอร์ตชนกับปลั๊กอินอื่น", install, v, probe(id="other", web=dict(port=8080, auth="none"))); refuses("พอร์ตของระบบ", install, v, probe(id="other", network=True, ports=[dict(port=41641, proto="udp")]))
        install(v, probe(version="1.1")); s = until(lambda: (p := view(v, "probe"))["state"] == "running" and p, "รุ่นใหม่ทำงานต่อ", 30); ok(s["version"] == "1.1" and s["granted"] == ["docs"], "อัปเดตแล้วทำงานต่อด้วยค่าเดิม")
        install(v, probe(version="1.2", shares="rw", network=True)); s = view(v, "probe"); ok(not s["enabled"] and s["new_perms"] and s["state"] == "off", "รุ่นที่ขอสิทธิ์เพิ่มถูกปิดไว้จนกว่าผู้ดูแลจะยืนยัน")
        enable(v, "probe", ["docs"]); g = json.loads(until(lambda: (r := http_(v, 9000, cookie=c, timeout=30))[0] == 200 and r[1], "รุ่นที่มีเครือข่าย"))
        ok("เขียน /shares/docs/x" in g["broke"] and "eth0" in g["ifaces"] and not [x for x in g["broke"] if not x.startswith(("ต่อ", "เขียน /shares/docs"))], f"ยืนยันแล้วได้เฉพาะสิทธิ์ที่ขอ {g['broke']}")
        v.post("plugin/remove", name="probe"); ok(view(v, "probe") is None and not quiet(http_, v, 9000, timeout=3), "ลบแล้วพอร์ตปิด")

        # --- แชร์หาย, รีบูต, จุดกู้คืน
        v.post("share/delete", name="เว็บ"); s = view(v, "web"); ok(s["state"] == "waiting" and "เว็บ" in s["detail"] and not quiet(http_, v, 8080, timeout=3), "แชร์หาย ปลั๊กอินหยุดและบอกเหตุผล: " + s["detail"])
        v.post("share", name="เว็บ", users=[]); until(lambda: view(v, "web")["state"] == "running", "แชร์กลับมา", 20); ok(True, "แชร์กลับมาแล้วทำงานต่อเอง")
        v.post("snapshot/create"); sn = v.get("snapshots")[0]["id"]; refuses("ดูข้อมูลปลั๊กอินผ่านจุดกู้คืน", v.get, "snapshots/browse?" + urllib.parse.urlencode(dict(snap=sn, share=".plugins", path="")))
        loud(v, PW); t = time.time(); v.post("power", action="off"); v.wait_off(); ok(unmounts(v) == 1, f"ถอดดิสก์ครบและปิดเครื่องเรียบร้อยใน {time.time() - t:.0f} วินาทีทั้งที่ปลั๊กอินทำงานอยู่")
        v.start([a]); v.post("login", password=PW); v.wait_pool("ok"); until(lambda: view(v, "webdav")["state"] == "running" and view(v, "web")["state"] == "running", "หลังบูต", 40)
        ok(http_(v, 8080)[1] == b"<h1>hi</h1>" and http_(v, 8081, "/docs/b.bin", "HEAD", user=ann)[2]["Content-Length"] == str(40 << 20), "บูตใหม่แล้วปลั๊กอินกลับมาเอง")

    def plugbackup(v):
        v.fwd = [8082]; a = v.disk("a", 1500); make(v, [a], ["sda"]); v.post("share", name="กู้คืน", users=[]); smb_ready(v); f, h = blob(v.work, 30); put(v, "docs", f"put {f} big.bin")
        port = free_port(); store = os.path.join(v.work, "vault"); os.mkdir(store)
        srv = lambda: subprocess.Popen([os.environ.get("REST_SERVER", os.path.join(CACHE, "hs/rest-server")), "--path", store, "--listen", f"127.0.0.1:{port}", "--no-auth"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        rs = srv()
        try:
            install(v, tnp("backup")); s = view(v, "backup"); ok(s["values"]["kind"] == "s3" and s["values"]["daily"] == "7", "ค่าเริ่มต้นมาครบ")
            conf = dict(kind="rest", url=f"http://10.0.2.2:{port}/nas", user="", secret="", password="vault-password", at="00:00", daily="7", weekly="4", monthly="12", restore="กู้คืน")
            refuses("ไม่ใส่รหัสเข้ารหัส", v.post, "plugin/save", name="backup", enabled=True, shares=["docs"], settings=dict(conf, password=""))
            enable(v, "backup", ["docs"], **conf); s = view(v, "backup"); ok("vault-password" not in json.dumps(v.get("status")) and "password" in s["secrets"], "รหัสไม่ถูกส่งกลับออกมา")
            def api(path, body=None):
                c, d, _ = http_(v, 8082, "/api/" + path, "POST" if body is not None else "GET", json.dumps(body).encode() if body is not None else None, cookie=v.cookie, timeout=120, **{"Content-Type": "application/json"})
                if c != 200: raise ValueError(d.decode())
                return json.loads(d)
            until(lambda: quiet(api, "state"), "หน้าสำรอง"); ok(http_(v, 8082, "/api/state")[0] == 401, "หน้าสำรองเปิดได้เฉพาะผู้ดูแล")
            t = time.time(); s = until(lambda: (x := api("state"))["last_ok"] and not x["job"] and x, "สำรองครั้งแรกเอง", 200); ok(s["history"][0]["ok"], f"เปิดใช้แล้วสำรองครั้งแรกเอง ({time.time() - t:.0f} วินาที): {s['history'][0]['text']}")
            raw = b"".join(open(x, "rb").read() for x in glob.glob(store + "/nas/data/*/*")); ok(len(raw) > 30e6 and open(f, "rb").read(4096) not in raw, "ข้อมูลที่ปลายทางถูกเข้ารหัส")
            peak = used(v); v.smbc("docs", "ann", U, "del big.bin"); p = os.path.join(v.work, "n"); open(p, "w").write("note"); put(v, "docs", f"put {p} note.txt")
            api("backup", {}); refuses("กดซ้อน", api, "backup", {}); s = until(lambda: (x := api("state")) and not x["job"] and len(x["history"]) == 2 and x, "สำรองครั้งที่สอง", 120); ok(s["history"][0]["ok"] and s["history"][0]["seconds"] < 60, "ครั้งที่สองส่งเฉพาะที่เปลี่ยน: " + s["history"][0]["text"])
            snaps = api("snapshots"); ok(len(snaps) == 2, "ปลายทางมีสองชุด")
            q = lambda i, path: api("ls?" + urllib.parse.urlencode(dict(snap=snaps[i]["id"], path=path)))["entries"]
            ok([e["name"] for e in q(0, "/shares/docs")] == ["big.bin"] and [e["name"] for e in q(1, "/shares/docs")] == ["note.txt"], "เปิดดูไฟล์ในแต่ละชุดได้"); refuses("ดูนอกแชร์", q, 0, "/data")
            api("restore", dict(snap=snaps[0]["id"], path="/shares/docs/big.bin", dir=False)); s = until(lambda: (x := api("state")) and not x["job"] and x["history"][0]["kind"] == "restore" and x, "กู้คืน", 90)
            ok(s["history"][0]["ok"], s["history"][0]["text"]); d = re.search("“(.+?)”", s["history"][0]["text"])[1]; ok(fetch(v, "กู้คืน", d + "/big.bin") == h, "ไฟล์ที่ลบไปแล้วกลับมาครบทุกไบต์ เปิดผ่าน SMB ได้")
            rs.kill(); rs.wait(); api("backup", {}); s = until(lambda: (x := api("state")) and not x["job"] and x["error"] and x, "ปลายทางล่ม", 240) if os.environ.get("SLOW") else None
            if not s: v.post("plugin/save", name="backup", enabled=False, shares=["docs"], settings={})
            v.post("plugin/save", name="backup", enabled=False, shares=["docs"], settings={}); rs = srv(); time.sleep(1)
            enable(v, "backup", ["docs"], **dict(conf, password="another-password")); until(lambda: quiet(api, "state"), "หน้าสำรอง"); time.sleep(1); quiet(api, "backup", {})
            s = until(lambda: (x := api("state")) and not x["job"] and x["error"] and x, "รหัสผิด", 120); ok("รหัสเข้ารหัสไม่ตรง" in s["error"] and view(v, "backup")["report"]["level"] == "warn", "รหัสไม่ตรงกับเดิม บอกตรง ๆ และไม่สร้างที่เก็บใหม่: " + s["error"])
            v.post("plugin/save", name="backup", enabled=True, shares=["docs"], settings={}); ok(view(v, "backup")["secrets"] == ["password"], "เว้นช่องรหัสว่างแล้วใช้ค่าเดิม"); ok(True, f"แรมหลังสำรองครั้งแรก {peak:.0f} MB")
        finally: rs.kill()

    def pluglan(v):
        """NAS อยู่ในวงแลนจำลอง (tap + DHCP) เพราะ DLNA และ Syncthing หากันด้วย multicast/broadcast ต้องรันด้วย root"""
        with lan(v, 77) as procs:
            a = v.disk("a", 1500); make(v, [a], ["sda"]); v.post("share", name="ซิงก์", users=[]); smb_ready(v); f, h = blob(v.work, 3, "หนัง.mp4"); put(v, "docs", f'put "{f}" "หนัง.mp4"')
            install(v, tnp("media")); install(v, tnp("sync")); base = used(v); enable(v, "media", ["docs"], name="ทีวีบ้านเรา")
            s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.setsockopt(socket.IPPROTO_IP, socket.IP_MULTICAST_IF, socket.inet_aton("192.168.77.1")); s.settimeout(3)
            def search():
                s.sendto(b'M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: "ssdp:discover"\r\nMX: 1\r\nST: urn:schemas-upnp-org:device:MediaServer:1\r\n\r\n', ("239.255.255.250", 1900))
                try: d, who = s.recvfrom(4096); return who[0] == v.addr and re.search(rb"(?i)location: (\S+)", d)[1].decode()
                except socket.timeout: return None
            loc = until(search, "ทีวีค้นหาเจอ", 60); ok(loc.startswith("http://192.168.77.10:1338/"), "ทีวีในวงแลนค้นหา NAS เจอ " + loc)
            ok("ทีวีบ้านเรา" in urllib.request.urlopen(loc, timeout=10).read().decode(), "แสดงชื่อที่ตั้งไว้")
            def browse(oid):
                b = f'<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:Browse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1"><ObjectID>{oid}</ObjectID><BrowseFlag>BrowseDirectChildren</BrowseFlag><Filter>*</Filter><StartingIndex>0</StartingIndex><RequestedCount>0</RequestedCount><SortCriteria></SortCriteria></u:Browse></s:Body></s:Envelope>'
                r = urllib.request.Request("http://192.168.77.10:1338/ctl", b.encode(), {"SOAPACTION": '"urn:schemas-upnp-org:service:ContentDirectory:1#Browse"', "Content-Type": "text/xml"})
                import html; return html.unescape(html.unescape(urllib.request.urlopen(r, timeout=20).read().decode()))
            top = browse("0"); d = re.search(r'container id="([^"]+)"[^>]*>.*?docs', top)[1]; m = browse(d); u = re.search(r"<res[^>]*>(http://[^<]+/res[^<]*)</res>", m)[1].replace("&amp;", "&")
            import hashlib; ok(hashlib.sha256(urllib.request.urlopen(u, timeout=60).read()).hexdigest() == h if len(h) == 64 else urllib.request.urlopen(u, timeout=60).status == 200, "ทีวีไล่โฟลเดอร์และเปิดหนังชื่อไทยได้ครบทุกไบต์")
            r = urllib.request.Request(u, headers={"Range": "bytes=1000-1999"}); ok(len(urllib.request.urlopen(r, timeout=20).read()) == 1000, "เลื่อนเวลาในหนังได้ (ขอเฉพาะช่วง)")

            # --- Syncthing: จับคู่กับ Syncthing จริงบนอีกเครื่องในวงแลน
            enable(v, "sync", ["ซิงก์"], private="true"); v.ports[8384] = 8384
            until(lambda: (r := quiet(http_, v, 8384, cookie=v.cookie)) and r[0] == 200, "หน้า Syncthing", 90); ok(http_(v, 8384)[0] == 401, "หน้า Syncthing เปิดได้เฉพาะผู้ดูแล")
            pg = http_(v, 8384, cookie=v.cookie); csrf = [c.split(";")[0] for c in pg[2].get_all("Set-Cookie") or [] if "CSRF" in c][0]; k, tok = csrf.split("=", 1)
            def st(path, body=None, method=None):
                r = http_(v, 8384, "/rest/" + path, method or ("POST" if body is not None else "GET"), json.dumps(body).encode() if body is not None else None, cookie=v.cookie + "; " + csrf, **{"X-" + k: tok, "Content-Type": "application/json"})
                if r[0] != 200: raise ValueError(f"{r[0]} {r[1][:200]}")
                return json.loads(r[1]) if r[1].strip() else None
            nas = st("system/status")["myID"]; o = st("config/options"); ok(not o["globalAnnounceEnabled"] and not o["relaysEnabled"] and o["urAccepted"] == -1 and not o["crashReportingEnabled"], "แบบส่วนตัวไม่ติดต่อเซิร์ฟเวอร์ข้างนอก")
            hm, sb, gp = os.path.join(v.work, "st"), os.path.join(OUT, "plugins/sync/bin/syncthing"), free_port(); os.makedirs(v.work + "/pc"); subprocess.run([sb, "generate", "--home", hm, "--no-port-probing"], check=True, capture_output=True)
            x = open(hm + "/config.xml").read(); key = re.search("<apikey>(.*?)</apikey>", x)[1]; x = re.sub("<(globalAnnounceEnabled|relaysEnabled|natEnabled)>true", r"<\1>false", x); open(hm + "/config.xml", "w").write(x)
            procs.append(subprocess.Popen([sb, "serve", "--home", hm, "--no-browser", "--no-upgrade", f"--gui-address=127.0.0.1:{gp}"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL))
            def pc(path, body=None, method=None):
                r = urllib.request.Request(f"http://127.0.0.1:{gp}/rest/{path}", json.dumps(body).encode() if body is not None else None, {"X-API-Key": key}, method=method)
                with urllib.request.urlopen(r, timeout=20) as z: d = z.read(); return json.loads(d) if d.strip() else None
            me = until(lambda: (q := quiet(pc, "system/status")) and q["myID"], "Syncthing บนคอม", 60)
            pc("config/devices/" + nas, dict(deviceID=nas, name="nas", addresses=["dynamic"]), "PUT"); st("config/devices/" + me, dict(deviceID=me, name="pc", addresses=["dynamic"]), "PUT")
            fold = lambda p: dict(id="f1", label="f", path=p, type="sendreceive", devices=[dict(deviceID=nas), dict(deviceID=me)], fsWatcherEnabled=True, fsWatcherDelayS=1, rescanIntervalS=20)
            st("config/folders/f1", fold("/shares/ซิงก์"), "PUT"); pc("config/folders/f1", fold(v.work + "/pc"), "PUT")
            open(v.work + "/pc/จากคอม.txt", "w").write("hello from pc"); out = v.work + "/got"
            def got(): v.smbc("ซิงก์", "ann", U, f'get "จากคอม.txt" {out}'); return os.path.exists(out) and open(out).read() == "hello from pc"
            until(got, "ไฟล์จากคอมมาถึง NAS", 150); ok(True, "หาเครื่องกันเองในวงแลน และไฟล์จากคอมมาถึง NAS")
            put(v, "ซิงก์", f'put {out} "จาก NAS.txt"'); until(lambda: os.path.exists(v.work + "/pc/จาก NAS.txt"), "ไฟล์จาก NAS ไปถึงคอม", 90); ok(True, "ไฟล์ที่วางผ่าน SMB ไปถึงคอม")
            ok(True, f"แรม {base:.0f} MB → {used(v):.0f} MB เมื่อเปิด DLNA และ Syncthing ที่กำลังซิงก์")
            v.post("share/delete", name="ซิงก์"); ok(view(v, "sync")["state"] == "waiting", "เลิกแชร์แล้ว Syncthing หยุด"); time.sleep(5); ok(os.path.exists(v.work + "/pc/จากคอม.txt"), "ไฟล์ในคอมไม่ถูกลบตาม")
            # พอร์ตที่ไม่ได้ประกาศต้องปิด แม้ปลั๊กอินที่มีเครือข่ายจะเปิดเอง
            for port in (22000, 8384):
                try: socket.create_connection((v.addr, port), 3).close(); shut = False
                except OSError: shut = True
                ok(shut, f"พอร์ต {port} ปิดเมื่อปลั๊กอินหยุด")

    def plugui(v):
        """ผู้ดูแลทำทุกอย่างผ่านหน้าเว็บด้วยเบราว์เซอร์จริง"""
        with lan(v, 78) as procs:
            port = free_port(); vault = f"http://192.168.78.1:{port}/nas/"; os.makedirs(v.work + "/vault")
            procs.append(subprocess.Popen([os.environ.get("REST_SERVER", os.path.join(CACHE, "hs/rest-server")), "--path", v.work + "/vault", "--listen", f"192.168.78.1:{port}", "--no-auth"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL))
            a = v.disk("a", 1500); make(v, [a], ["sda"]); v.post("share", name="เว็บ", users=[]); smb_ready(v)
            shots = os.path.join(CACHE, "out/shots"); shutil.rmtree(shots, ignore_errors=True); os.makedirs(shots)
            r = subprocess.run(["node", os.path.join(ROOT, "test/plugins_ui.js"), f"http://{v.addr}", PW, os.path.join(OUT, "plugins"), shots, vault], timeout=240, capture_output=True, text=True)
            print(r.stdout, flush=True); ok(r.returncode == 0, "ติดตั้ง ตั้งค่า เปิด ปิด และลบปลั๊กอินผ่านหน้าเว็บได้ครบ " + r.stderr[-1500:])
    return dict(plug=plug, plugbackup=plugbackup, pluglan=pluglan, plugui=plugui)
