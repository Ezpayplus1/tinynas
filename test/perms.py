"""สิทธิ์รายคน (แก้ไขได้ / ดูอย่างเดียว / เข้าไม่ได้) และการย้ายไฟล์ ใช้ทั้งใน TinyNAS OS และบน Ubuntu"""
import json, os, subprocess, time, urllib.error, urllib.parse, urllib.request

def web(v, name, pw):
    """คืนฟังก์ชันเรียก API ของเว็บไฟล์ในนามผู้ใช้"""
    ck = [""]
    def req(path, body=None, /, **q):
        data, typ = (body, "application/octet-stream") if isinstance(body, bytes) else (json.dumps(body).encode() if body is not None else None, "application/json")
        r = urllib.request.Request(f"http://{v.addr}:{v.web}/api/files/{path}" + ("?" + urllib.parse.urlencode(q) if q else ""), data, {"Content-Type": typ, "Cookie": ck[0]})
        try:
            with urllib.request.urlopen(r, timeout=90) as f:
                if path == "login": ck[0] = f.headers["Set-Cookie"].split(";")[0]
                b = f.read(); return f.status, b if path == "get" else json.loads(b)
        except urllib.error.HTTPError as e: return e.code, json.loads(e.read())["error"]
    code, why = req("login", dict(name=name, password=pw))
    assert code == 200, why
    return req

def check(v, ok, refuses, until, blob):
    W, R, X = ("writer", "writer-pass"), ("reader", "reader-pass"), ("other", "other-pass")
    for n, p in (W, R, X): v.post("user", name=n, password=p)
    v.post("share", name="งาน", users=["writer"], readers=["reader"]); v.post("share", name="เก็บ", users=[], readers=["reader", "writer"]); v.post("share", name="กลาง", users=[])
    s = {x["name"]: x for x in v.get("status")["shares"]}; ok(s["งาน"]["users"] == ["writer"] and s["งาน"]["readers"] == ["reader"] and s["เก็บ"]["users"] == [] and s["กลาง"]["readers"] == [], "หน้าผู้ดูแลเห็นสิทธิ์ที่ตั้ง")
    refuses("คนเดียวมีสองสิทธิ์ไม่ได้", v.post, "share", name="งาน", users=["writer"], readers=["writer"]); refuses("ผู้ใช้ไม่มีจริง", v.post, "share", name="งาน", users=["writer"], readers=["ghost"])
    smb = lambda who, cmd, share="งาน": v.smbc(share, *who, cmd)
    until(lambda: smb(W, "ls")[0] == 0, "SMB", 30); f, h = blob(v.work, 3, "งาน.bin"); g = v.work + "/อื่น.bin"; open(g, "wb").write(b"evil" * 1000000)  # ใหญ่กว่า a.bin ไม่เช่นนั้น reput ไม่มีอะไรให้เขียน
    r = smb(W, f'put {f} a.bin; mkdir d; put {f} d/b.bin; mkdir ว่าง'); ok("NT_STATUS" not in r[1], "คนที่แก้ไขได้เขียนผ่าน SMB" + ("" if "NT_STATUS" not in r[1] else r[1]))
    look = lambda: [smb(W, "recurse; ls")[1].split("\n\t\t")[0], [l for l in smb(W, "allinfo a.bin")[1].splitlines() if "access_time" not in l]]
    def sha(who, name):
        o = f"{v.work}/got"; r = smb(who, f"get {name} {o}"); d = subprocess.run(["sha256sum", o], capture_output=True, text=True).stdout.split()[:1]; os.path.exists(o) and os.unlink(o); return d == [h] or r
    ok(sha(R, "a.bin") is True and sha(R, "d/b.bin") is True, "คนที่ดูอย่างเดียวเปิดไฟล์ผ่าน SMB ได้ครบทุกไบต์"); ok(smb(X, "ls")[0] != 0, "คนที่ไม่ได้รับสิทธิ์เข้าไม่ได้")
    before, let = look(), []
    for c in (f"put {g} new.bin", f"put {g} a.bin", f"reput {g} a.bin", "mkdir x", "rmdir ว่าง", "del a.bin", "deltree d", "rename a.bin c.bin", "rename d e", "scopy a.bin copy.bin", "scopy d/b.bin a.bin", "setmode a.bin +r", "setmode a.bin +h", "utimes a.bin 2001:01:01-01:01:01 -1 2001:01:01-01:01:01 -1", "setea a.bin user.x y", f"cd d; put {g} n.bin"):
        r = smb(R, c)
        if "NT_STATUS_" not in r[1] and r[0] == 0: let.append((c, r[1][-200:]))
    after = look(); ok(before == after and sha(W, "a.bin") is True, f"คนที่ดูอย่างเดียวแก้ไขผ่าน SMB ไม่ได้สักทาง {let}" + ("" if before == after else f"\n{before}\n{after}"))
    ok("NT_STATUS_ACCESS_DENIED" in smb(W, f"put {g} x.bin", "เก็บ")[1] and "x.bin" not in smb(R, "ls", "เก็บ")[1], "แชร์ที่ทุกคนดูได้อย่างเดียว ไม่มีใครเขียนได้")

    # สายที่ต่อค้างไว้ต้องได้สิทธิ์ใหม่ทันที
    p = subprocess.Popen(["smbclient", f"//{v.addr}/งาน", "-p", str(v.smb), "-U", "writer%writer-pass", "-m", "SMB3"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    p.stdin.write(f"put {f} ก่อน.bin\n"); p.stdin.flush(); until(lambda: "ก่อน.bin" in smb(R, "ls")[1], "ไฟล์แรก", 20)
    v.post("share", name="งาน", users=["other"], readers=["writer", "reader"]); p.stdin.write(f"put {f} หลัง.bin\nmkdir หลัง\n"); p.stdin.flush(); time.sleep(2); p.kill()
    until(lambda: smb(W, "ls")[0] == 0, "SMB", 20); l = smb(W, "ls")[1]; ok("ก่อน.bin" in l and "หลัง" not in l, "ลดสิทธิ์แล้วสายเดิมที่ต่อค้างไว้เขียนต่อไม่ได้"); ok("NT_STATUS_ACCESS_DENIED" in smb(W, f"put {g} y")[1] and "NT_STATUS" not in smb(X, "del ก่อน.bin")[1], "ต่อใหม่ก็ได้สิทธิ์ใหม่ ทั้งคนที่ถูกลดและคนที่ถูกเพิ่ม")
    v.post("share", name="งาน", users=["writer"], readers=["reader"]); until(lambda: smb(W, "ls")[0] == 0, "SMB", 20)

    # เว็บ
    w, r, x = web(v, *W), web(v, *R), web(v, *X); m = r("me")[1]; ok(sorted(m["shares"]) == sorted(["งาน", "เก็บ", "กลาง"] + (["docs"] if "docs" in m["shares"] else [])) and sorted(m["view"]) == ["งาน", "เก็บ"], "เว็บบอกว่าแชร์ไหนดูได้อย่างเดียว")
    ok(x("list", share="งาน", path="")[0] == 400 and not r("list", share="งาน", path="")[1]["write"] and w("list", share="งาน", path="")[1]["write"] and r("get", share="งาน", path="d/b.bin")[1] == open(f, "rb").read(), "เว็บเปิดอ่านได้ตามสิทธิ์")
    before = look(); J = dict(share="งาน"); no = [r("put", b"x", share="งาน", path="", name="x"), r("mkdir", dict(J, name="x")), r("rename", dict(J, path="a.bin", name="x")), r("delete", dict(J, paths=["a.bin"])), r("move", dict(J, paths=["a.bin"], to="กลาง")), r("move", dict(share="กลาง", paths=["a.bin"], to="งาน"))]
    after = look(); bad = [x for x in no if x[0] != 400 or "ได้อย่างเดียว" not in x[1]]; ok(not bad and after == before, f"คนที่ดูอย่างเดียวแก้ไขผ่านเว็บไม่ได้สักทาง {bad or ''}" + ("" if before == after else f"\n{before}\n{after}"))

    # ย้าย
    c, m = w("move", dict(J, paths=["a.bin"], to="งาน", path="d")); ok(c == 200 and m["moved"] == [dict({"from": "a.bin"}, name="a.bin")] and sha(R, "d/a.bin") is True and "a.bin" not in smb(W, "ls")[1], "ย้ายเข้าโฟลเดอร์จากเว็บ เปิดผ่าน SMB ได้")
    c, m = w("move", dict(J, paths=["d", "ว่าง"], to="กลาง", path="")); r1 = v.smbc("กลาง", *R, f'cd d; get a.bin {v.work}/got; put {g} ใหม่.bin; del b.bin; ls'); ok(c == 200 and "NT_STATUS" not in r1[1] and "b.bin" not in r1[1].split("ใหม่.bin")[-1], "ย้ายทั้งโฟลเดอร์ข้ามแชร์ แล้วแก้ต่อผ่าน SMB ได้ " + ("" if "NT_STATUS" not in r1[1] else r1[1]))
    w("put", b"1", share="งาน", path="", name="d"); w("mkdir", dict(share="กลาง", path="d", name="ใน")); c, m = w("move", dict(J, paths=["d"], to="กลาง", path="")); ok(m["moved"][0]["name"] == "d (2)" and w("get", share="กลาง", path="d (2)")[1] == b"1", "ชื่อซ้ำไม่ทับของเดิม")
    no = [w("move", dict(share="กลาง", paths=["d"], to="กลาง", path="d/ใน")), w("move", dict(share="กลาง", paths=["d"], to="กลาง", path="")), w("move", dict(share="กลาง", paths=["../งาน"], to="กลาง", path="d")), w("move", dict(share="กลาง", paths=["d"], to="เก็บ", path="")), w("move", dict(share="กลาง", paths=["d"], path="d/ใน"))]; ok(all(c == 400 for c, _ in no), f"ย้ายเข้าในตัวเอง ที่เดิม นอกแชร์ และแชร์ที่ไม่มีสิทธิ์ไม่ได้ {[e for _, e in no]}")

    # รายละเอียด
    c, i = r("info", share="กลาง", path="d"); ok(c == 200 and i["dir"] and i["files"] == 2 and i["dirs"] == 1 and i["size"] == os.path.getsize(f) + os.path.getsize(g) and i["created"] > 1.7e9, f"รายละเอียดโฟลเดอร์นับถูก {i}")
    ok(r("info", share="กลาง", path="d/a.bin")[1]["size"] == os.path.getsize(f) and x("info", share="งาน", path="")[0] == 400 and r("info", share="กลาง", path="../งาน")[0] == 400, "รายละเอียดไฟล์ตามสิทธิ์")

    refuses("ลบคนสุดท้ายของแชร์", lambda: (v.post("share", name="เก็บ", users=[], readers=["reader"]), v.post("user/delete", name="reader")))
    v.post("share/delete", name="เก็บ"); v.post("user/delete", name="reader"); s = {x["name"]: x for x in v.get("status")["shares"]}; ok(s["งาน"]["readers"] == [] and s["งาน"]["users"] == ["writer"], "ลบผู้ใช้แล้วหายจากรายชื่อคนดู")
    for n in ("งาน", "กลาง"): v.post("share/delete", name=n)
    for n in ("writer", "other"): v.post("user/delete", name=n)

def rollback(v, ok, until, switch, settled, new, old, U):
    """ตั้งคนดูอย่างเดียวในรุ่นใหม่ แล้วย้อนกลับไปรุ่นที่ไม่รู้จักสิทธิ์นี้: ต้องเข้าได้น้อยลง ห้ามได้มากขึ้น"""
    v.post("user", name="bob", password="bob-pass-1"); v.post("share", name="mix", users=["ann"], readers=["bob"]); v.post("share", name="look", users=[], readers=["ann", "bob"])
    rc = lambda share, who, cmd="ls": v.smbc(share, *(("ann", U) if who == "ann" else ("bob", "bob-pass-1")), cmd)
    until(lambda: rc("mix", "bob")[0] == 0 and rc("look", "ann")[0] == 0, "SMB", 30); ok("NT_STATUS" not in rc("mix", "ann", "mkdir m")[1] and "NT_STATUS" in rc("mix", "bob", "mkdir n")[1], "ตั้งสิทธิ์ในรุ่นใหม่")
    switch(v); settled(v, old); until(lambda: rc("mix", "ann")[0] == 0, "SMB รุ่นเก่า", 60); ok(rc("mix", "bob")[0] != 0 and rc("look", "ann")[0] != 0 and rc("look", "bob")[0] != 0, f"ย้อนกลับ {old} แล้วคนที่ดูอย่างเดียวเข้าไม่ได้ ไม่ใช่กลายเป็นเขียนได้")
    v.post("user", name="new", password="new-pass-1"); switch(v); settled(v, new); until(lambda: rc("mix", "ann")[0] == 0, "SMB รุ่นใหม่", 60)  # รุ่นเก่าบันทึกทับแล้ว
    ok(rc("mix", "bob")[0] != 0 and rc("look", "ann")[0] != 0 and rc("look", "bob")[0] != 0, "กลับมารุ่นใหม่ แชร์ที่รุ่นเก่าลบรายชื่อคนดูไปยังปิดอยู่ ไม่ได้เปิดให้ทุกคน")
    v.post("share", name="look", users=[], readers=["bob"]); until(lambda: rc("look", "bob")[0] == 0, "SMB", 30); ok(rc("look", "ann")[0] != 0 and "NT_STATUS" in rc("look", "bob", "mkdir z")[1], "ตั้งสิทธิ์ใหม่แล้วใช้ได้ตามเดิม")
