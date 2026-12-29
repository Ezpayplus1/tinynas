"""Access per person (can edit / view only / no access) and moving files, used both in TinyNAS OS and on Ubuntu"""
import json, os, subprocess, time, urllib.error, urllib.parse, urllib.request

def web(v, name, pw):
    """Returns a function that calls the file page's API as this user"""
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
    s = {x["name"]: x for x in v.get("status")["shares"]}; ok(s["งาน"]["users"] == ["writer"] and s["งาน"]["readers"] == ["reader"] and s["เก็บ"]["users"] == [] and s["กลาง"]["readers"] == [], "the admin page shows the access that was set")
    refuses("one person can't have two kinds of access", v.post, "share", name="งาน", users=["writer"], readers=["writer"]); refuses("a user that doesn't exist", v.post, "share", name="งาน", users=["writer"], readers=["ghost"])
    smb = lambda who, cmd, share="งาน": v.smbc(share, *who, cmd)
    until(lambda: smb(W, "ls")[0] == 0, "SMB", 30); f, h = blob(v.work, 3, "งาน.bin"); g = v.work + "/อื่น.bin"; open(g, "wb").write(b"evil" * 1000000)  # larger than a.bin, otherwise reput has nothing to write
    r = smb(W, f'put {f} a.bin; mkdir d; put {f} d/b.bin; mkdir ว่าง'); ok("NT_STATUS" not in r[1], "someone who can edit writes over SMB" + ("" if "NT_STATUS" not in r[1] else r[1]))
    # without "..": that is the folder the shares are in, where the system makes its own folders in the first minute
    look = lambda: [[l for l in smb(W, "recurse; ls")[1].split("\n\t\t")[0].splitlines() if not l.startswith("  .. ")], [l for l in smb(W, "allinfo a.bin")[1].splitlines() if "access_time" not in l]]
    def sha(who, name):
        o = f"{v.work}/got"; r = smb(who, f"get {name} {o}"); d = subprocess.run(["sha256sum", o], capture_output=True, text=True).stdout.split()[:1]; os.path.exists(o) and os.unlink(o); return d == [h] or r
    ok(sha(R, "a.bin") is True and sha(R, "d/b.bin") is True, "someone who can only view opens files over SMB, every byte intact"); ok(smb(X, "ls")[0] != 0, "someone without access can't get in")
    before, let = look(), []
    for c in (f"put {g} new.bin", f"put {g} a.bin", f"reput {g} a.bin", "mkdir x", "rmdir ว่าง", "del a.bin", "deltree d", "rename a.bin c.bin", "rename d e", "scopy a.bin copy.bin", "scopy d/b.bin a.bin", "setmode a.bin +r", "setmode a.bin +h", "utimes a.bin 2001:01:01-01:01:01 -1 2001:01:01-01:01:01 -1", "setea a.bin user.x y", f"cd d; put {g} n.bin"):
        r = smb(R, c)
        if "NT_STATUS_" not in r[1] and r[0] == 0: let.append((c, r[1][-200:]))
    after = look(); ok(before == after and sha(W, "a.bin") is True, f"someone who can only view can't change anything over SMB in any way {let}" + ("" if before == after else f"\n{before}\n{after}"))
    ok("NT_STATUS_ACCESS_DENIED" in smb(W, f"put {g} x.bin", "เก็บ")[1] and "x.bin" not in smb(R, "ls", "เก็บ")[1], "in a share everyone can only view, nobody can write")

    # A connection that was already open must get the new access right away
    p = subprocess.Popen(["smbclient", f"//{v.addr}/งาน", "-p", str(v.smb), "-U", "writer%writer-pass", "-m", "SMB3"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    p.stdin.write(f"put {f} ก่อน.bin\n"); p.stdin.flush(); until(lambda: "ก่อน.bin" in smb(R, "ls")[1], "first file", 20)
    v.post("share", name="งาน", users=["other"], readers=["writer", "reader"]); p.stdin.write(f"put {f} หลัง.bin\nmkdir หลัง\n"); p.stdin.flush(); time.sleep(2); p.kill()
    until(lambda: smb(W, "ls")[0] == 0, "SMB", 20); l = smb(W, "ls")[1]; ok("ก่อน.bin" in l and "หลัง" not in l, "after access is lowered, the old connection can't write any more"); ok("NT_STATUS_ACCESS_DENIED" in smb(W, f"put {g} y")[1] and "NT_STATUS" not in smb(X, "del ก่อน.bin")[1], "after reconnecting the new access applies, both for the person lowered and the person added")
    v.post("share", name="งาน", users=["writer"], readers=["reader"]); until(lambda: smb(W, "ls")[0] == 0, "SMB", 20)

    # Web
    w, r, x = web(v, *W), web(v, *R), web(v, *X); m = r("me")[1]; ok(sorted(m["shares"]) == sorted(["งาน", "เก็บ", "กลาง"] + (["docs"] if "docs" in m["shares"] else [])) and sorted(m["view"]) == ["งาน", "เก็บ"], "the web page says which shares are view only")
    ok(x("list", share="งาน", path="")[0] == 400 and not r("list", share="งาน", path="")[1]["write"] and w("list", share="งาน", path="")[1]["write"] and r("get", share="งาน", path="d/b.bin")[1] == open(f, "rb").read(), "the web page opens files according to access")
    before = look(); J = dict(share="งาน"); no = [r("put", b"x", share="งาน", path="", name="x"), r("mkdir", dict(J, name="x")), r("rename", dict(J, path="a.bin", name="x")), r("delete", dict(J, paths=["a.bin"])), r("move", dict(J, paths=["a.bin"], to="กลาง")), r("move", dict(share="กลาง", paths=["a.bin"], to="งาน"))]
    after = look(); bad = [x for x in no if x[0] != 400 or "only view" not in x[1]]; ok(not bad and after == before, f"someone who can only view can't change anything on the web page in any way {bad or ''}" + ("" if before == after else f"\n{before}\n{after}"))

    # Moving
    c, m = w("move", dict(J, paths=["a.bin"], to="งาน", path="d")); ok(c == 200 and m["moved"] == [dict({"from": "a.bin"}, name="a.bin")] and sha(R, "d/a.bin") is True and "a.bin" not in smb(W, "ls")[1], "a file moved into a folder on the web page opens over SMB")
    c, m = w("move", dict(J, paths=["d", "ว่าง"], to="กลาง", path="")); r1 = v.smbc("กลาง", *R, f'cd d; get a.bin {v.work}/got; put {g} ใหม่.bin; del b.bin; ls'); ok(c == 200 and "NT_STATUS" not in r1[1] and "b.bin" not in r1[1].split("ใหม่.bin")[-1], "a whole folder moved to another share can still be edited over SMB " + ("" if "NT_STATUS" not in r1[1] else r1[1]))
    w("put", b"1", share="งาน", path="", name="d"); w("mkdir", dict(share="กลาง", path="d", name="ใน")); c, m = w("move", dict(J, paths=["d"], to="กลาง", path="")); ok(m["moved"][0]["name"] == "d (2)" and w("get", share="กลาง", path="d (2)")[1] == b"1", "a taken name doesn't overwrite the old file")
    no = [w("move", dict(share="กลาง", paths=["d"], to="กลาง", path="d/ใน")), w("move", dict(share="กลาง", paths=["d"], to="กลาง", path="")), w("move", dict(share="กลาง", paths=["../งาน"], to="กลาง", path="d")), w("move", dict(share="กลาง", paths=["d"], to="เก็บ", path="")), w("move", dict(share="กลาง", paths=["d"], path="d/ใน"))]; ok(all(c == 400 for c, _ in no), f"can't move into itself, to the same place, outside the share, or to a share without access {[e for _, e in no]}")

    # Details
    c, i = r("info", share="กลาง", path="d"); ok(c == 200 and i["dir"] and i["files"] == 2 and i["dirs"] == 1 and i["size"] == os.path.getsize(f) + os.path.getsize(g) and i["created"] > 1.7e9, f"folder details count correctly {i}")
    ok(r("info", share="กลาง", path="d/a.bin")[1]["size"] == os.path.getsize(f) and x("info", share="งาน", path="")[0] == 400 and r("info", share="กลาง", path="../งาน")[0] == 400, "file details follow access")

    refuses("deleting the last person of a share", lambda: (v.post("share", name="เก็บ", users=[], readers=["reader"]), v.post("user/delete", name="reader")))
    v.post("share/delete", name="เก็บ"); v.post("user/delete", name="reader"); s = {x["name"]: x for x in v.get("status")["shares"]}; ok(s["งาน"]["readers"] == [] and s["งาน"]["users"] == ["writer"], "deleting a user removes them from the viewers")
    for n in ("งาน", "กลาง"): v.post("share/delete", name=n)
    for n in ("writer", "other"): v.post("user/delete", name=n)

def rollback(v, ok, until, switch, settled, new, old, U):
    """Set a view-only person in the new version, then go back to a version that doesn't know this access: they must get less access, never more"""
    v.post("user", name="bob", password="bob-pass-1"); v.post("share", name="mix", users=["ann"], readers=["bob"]); v.post("share", name="look", users=[], readers=["ann", "bob"])
    rc = lambda share, who, cmd="ls": v.smbc(share, *(("ann", U) if who == "ann" else ("bob", "bob-pass-1")), cmd)
    until(lambda: rc("mix", "bob")[0] == 0 and rc("look", "ann")[0] == 0, "SMB", 30); ok("NT_STATUS" not in rc("mix", "ann", "mkdir m")[1] and "NT_STATUS" in rc("mix", "bob", "mkdir n")[1], "set access in the new version")
    switch(v); settled(v, old); until(lambda: rc("mix", "ann")[0] == 0, "SMB old version", 60); ok(rc("mix", "bob")[0] != 0 and rc("look", "ann")[0] != 0 and rc("look", "bob")[0] != 0, f"went back to {old} and the view-only person can't get in, rather than being able to write")
    v.post("user", name="new", password="new-pass-1"); switch(v); settled(v, new); until(lambda: rc("mix", "ann")[0] == 0, "SMB new version", 60)  # the old version has saved over it
    ok(rc("mix", "bob")[0] != 0 and rc("look", "ann")[0] != 0 and rc("look", "bob")[0] != 0, "back in the new version, a share whose viewers the old version dropped stays closed, not open to everyone")
    v.post("share", name="look", users=[], readers=["bob"]); until(lambda: rc("look", "bob")[0] == 0, "SMB", 30); ok(rc("look", "ann")[0] != 0 and "NT_STATUS" in rc("look", "bob", "mkdir z")[1], "setting access again works as before")
