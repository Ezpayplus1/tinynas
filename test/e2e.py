"""Tests the real image in QEMU:  python3 test/e2e.py [suite ...]   no name = every suite at once"""
import hashlib, http.client, http.server, json, os, shutil, socket, subprocess, sys, tempfile, threading, time, urllib.parse, urllib.request
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from vm import VM, OUT, ROOT

PW, U = "admin-pass-1", "user-pass-1"

def ok(cond, what):
    if not cond: raise AssertionError(what)
    print(f"  passed [{sys.argv[1]}] {what}", flush=True)

def refuses(what, f, *a, **k):
    try: f(*a, **k)
    except ValueError: return ok(True, what)
    ok(False, what)

def blob(work, mb, name="big.bin"):
    p = os.path.join(work, name)
    with open(p, "wb") as f: f.write(os.urandom(mb << 20))
    return p, hashlib.sha256(open(p, "rb").read()).hexdigest()

def smb_ready(v, share="docs", limit=15):
    """the pool says ok a little before SMB accepts connections"""
    t = time.time()
    while v.smbc(share, "ann", U, "ls")[0]:
        if time.time() - t > limit: raise AssertionError("SMB didn't open")
        time.sleep(.5)

def put(v, share, cmd):
    code, out = v.smbc(share, "ann", U, cmd)
    if code or "putting file" not in out: raise AssertionError("couldn't write a file: " + out)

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
    refuses("the API doesn't work before signing in", v.get, "status")
    v.post("setup", password=PW)
    refuses("the admin password can't be set again", v.post, "setup", password="attacker-1")
    refuses("a wrong confirmation doesn't format", v.post, "pool", disks=v.pick("sda", "sdb"), confirm="sda")
    refuses("the boot USB drive can't be formatted", v.post, "pool", disks=v.pick("sdc"), confirm="sdc")
    ok(open(a, "rb").read(1 << 20).count(0) == 1 << 20, "the disks aren't touched after refused commands")
    v.post("pool", disks=v.pick("sda", "sdb"), confirm="sda sdb")
    p = v.get("status")["pool"]; ok(p["raid"] == "raid1" and p["spare"] == 1, "two disks without a chosen type become RAID 1 with two copies")
    refuses("a pool can't be made over the one in use", v.post, "pool", disks=v.pick("sda"), confirm="sda")
    v.post("user", name="ann", password=U); v.post("user", name="bob", password=U + "b")
    v.post("share", name="รูปครอบครัว", users=[]); v.post("share", name="ann-only", users=["ann"])
    f, h = blob(v.work, 20)
    put(v, "รูปครอบครัว", f'put {f} "วันหยุด.bin"')
    ok(fetch(v, "รูปครอบครัว", "วันหยุด.bin", "bob", U + "b") == h, "a 20 MB file and Thai names come back the same for another user")
    ok(v.smbc("ann-only", "ann", U, "ls")[0] == 0, "the owner can open a private share")
    ok(v.smbc("ann-only", "bob", U + "b", "ls")[0] != 0, "others can't open a private share")
    ok(v.smbc("รูปครอบครัว", "ann", "wrong-pass", "ls")[0] != 0, "a wrong password doesn't get in")
    ok(v.smbc("รูปครอบครัว", "", "", "ls")[0] != 0 and v.smbc("รูปครอบครัว", "ghost", "x", "ls")[0] != 0, "no account doesn't get in")
    refuses("the last person of a share can't be deleted", v.post, "user/delete", name="ann")
    v.post("user", name="ann", password="changed-pass")
    ok(v.smbc("ann-only", "ann", U, "ls")[0] != 0 and v.smbc("ann-only", "ann", "changed-pass", "ls")[0] == 0, "the old password stops working after a change")
    v.post("user/delete", name="bob")
    ok(v.smbc("รูปครอบครัว", "bob", U + "b", "ls")[0] != 0, "a deleted user can't get in")
    v.post("share/delete", name="ann-only")
    ok(v.smbc("ann-only", "ann", "changed-pass", "ls")[0] != 0, "a removed share can't be opened")
    time.sleep(8)
    m = v.get("status")["mem_used"] / 1e6
    print(f"  idle memory with the pool and SMB open: {m:.0f} MB")
    ok(m <= 110, "idle memory is at most 110 MB")  # measured 94-104

def rot(v):
    a, b = v.disk("a"), v.disk("b")
    make(v, [a, b], ["sda", "sdb"])
    f, h = blob(v.work, 30); put(v, "docs", f"put {f} big.bin")
    v.post("power", action="off"); v.wait_off()
    ok(True, "shuts down from the web page")
    # Btrfs picks the disk to read by process id, so damage both in different places, and reading either one must hit it
    chunk = open(f, "rb").read(65536)
    for disk, skip in ((a, 0), (b, 32 << 10)):
        raw = open(disk, "rb").read(); i = raw.find(chunk); del raw
        if i <= 0: raise AssertionError("the file's content isn't on the disk")
        with open(disk, "r+b") as d:
            d.seek(i + skip)
            for _ in range(64): d.write(os.urandom(4096)); d.seek(60 << 10, 1)
    v.start([a, b]); v.post("login", password=PW); v.wait_pool("ok"); smb_ready(v)
    ok(all(fetch(v, "docs", "big.bin") == h for _ in range(3)), "both disks are damaged in different places, but the file still reads correctly")
    n = v.get("status")["pool"]["errors"]; ok(n > 0, f"the web page counts disk errors ({n})")

def degraded(v):
    a, b, c = v.windows_disk("a"), v.disk("b"), v.windows_disk("c")
    make(v, [a, b], ["sda", "sdb"])
    f, h = blob(v.work, 40); put(v, "docs", f"put {f} big.bin")
    v.post("power", action="off"); v.wait_off()
    v.start([b, c], slow=c); v.post("login", password=PW)
    ok(v.wait_pool("degraded")["state"] == "degraded", "with one disk missing it still boots and warns"); smb_ready(v)
    ok(fetch(v, "docs", "big.bin") == h, "the remaining disk has the whole file")
    v.smbc("docs", "ann", U, f"put {f} new.bin")
    ok("new.bin" not in v.smbc("docs", "ann", U, "ls")[1], "no writing while a copy is missing")
    ds = v.get("status")["disks"]; print("  disk name:", [(d["name"], d.get("use"), d["size"]) for d in ds], flush=True)
    new = next(d["name"] for d in ds if not d.get("use"))  # the USB drive may get its name before a slow disk
    v.post("pool/replace", disks=v.pick(new), confirm=new)
    time.sleep(5); p = v.get("status")["pool"]
    ok(p["state"] == "rebuilding", f"copying {p.get('progress')}")
    v.kill()
    v.start([b, c]); v.post("login", password=PW); v.wait_pool("ok"); smb_ready(v)
    ok(True, "power cut in the middle of copying: goes on after booting until done")
    put(v, "docs", f"put {f} new.bin")
    v.post("power", action="off"); v.wait_off()
    v.start([c]); v.post("login", password=PW); v.wait_pool("degraded"); smb_ready(v)
    ok(fetch(v, "docs", "big.bin") == h and fetch(v, "docs", "new.bin") == h, "the new disk alone has all the data")
    ok(all(not any(open(d, "rb").read(512)) for d in (a, c)), "no old partition table is left, neither when creating nor when replacing")

def raid_done(v, want, limit=240):
    t = time.time(); seen = set()
    while time.time() - t < limit:
        p = v.get("status")["pool"]; seen.add(p.get("progress", ""))
        if p["state"] == "ok" and not p["busy"]:
            if p["raid"] == want and not p.get("note"): return seen
            raise AssertionError(f"rearranging ended but without {want}: {p}")
        time.sleep(1)
    raise AssertionError(f"rearranging didn't end: {p}")

def back(v, *states, disks=None):
    """start again and wait for the pool"""
    if disks: v.start(disks)
    v.post("login", password=PW); p = v.wait_pool(*states); smb_ready(v, limit=30); return p

def raid(v):
    """starts with one disk, adds disks and changes the type without erasing data, with a reboot and a power cut while converting, then loses two at once"""
    a, b, c, d = (v.disk(x, 1500) for x in "abcd"); make(v, [a, b, c, d], ["sda"]); f, h = blob(v.work, 150); put(v, "docs", f"put {f} big.bin")
    p = v.get("status")["pool"]; ok(p["raid"] == "single" and p["spare"] == 0, "one disk, no copies")
    refuses("RAID 1 needs two disks", v.post, "pool/raid", raid="raid1"); refuses("RAID 5 is refused", v.post, "pool/raid", raid="raid5", disks=v.pick("sdb", "sdc"), confirm="sdb sdc")
    refuses("adding a disk needs the typed confirmation", v.post, "pool/raid", raid="raid1", disks=v.pick("sdb"), confirm="sda"); refuses("the boot USB drive can't be added", v.post, "pool/raid", raid="raid1", disks=v.pick("sde"), confirm="sde"); refuses("a disk already in the pool can't be added", v.post, "pool/raid", raid="raid1", disks=v.pick("sda"), confirm="sda")
    t = v.get("status")["pool"]["total"]; v.post("pool/raid", raid="raid1", disks=v.pick("sdb"), confirm="sdb"); ok(v.get("status")["pool"]["busy"], "rearranging data"); smb_ready(v); refuses("a second command at the same time is refused", v.post, "pool/raid", raid="raid0")
    print("  progress seen", raid_done(v, "raid1")); p = v.get("status")["pool"]; ok(p["spare"] == 1 and abs(p["total"] - t) < t * .1 and fetch(v, "docs", "big.bin") == h, "one disk becomes RAID 1 with all files")
    v.post("pool/raid", raid="raid10", disks=v.pick("sdc", "sdd"), confirm="sdc sdd"); time.sleep(3); busy = v.get("status")["pool"]; v.post("power", action="reboot"); v.wait_up(); back(v, "ok"); print("  when told to reboot", busy)
    raid_done(v, "raid10"); ok(fetch(v, "docs", "big.bin") == h and v.get("status")["pool"]["total"] > t * 1.8, "reboots while changing to RAID 10 with four disks, goes on by itself until done, and there is more space")
    v.post("pool/raid", raid="raid1c3"); time.sleep(4); print("  at the power cut", v.get("status")["pool"]); v.kill(); back(v, "ok", disks=[a, b, c, d]); raid_done(v, "raid1c3")
    ok(v.get("status")["pool"]["spare"] == 2 and fetch(v, "docs", "big.bin") == h, "power cut while converting to three copies, goes on by itself until done")
    v.post("power", action="off"); v.wait_off(); e, g = v.disk("e", 1700), v.disk("g", 1700); p = back(v, "degraded", disks=[b, d, e, g]); p = v.get("status")["pool"]
    ok(p["fixable"] and p["spare"] == 0 and "2 disks" in p["detail"], "two disks lost at once: " + p["detail"]); ok(fetch(v, "docs", "big.bin") == h, "the whole file can be read")
    free = [x["name"] for x in v.get("status")["disks"] if not x.get("use")]; v.post("pool/replace", disks=v.pick(free[0]), confirm=free[0]); t = time.time()
    while v.get("status")["pool"]["state"] == "rebuilding" and time.time() - t < 200: time.sleep(1)
    p = v.get("status")["pool"]; ok(p["state"] == "degraded" and p["fixable"] and "1 disk" in p["detail"], f"after replacing the first one it still warns about the other {p}"); smb_ready(v); v.smbc("docs", "ann", U, f"put {f} no.bin"); ok("no.bin" not in v.smbc("docs", "ann", U, "ls")[1], "still no writing")
    v.post("pool/replace", disks=v.pick(free[1]), confirm=free[1]); v.wait_pool("ok", limit=200); raid_done(v, "raid1c3"); smb_ready(v); ok(v.get("status")["pool"]["spare"] == 2 and fetch(v, "docs", "big.bin") == h, "both replaced, three copies again"); put(v, "docs", f"put {f} new.bin")
    v.post("power", action="off"); v.wait_off(); back(v, "degraded", disks=[e, g]); ok(fetch(v, "docs", "big.bin") == h and fetch(v, "docs", "new.bin") == h, "the two new disks have all the data")

def admin_ui(url, file, *more):
    shots = os.environ.get("SHOTS") or os.path.join(OUT, "shots"); os.makedirs(shots, exist_ok=True)
    r = subprocess.run(["node", os.path.join(ROOT, "test/admin_ui.js"), url, PW, os.path.join(OUT, file), shots, *more], timeout=600, capture_output=True, text=True); print(r.stdout, flush=True); ok(r.returncode == 0, "update and going back in the browser " + r.stderr[-1500:])

def raidui(v):
    """choosing RAID, changing RAID, updating and going back in the browser"""
    v.start([v.disk(x) for x in "abcd"]); v.post("setup", password=PW); admin_ui(f"http://127.0.0.1:{v.web}", "test-good.update", "raid"); v.post("login", password=PW); ok(v.get("status")["pool"]["raid"] == "raid10", "still RAID 10 after changing the version twice")

def raidfull(v):
    """adds a disk because the storage is almost full: the old disks have no room to convert, so data must move to the new one first"""
    ds = [v.disk(x, 1500) for x in "abcde"]; v.start(ds); v.post("setup", password=PW); v.post("pool", raid="raid1", disks=v.pick("sda", "sdb"), confirm="sda sdb"); v.post("user", name="ann", password=U); v.post("share", name="docs", users=[]); v.wait_pool("ok"); smb_ready(v)
    f, h = blob(v.work, 100); n = 10; [put(v, "docs", f"put {f} f{i}.bin") for i in range(n)]
    p = until(lambda: (p := v.get("status")["pool"])["free"] < 350e6 and p, "written to the disks", 60)
    keep = list(range(n)); same = lambda: all(fetch(v, "docs", f"f{i}.bin") == h for i in keep); ok(True, f"put in {n} files until {p['free'] / 1e6:.0f} of {p['total'] / 1e6:.0f} MB")
    def settle():
        while (q := v.get("status")["pool"])["busy"]: time.sleep(1)
        return q
    v.post("pool/raid", raid="raid1", disks=v.pick("sdc"), confirm="sdc"); q = settle(); note = q.get("note", "")
    if note:  # the simulated disk is so small that not a single chunk can be moved
        ok("Delete some files or restore points" in note and same(), "too full to move anything, and it tells what to do: " + note)
        v.post("power", action="reboot"); v.wait_up(); back(v, "ok"); settle(); [v.smbc("docs", "ann", U, f"del f{i}.bin") for i in (1, 4, 7)]; [keep.remove(i) for i in (1, 4, 7)]
        v.post("snapshot/delete", snap="all"); until(lambda: v.get("status")["pool"]["free"] > p["free"] + 200e6, "the disks give the space back, which Btrfs does in the background", 120); v.post("pool/raid", raid="raid1"); q = settle(); ok(not q.get("note") and same(), f"after deleting three files the same command works {q.get('note', '')}")
    ok(q["free"] > q["total"] * .35, f"one more disk in an almost full RAID 1, free {p['free'] / 1e6:.0f} -> {q['free'] / 1e6:.0f} of {q['total'] / 1e6:.0f} MB")
    v.post("pool/raid", raid="raid10", disks=v.pick("sdd", "sde"), confirm="sdd sde"); raid_done(v, "raid10"); ok(same(), "two more disks and a change to RAID 10, all files are there")
    refuses("the same command again after it is done", v.post, "pool/raid", raid="raid10")

def raidbad(v):
    """the types without copies: not enough space to convert, a missing disk, then starting over"""
    a, b, c, d = (v.disk(x) for x in "abcd"); v.start([a, b, c]); v.post("setup", password=PW)
    refuses("RAID 10 needs four disks", v.post, "pool", raid="raid10", disks=v.pick("sda", "sdb", "sdc"), confirm="sda sdb sdc"); ok(not any(open(a, "rb").read(1 << 20)), "refused commands don't touch the disks")
    v.post("pool", raid="raid0", disks=v.pick("sda", "sdb"), confirm="sda sdb"); v.post("user", name="ann", password=U); v.post("share", name="docs", users=[]); p = v.get("status")["pool"]; ok(p["raid"] == "raid0" and p["spare"] == 0 and p["total"] > 1.1e9, "RAID 0 gives the full space of both disks")
    f, h = blob(v.work, 340); [put(v, "docs", f"put {f} big{i}.bin") for i in range(2)]; refuses("700 MB of data can't become RAID 1 on two disks", v.post, "pool/raid", raid="raid1"); ok(v.get("status")["pool"]["raid"] == "raid0", "still RAID 0")
    v.post("power", action="off"); v.wait_off(); back(v, "degraded", disks=[a, d]); p = v.get("status")["pool"]; ok(not p["fixable"] and "no copies" in p["detail"], p["detail"]); ok("big1.bin" in v.smbc("docs", "ann", U, "ls")[1], "the file list can still be seen"); refuses("a new disk doesn't help, so it is refused", v.post, "pool/replace", disks=v.pick("sdb"), confirm="sdb")
    v.post("pool/forget"); v.wait_up(); v.post("login", password=PW); s = v.get("status"); ok(s["pool"]["state"] == "none" and len(s["shares"]) == 1 and len(s["users"]) == 1 and s["found"], "stop using it and reboot: users and shares are still there, and the old disks can be chosen again")
    v.post("pool", raid="single", disks=v.pick("sda", "sdb"), confirm="sda sdb"); p = v.wait_pool("ok"); ok(p["raid"] == "single" and p["total"] > 1.1e9, "make a new one with combined space"); smb_ready(v); g, k = blob(v.work, 60, "one"); [put(v, "docs", f"put {g} f{i}.bin") for i in range(8)]
    v.post("power", action="off"); v.wait_off(); back(v, "degraded", disks=[a]); n = sum(fetch(v, "docs", f"f{i}.bin") == k for i in range(8)); ok(0 < n < 8, f"one disk of the combined space missing, still readable: {n} of 8 files")
    v.post("power", action="off"); v.wait_off(); back(v, "ok", disks=[a, d]); ok(all(fetch(v, "docs", f"f{i}.bin") == k for i in range(8)), "with the old disk back every file is there")

def uefi(v):
    v.uefi = True
    a = v.disk("a")
    make(v, [a], ["sda"])
    ok(True, "boots with UEFI")
    f, h = blob(v.work, 10); put(v, "docs", f"put {f} big.bin")
    v.monitor("system_powerdown"); v.wait_off()
    ok(True, "the power button shuts it down")
    v.start([a]); v.post("login", password=PW); v.wait_pool("ok"); smb_ready(v)
    ok(fetch(v, "docs", "big.bin") == h, "settings, users and files are all there after a reboot")
    v.post("user", name="bob", password=U); v.kill()
    v.start([a]); v.post("login", password=PW)
    ok("bob" in [u["name"] for u in v.get("status")["users"]], "a power cut right after saving loses nothing")
    v.kill()
    n = VM(v.work + "/new", 512); n.start([a])  # a new USB drive without the old settings
    try:
        n.post("setup", password=PW); s = n.get("status")
        ok(len(s["found"]) == 1 and s["pool"]["state"] == "none", "the new USB drive sees the old pool")
        n.post("pool/import", uuid=list(s["found"])[0]); n.post("user", name="ann", password=U); n.post("share", name="docs", users=[])
        ok(fetch(n, "docs", "big.bin") == h, "the old pool is used again without formatting, with all files")
    finally: n.kill()

def lowmem(v):
    v.mem = 128
    a = v.disk("a"); make(v, [a], ["sda"])
    f, h = blob(v.work, 60); put(v, "docs", f"put {f} big.bin")
    ok(fetch(v, "docs", "big.bin") == h, "a machine with 128 MB of memory can send and receive a 60 MB file")
    hd = {"Content-Type": "application/json"}; base = f"http://127.0.0.1:{v.web}/api/files/"
    with urllib.request.urlopen(urllib.request.Request(base + "login", json.dumps(dict(name="ann", password=U)).encode(), hd), timeout=30) as x: ck = x.headers["Set-Cookie"].split(";")[0]
    with urllib.request.urlopen(urllib.request.Request(base + "put?share=docs&path=&name=web.bin", open(f, "rb").read(), {"Content-Type": "application/octet-stream", "Cookie": ck}), timeout=90) as x: x.read()
    with urllib.request.urlopen(urllib.request.Request(base + "get?share=docs&path=web.bin", headers={"Cookie": ck}), timeout=90) as x: ok(hashlib.sha256(x.read()).hexdigest() == h, "a machine with 128 MB of memory can send and receive 60 MB through the files page")
    try: r = "accepted, version " + v.upload(bundle("good"))
    except ValueError as e: r = str(e); ok("Not enough memory" in r, "refused because of too little memory")
    ok(fetch(v, "docs", "big.bin") == h, "an update file sent to a machine with 128 MB of memory, and it still works: " + r)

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
            if time.time() - t > limit: raise AssertionError(f"VPN stuck at {s}")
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
        refuses("a strange server address is refused", v.post, "vpn", enabled=True, server="file:///etc/passwd")
        v.post("vpn", enabled=True, server=net.url); s = wait("login")
        ok(s["qr"].startswith("data:image/png"), "turning VPN on gives a link and a QR code")
        net.approve(s["url"]); s = wait("on"); ip = s["ip"]
        ok(True, f"connected {ip} {s['name']}")
        smb, web = net.forward(ip, 445), net.forward(ip, 80)
        def web_soon(limit=20):  # after it says connected, the two sides still take about 2 seconds to find each other
            t = time.time()
            while not (r := web_ok(web)) and time.time() - t < limit: time.sleep(1)
            return r
        ok(web_soon(), "the web page opens over VPN")
        for n in range(1, 5):
            if vfetch("ann", smb): break
            print("  trying again:", v.last[1][1].strip()[:120], v.last[2])
        else: ok(False, "downloading a file over VPN")
        ok(True, f"an allowed user gets the same 10 MB file over VPN (try {n})")
        def weblogin(n):
            r = urllib.request.Request(f"http://127.0.0.1:{web}/api/files/login", json.dumps(dict(name=n, password=U)).encode(), {"Content-Type": "application/json"})
            try:
                with urllib.request.urlopen(r, timeout=20) as x: return x.status == 200
            except urllib.error.HTTPError: return False
        ok(weblogin("ann") and not weblogin("bob"), "the files page over VPN only lets in people with VPN access")
        ok(not vfetch("bob", smb) and fetch(v, "docs", "big.bin", "bob") == h, "a user without it only gets in at home")
        time.sleep(5); m = v.get("status")["mem_used"]
        print(f"  memory: VPN off {base / 1e6:.0f} MB, VPN on {m / 1e6:.0f} MB")
        v.post("user/vpn", name="ann", enabled=False)
        ok(not vfetch("ann", smb), "without VPN access they can't get in any more")
        v.post("user/vpn", name="ann", enabled=True)
        v.post("power", action="off"); v.wait_off()
        # plugged into a network with public IPs: the LAN must not get in, but VPN must come back by itself
        v.start([a], net=",net=8.8.8.0/24", wait=False); t = time.time()
        while not web_ok(web):
            if time.time() - t > 80: raise AssertionError("VPN didn't come back after the reboot")
            time.sleep(1)
        ok(True, "after a reboot VPN comes back by itself without signing in again")
        t = time.time()
        while not vfetch("ann", smb) and time.time() - t < 20: time.sleep(1)
        ok(vfetch("ann", smb), "downloading over VPN works after the reboot")
        ok(not web_ok(v.web) and v.smbc("docs", "ann", U, "ls")[0] != 0, "from a public IP neither the web page nor SMB opens")
        v.kill(); v.start([a]); v.post("login", password=PW); wait("on")
        new = v.get("status")["version"] + "-good"; v.upload(bundle("good")); switch(v); settled(v, new); wait("on")
        t = time.time(); until(lambda: web_ok(web), "the web page over VPN after the update", 60); print(f"  the web page opens over VPN {time.time() - t:.0f} seconds after the version was confirmed")
        ok(until(lambda: vfetch("ann", smb), "SMB over VPN after the update", 30), "an update while VPN is on: VPN is back before the new version is confirmed")
        v.post("vpn", enabled=False); time.sleep(4); s = v.get("status")
        ok(s["vpn"]["state"] == "off" and not web_ok(web), "with VPN off nothing gets in over VPN")
        ok(s["mem_used"] < base + 12e6, f"turning VPN off gives the memory back ({s['mem_used'] / 1e6:.0f} MB)")
        v.post("vpn", enabled=True, server=net.url); wait("on"); v.post("vpn/logout")
        v.post("vpn", enabled=True, server=net.url); s = wait("login")
        ok(True, "after signing out of the account a new sign-in is needed")
    except BaseException:
        print("last SMB", getattr(v, "last", None))
        for n in ("client.log", "hs.log"): print(n, open(v.work + "/net/" + n).read()[-1500:])
        raise
    finally: net.close()

class Ntfy:
    """A simulated notification server"""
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
        raise AssertionError(f"no notification {text}: {self.got}")

def until(f, what, limit=60):
    t = time.time()
    while not (r := f()):
        if time.time() - t > limit: raise AssertionError("took too long: " + what)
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
    ok(st == {"ลบ.bin": "deleted", "อยู่.bin": "same", "แก้.bin": "changed", "งาน": "same"}, "the web page tells which files were deleted or changed")
    for k in (dict(snap=snap, share="docs", path="../.."), dict(snap="..", share="docs", path=""), dict(snap=snap, share="..", path=""), dict(snap=snap, share="docs", path="/etc")):
        refuses(f"nothing leads out of the share {k['snap'][:2]} {k['share']} {k['path']}", v.get, q(**k))
    def back(path):
        v.post("snapshot/restore", snap=snap, share="docs", path=path, label="2026-12-24 22.00")
        r = until(lambda: (x := v.get("status")["snaps"]["restore"]) and not x["running"] and x, "restore")
        if r.get("error"): raise AssertionError(r)
        return r["result"]
    ok(back("งาน/ลบ.bin") == "docs/งาน/ลบ.bin" and fetch(v, "docs", "งาน/ลบ.bin") == h, "a deleted file comes back to its place with the same content")
    copy = back("แก้.bin").split("/", 1)[1]
    ok(copy != "แก้.bin" and fetch(v, "docs", copy) == h and fetch(v, "docs", "แก้.bin") == h2, "a changed file gets the old copy next to it, the current one isn't overwritten")
    whole = back("").split("/", 1)[1]
    ok(fetch(v, "docs", whole + "/งาน/อยู่.bin") == h, "a whole share can be restored")
    put(v, "docs", f'del "งาน/ลบ.bin"; put {g} "งาน/ใหม่.bin"')
    ok(True, "restored files can be changed and deleted as usual")
    ok(v.get("status")["pool"]["free"] > used - 45e6, "restoring takes no extra space")
    ok(v.smbc("docs", "ann", U, "cd ../.snapshots; ls")[1].count(snap) == 0 and v.smbc(".snapshots", "ann", U, "ls")[0] != 0, "restore points can't be reached over SMB")
    n = len(v.get("snapshots")); v.post("power", action="off"); v.wait_off()
    v.start([a], rtc=3700); v.post("login", password=PW); v.wait_pool("ok")
    until(lambda: len(v.get("snapshots")) == n + 1, "automatic restore point", 100)
    ok(True, "after an hour the system makes a restore point by itself")
    v.post("power", action="off"); v.wait_off()
    v.start([a], rtc=10 * 366 * 86400); v.post("login", password=PW); v.wait_pool("ok")
    until(lambda: len(v.get("snapshots")) == n + 2, "restore point after the clock was wrong", 100)
    ok(snap in [x["id"] for x in v.get("snapshots")], "the clock was off by 10 years, old restore points are still there")
    v.post("snapshot/delete", snap="all"); ok(v.get("snapshots") == [], "all restore points can be deleted")

def care(v):
    a, b, nv = v.disk("a"), v.disk("b"), v.disk("nv")
    n = Ntfy(); make(v, [a, b], ["sda", "sdb"])
    f, h = blob(v.work, 30); put(v, "docs", f"put {f} big.bin"); v.post("power", action="off"); v.wait_off()
    chunk = open(f, "rb").read(65536); raw = open(a, "rb").read(); i = raw.find(chunk); del raw
    ok(i > 0, "the file's content was found on the disk")
    with open(a, "r+b") as d: d.seek(i); d.write(os.urandom(1 << 20))
    v.start([a, b], nvme=nv); v.post("login", password=PW); v.wait_pool("ok")
    v.post("notify", enabled=True, server=n.url); v.post("notify/test")
    m = n.wait("Notifications work", 10); topic = v.get("status")["notify"]["topic"]
    ok(m["topic"] == topic and len(topic) > 30, "the test message reaches the phone, the topic can't be guessed")
    until(lambda: v.get("status")["scrub"]["last"][:4] != "0001", "reading the state of the check", 100)
    def scrub():
        v.post("scrub", action="start")
        return until(lambda: (x := v.get("status")["scrub"]) and not x["running"] and x, "checking the data")
    s = scrub(); ok(s["corrected"] >= 200 and s["uncorrectable"] == 0, f"damaged data is found and repaired {s['corrected']} places")
    ok(scrub()["corrected"] == 0, "a second check finds no damage")
    n.wait("Disk errors"); ok(True, "a notification about disk errors")
    v.post("pool/clearerrors"); ok(v.get("status")["pool"]["errors"] == 0, "the counter can be cleared")
    v.post("health"); x = v.get("status")["health"]
    ok(x["sda"]["level"] == "ok" and x["nvme0n1"]["level"] == "ok", f"SMART can be read on both SATA and NVMe {x['nvme0n1']}")
    n.down = True; v.monitor("qom-set /machine/peripheral/nv0 smart_critical_warning 4"); v.post("health")
    ok(v.get("status")["health"]["nvme0n1"]["level"] == "fail", "the disk says it will fail, the web page warns")
    until(lambda: v.get("status")["notify"].get("error"), "reports that it couldn't send", 20); n.down = False
    m = n.wait("about to fail"); ok(m["priority"] == 5, "the notification server was down and came back, no message is lost")
    v.post("power", action="off"); v.wait_off(); n.got.clear()
    v.start([b]); n.wait("A storage disk is missing"); ok(True, "a disk went missing after a reboot, it notifies by itself")

def space(v):
    a = v.disk("a", 1500); make(v, [a], ["sda"])
    f, h = blob(v.work, 200); put(v, "docs", f"put {f} old.bin"); v.post("snapshot/create")
    put(v, "docs", f"put {f} x; del old.bin; del x") ; keep = []
    for i in range(3):
        time.sleep(1.1); g, _ = blob(v.work, 1, f"s{i}"); put(v, "docs", f"put {g} s{i}"); v.post("snapshot/create")
    ids = [x["id"] for x in v.get("snapshots")]
    p = v.get("status")["pool"]; g, h2 = blob(v.work, int(p["free"] - p["total"] * .08) >> 20, "live"); put(v, "docs", f"put {g} live.bin")
    p = until(lambda: (x := v.get("status")["pool"]) and x["free"] * 10 < x["total"] and x, "data to the disks"); ok(True, f"less than 10% of the space is left ({p['free'] >> 20} MB)")
    t = time.time(); seen = []
    def back():
        x = (len(v.get("snapshots")), v.get("status")["pool"]["free"] >> 20)
        if not seen or seen[-1][1:] != x: seen.append((round(time.time() - t),) + x)
        return x[1] << 20 > p["free"] + 150e6
    try: until(back, "space back", 240)
    finally: print("  (seconds, restore points, free MB):", seen, "restore points at the start", ids, flush=True)
    now = [x["id"] for x in v.get("snapshots")]
    ok(ids[-1] not in now and set(ids[:3]) <= set(now), "only the oldest restore points are deleted, the last three stay, and the space really comes back")
    ok(fetch(v, "docs", "live.bin") == h2, "current files aren't affected")

def bundle(kind): return open(os.path.join(OUT, f"test-{kind}.update"), "rb").read()

def short_trial(v, sec):
    cfg = v.usb_cmd("mtype", "::/grub/grub.cfg").replace(b"trial=300", b"trial=%d" % sec)
    v.usb_cmd("mcopy", "-o", "-", "::/grub/grub.cfg", input=cfg)

def settled(v, ver, limit=240):
    """wait until this version answers and isn't on trial"""
    t = time.time(); last = None
    while time.time() - t < limit:
        try:
            v.post("login", password=PW); s = v.get("status"); last = (s["version"], s["update"])
            if s["version"] == ver and not s["update"]["trial"]: return s["update"]
        except (OSError, ValueError, http.client.HTTPException): pass
        time.sleep(1)
    raise AssertionError(f"didn't come back as version {ver}: {last}")

def switch(v): v.post("update/switch", password=PW); time.sleep(4)  # unsigned versions need the password, signed ones don't use this field

def update(v):
    short_trial(v, 50)
    a = v.disk("a"); make(v, [a], ["sda"]); base = v.get("status")["version"]
    f, h = blob(v.work, 10); put(v, "docs", f"put {f} big.bin")
    good = bundle("good"); bad = bytearray(good); bad[9 << 20] ^= 1
    refuses("a file with one wrong bit is refused", v.upload, bytes(bad))
    refuses("an incomplete file is refused", v.upload, good[:12 << 20])
    refuses("another kind of file is refused", v.upload, os.urandom(1 << 20))
    refuses("without a second version there is nothing to switch to", v.post, "update/switch")
    ok(v.upload(bundle("nosmb")) == base + "-nosmb", "a version with broken SMB is accepted (the file is right but not everything works)")
    switch(v); u = settled(v, base)
    ok("SMB" in u["notice"], "SMB doesn't start, the machine goes back to the old version by itself and says why: " + u["notice"])
    v.wait_pool("ok"); smb_ready(v); ok(fetch(v, "docs", "big.bin") == h, "files and settings are all there after going back")
    v.upload(good); switch(v); u = settled(v, base + "-good")
    ok(u["other"] == base and "Now on version" in u["notice"], "updates to the new version and confirms it by itself (BIOS)")
    smb_ready(v); ok(fetch(v, "docs", "big.bin") == h, "the new version sees the old files")
    v.post("power", action="off"); v.wait_off(); v.start([a]); settled(v, base + "-good")
    ok(True, "after a restart it is still the new version")
    switch(v); settled(v, base); ok(True, "the button goes back to the old version")

def updatebad(v):
    v.uefi = True
    a = v.disk("a"); make(v, [a], ["sda"]); base = v.get("status")["version"]
    v.upload(bundle("panic")); switch(v); u = settled(v, base)
    ok("panic" in open(v.log, errors="replace").read() and base + "-panic" in u["notice"], "the new version's kernel crashes, the machine goes back by itself (UEFI)")
    t = threading.Thread(target=lambda: quiet(v.upload, bundle("good"))); t.start()
    n = os.stat(v.usb).st_mtime; until(lambda: os.stat(v.usb).st_mtime > n, "started writing the USB drive"); time.sleep(.3); v.kill(); t.join()
    v.start([a]); u = settled(v, base); ok(True, f"power cut while writing the new version, the old one boots (other slot: {u.get('other')})")
    v.upload(bundle("good")); switch(v)
    def trying():  # ask briefly, a request sent during the reboot may hang until the new version has confirmed itself
        c = http.client.HTTPConnection(v.addr, v.web, timeout=2); c.request("GET", "/api/state"); c.getresponse().read(); c.close()
        v.post("login", password=PW); s = v.get("status"); return s["version"] == base + "-good" and s["update"]["trial"]
    until(lambda: quiet(trying), "the new version started its trial", 90); v.kill()
    v.start([a]); u = settled(v, base); ok("before the version was confirmed" in u["notice"], "power cut before the new version was confirmed, back to the old one")
    switch(v); settled(v, base + "-good"); ok(True, "the second try works (UEFI)")

def quiet(f, *a):
    try: return f(*a)
    except (OSError, ValueError, http.client.HTTPException): return None

def static(v):
    a = v.disk("a"); make(v, [a], ["sda"]); f, h = blob(v.work, 5); put(v, "docs", f"put {f} big.bin")
    want = dict(ip="10.0.2.50/24", gateway="10.0.2.2", dns=["10.0.2.3"])
    refuses("an IP another machine uses is refused", v.post, "net", net=dict(want, ip="10.0.2.3/24"))
    refuses("a router that doesn't exist is refused", v.post, "net", net=dict(want, gateway="10.0.2.77"))
    refuses("a router in another network is refused", v.post, "net", net=dict(want, gateway="10.0.9.1"))
    ok(v.get("status")["net"]["config"] == {}, "refused commands change nothing")
    ok(v.post("net", net=want)["ip"] == "10.0.2.50", "starts trying a fixed IP"); t = time.time(); time.sleep(8)
    ok(not quiet(v.get, "status"), "the old address is closed")
    v.kill(); v.start([a]); v.post("login", password=PW); ok(v.get("status")["net"]["config"] == {}, "power cut before confirming, back to DHCP")
    v.post("net", net=want); t = time.time(); time.sleep(8); v.swap(); old, v.cookie = v.cookie, ""
    until(lambda: quiet(v.get, "state"), "the new address answers"); time.sleep(1); v.swap(); v.cookie = old  # opening the page without signing in doesn't count
    s = until(lambda: quiet(v.get, "status"), "back to the old settings", 150)
    ok(time.time() - t > 100 and s["net"]["notice"] and s["net"]["config"] == {}, f"nobody confirmed, the old settings came back by themselves in {time.time() - t:.0f} seconds")
    v.post("net", net=want); time.sleep(5); v.swap(); until(lambda: quiet(v.get, "state"), "the new address answers"); v.post("login", password=PW)
    v.get("status"); s = until(lambda: (x := v.get("status")) and "trial" not in x["net"] and x, "confirm", 10)
    ok(s["net"]["config"]["ip"] == want["ip"] and s["net"]["ports"][0]["gateway"] == "10.0.2.2", "signing in through the new address = confirmed"); time.sleep(1)
    v.post("power", action="off"); v.wait_off(); v.guest = "10.0.2.50"; v.start([a]); v.post("login", password=PW); v.wait_pool("ok"); smb_ready(v)
    ok(fetch(v, "docs", "big.bin") == h, "a new boot uses the fixed IP at once, and files open over SMB")
    r = v.post("net", net={}); ok(r["ip"] == "10.0.2.15", "on the way back DHCP tells the new IP in advance"); time.sleep(5); v.swap()
    until(lambda: quiet(v.get, "state"), "back to DHCP"); v.post("login", password=PW); v.get("status"); time.sleep(2)
    ok(v.get("status")["net"]["config"] == {}, "can go back to DHCP"); v.post("net", net=want); time.sleep(5); v.swap()
    until(lambda: quiet(v.get, "state"), "fixed IP again"); v.post("login", password=PW); v.get("status"); time.sleep(2)
    v.post("power", action="off"); v.wait_off(); v.usb_cmd("mcopy", "-", "::/Reset-Network.txt", input=b"x"); v.guest = "10.0.2.15"
    v.start([a]); v.post("login", password=PW); s = v.get("status")
    ok(s["net"]["config"] == {} and s["users"], "with a reset-network file on the USB drive it goes back to DHCP, the users are still there")
    v.post("power", action="off"); v.wait_off(); ok(b"eset" not in v.usb_cmd("mdir", "-b", "::/"), "the reset-network file is deleted, so not every boot resets")

def upgrade(v):
    """the 0.3.0 USB drive the user really got → write the USB drive again and copy the old settings back"""
    new = v.usb; v.usb = os.path.join(v.work, "old.img")
    subprocess.run(f"gzip -dc {os.path.join(ROOT, 'dist/tinynas-0.3.0.img.gz')} > {v.usb}", shell=True, check=True)
    a = v.disk("a"); make(v, [a], ["sda"]); ok(v.get("status")["version"] == "0.3.0", "starting from 0.3.0")
    f, h = blob(v.work, 10); put(v, "docs", f"put {f} big.bin"); v.post("snapshot/create"); v.post("notify", enabled=True, server="http://10.0.2.2:9")
    topic = v.get("status")["notify"]["topic"]; v.post("power", action="off"); v.wait_off()
    cfg = v.usb_cmd("mtype", "::/config.json"); v.usb = new; v.usb_cmd("mcopy", "-", "::/config.json", input=cfg)
    v.start([a]); v.post("login", password=PW); v.wait_pool("ok"); smb_ready(v); s = v.get("status")
    ok(s["version"] != "0.3.0" and fetch(v, "docs", "big.bin") == h and s["snaps"]["count"] >= 1 and s["notify"]["topic"] == topic, "users, files, restore points and the notification topic are all there")

ISO = os.path.join(OUT, "tinynas.iso")

def install(v, name):
    d = next(d for d in v.get("state")["disks"] if d["name"] == name)
    v.post("install", disks=[dict(name=name, seq=d["seq"])], confirm=name)
    refuses("can't shut down while installing", v.post, "power", action="off")
    s = until(lambda: (x := v.get("state")) and x["state"] in ("done", "error") and x, "install", 120)
    ok(s["state"] == "done", f"installed on {name} and it reads back the same {s['error']}")

def blank_usb(v, mb=200):
    v.usb = os.path.join(v.work, "stick.img")
    with open(v.usb, "wb") as f: f.truncate(mb << 20)

def iso_cd(v, uefi):
    v.uefi = uefi; a = v.disk("a"); make(v, [a], ["sda"]); f, h = blob(v.work, 5); put(v, "docs", f"put {f} big.bin"); v.post("power", action="off"); v.wait_off()
    blank_usb(v); v.start([a], cd=ISO); s = v.get("state")
    ok(s.get("installer") and s["disks"][0]["name"] == "sdb" and not s["disks"][0].get("blocked"), "the installer boots from CD")
    refuses("refuses to erase a TinyNAS data disk", v.post, "install", disks=[dict(name="sda", seq=next(d["seq"] for d in s["disks"] if d["name"] == "sda"))], confirm="sda")
    refuses("no other API while installing", v.post, "setup", password=PW)
    install(v, "sdb"); v.post("power", action="off"); v.wait_off(); v.start([a]); v.post("setup", password=PW)
    v.post("pool/import", uuid=list(v.get("status")["found"])[0]); v.post("user", name="ann", password=U); v.post("share", name="docs", users=[])
    smb_ready(v); ok(fetch(v, "docs", "big.bin") == h, "the installed system boots and opens the old data on the disks")

def iso_usb(v, uefi):
    v.uefi = uefi; blank_usb(v)
    with open(v.usb, "r+b") as f: f.write(open(ISO, "rb").read())
    a = v.disk("a"); v.start([a]); ok(v.get("state").get("installer"), "the ISO written to a USB drive boots the installer")
    install(v, "sdb"); v.post("power", action="reboot")
    until(lambda: quiet(lambda: v.get("state").get("setup")), "the system installed over its own USB drive", 90)
    v.post("setup", password=PW); v.post("pool", disks=v.pick("sda"), confirm="sda"); v.kill(); v.start([a]); v.post("login", password=PW)
    ok(v.wait_pool("ok"), "installed over the USB drive it booted from, works after a reboot and remembers settings")

def iso_disk(v, uefi, kind):
    """a machine or virtual machine without any USB drive: from the CD to its own disk"""
    v.uefi = uefi; v.usb = None; a, b = v.disk("a", 300), v.disk("b"); name = dict(sata="sda", nvme="nvme0n1", virtio="vda")[kind]
    disks = [a, b] if kind == "sata" else [b]  # bootindex = the disk chosen in the boot menu
    if kind != "sata": v.extra = ["-drive", f"if=none,id=sys,format=raw,file={a}", "-device", dict(nvme="nvme,serial=NV1", virtio="virtio-blk-pci")[kind] + ",drive=sys,bootindex=1"]
    v.start(disks, cd=ISO); s = v.get("state"); ok(s.get("installer") and s["disks"][0]["name"] == name, f"the installer offers the smallest disk that fits first: {name}")
    install(v, name); v.post("power", action="off"); v.wait_off(); v.start(disks); v.post("setup", password=PW); s = v.get("status"); data = next(d["name"] for d in s["disks"] if d["size"] > 500e6)
    ok(next(d for d in s["disks"] if d["name"] == name)["use"] == "boot", "starts from its own disk without the CD, and the system disk isn't offered for files")
    v.post("pool", disks=v.pick(data), confirm=data); v.wait_pool("ok"); v.post("user", name="ann", password=U); v.post("share", name="docs", users=[]); smb_ready(v); f, h = blob(v.work, 5); put(v, "docs", f"put {f} big.bin")
    new = v.upload(open(os.path.join(OUT, "test-good.update"), "rb").read()); switch(v); settled(v, new); smb_ready(v); ok(fetch(v, "docs", "big.bin") == h, f"updates to {new}, settings and files are all there")

def twosys(v):
    """an old system drive left in next to the new one. Nothing tells which one the kernel came from, so it must not guess, and must not offer either for files"""
    sys2 = []
    for n in ("old", "new"): shutil.copy(v.usb, v.disk(n)); os.truncate(os.path.join(v.work, n), 300 << 20); sys2.append(os.path.join(v.work, n))
    drive = lambda p, dev, i: ["-drive", f"if=none,id=s{i},format=raw,file={p}", "-device", f"{dev},drive=s{i},bootindex={i}"]; old, new = drive(sys2[0], "nvme,serial=OLD", 5), drive(sys2[1], "virtio-blk-pci", 0)
    stick, v.usb, a = v.usb, None, v.disk("a"); v.extra = old + new; v.start([a], wait=False)
    s = until(lambda: quiet(lambda: (x := v.get("state"))["fatal"].startswith("More than one") and x), "the message", 90); ok("nvme0n1, vda" in s["fatal"] and not s["setup"], "two system drives: stops and names both: " + s["fatal"]); refuses("and nothing can be set up", v.post, "setup", password=PW)
    v.kill(); v.extra = new; v.start([a]); v.post("setup", password=PW); ok(v.get("status")["disks"][-1]["use"] == "boot", "works with only the new one")
    v.kill(); v.usb = stick; v.start([a]); v.post("login", password=PW); d = until(lambda: next((d for d in v.get("status")["disks"] if d.get("use") == "system"), None), "the USB drive", 30)
    ok("Another TinyNAS system drive" in d["holds"], "an old USB drive that shows up later isn't used, and the page says so"); refuses("it can't be erased", v.post, "pool", disks=v.pick(d["name"]), confirm=d["name"])

def isosata(v): iso_disk(v, False, "sata")
def isonvme(v): iso_disk(v, True, "nvme")
def isovirtio(v): iso_disk(v, False, "virtio")
def isocd(v): iso_cd(v, False)
def isocdefi(v): iso_cd(v, True)
def isousb(v): iso_usb(v, False)
def isousbefi(v): iso_usb(v, True)

def shipped(v, old="0.4.0", more=None, spare=()):
    """updates from the images the user really got"""
    v.usb = os.path.join(v.work, "old.img")
    img = next(p for p in (os.path.join(ROOT, "dist", d, f"tinynas-{old}.img.gz") for d in ("", "v" + old)) if os.path.exists(p))
    subprocess.run(f"gzip -dc {img} > {v.usb}", shell=True, check=True)
    make(v, [v.disk("a", 2500 if spare else 600), *spare], ["sda"]); f, h = blob(v.work, 5); put(v, "docs", f"put {f} big.bin"); ok(v.get("status")["version"] == old, "starting from " + old)
    new = v.upload(open(os.path.join(OUT, "tinynas.update"), "rb").read()); switch(v); settled(v, new); smb_ready(v)
    ok(fetch(v, "docs", "big.bin") == h, f"updated to {new} through the web page, files and users are all there")
    if more: more(new, old)
    switch(v); settled(v, old); ok(True, f"back to {old} works")

def shipped5(v): shipped(v, "0.5.0")
def shipped6(v): shipped(v, "0.6.0")
def shipped7(v): shipped(v, "0.7.0")
def shipped8(v): shipped(v, "0.8.0")
def shipped9(v): shipped(v, "0.9.0", lambda new, old: perms.rollback(v, ok, until, switch, settled, new, old, U))
def shipped10(v):
    """what is new in 0.11 (new RAID types, Docker) must not keep an old version from starting, and must work again after coming back"""
    def more(new, old):
        want = fetch(v, "docs", "big.bin"); same = lambda: fetch(v, "docs", "big.bin") == want
        new3 = [d["name"] for d in v.get("status")["disks"] if not d.get("use")]; v.post("pool/raid", raid="raid1c3", disks=v.pick(*new3), confirm=" ".join(new3)); raid_done(v, "raid1c3")
        v.upload(plugins.tnp("docker"), path="plugin/upload"); docker.suites.on(v); docker.suites.ready(v)
        switch(v); settled(v, old); smb_ready(v); p = v.get("status"); d = next(x for x in p["plugins"] if x["id"] == "docker"); print("  Docker in the old version", {k: d.get(k) for k in ("state", "detail", "report")})
        ok(p["pool"]["state"] == "ok" and same(), f"back to {old} and RAID 1 with three copies still opens"); v.post("user", name="new", password="new-pass-1")
        switch(v); settled(v, new); smb_ready(v); p = v.get("status"); ok(p["pool"]["raid"] == "raid1c3" and same() and len(p["users"]) == 2, "back on the new version with all data"); docker.suites.ready(v); ok(True, "Docker works again by itself")
    v.mem, v.fwd = 2048, [8200]; shipped(v, "0.10.0", more, [v.disk(x, 2500) for x in "bcd"])

def shipped11(v):
    """the old web plugin updates to one that can be public without setting it up again, and still works after going back"""
    def more(new, old):
        web = lambda: next(p for p in v.get("status")["plugins"] if p["id"] == "web"); on = lambda what: until(lambda: web()["state"] == "running", what, 40)
        v.upload(open(os.path.join(ROOT, "dist/v0.11.0/web-1.0.0.tnp"), "rb").read(), path="plugin/upload"); v.post("plugin/save", name="web", enabled=True, vpn=True, public=True, shares=[], settings=dict(site="docs")); on("web 1.0.0")
        ok(not web()["public"] and "site" not in web(), "the old plugin can't be made public, not even directly through the API"); v.upload(plugins.tnp("web"), path="plugin/upload"); on("web 1.2.1"); p = web()
        ok(p["version"] == "1.2.1" and p["enabled"] and not p["new_perms"] and not p["public"] and p["values"]["site"] == "docs", "the updated plugin goes on with its old settings and isn't public yet")
        v.post("plugin/save", name="web", enabled=True, vpn=True, public=True, shares=[], settings=dict(site="docs")); ok(web()["public"], "it can be made public")
        switch(v); settled(v, old); smb_ready(v); on("the website in the old version"); ok(True, f"back to {old} and the website at home still works"); switch(v); settled(v, new); smb_ready(v); on("the website"); ok(web()["public"], "back on the new version the settings are still there")
    v.fwd = [8080]; shipped(v, "0.11.0", more)

def shipped12(v):
    """sets a limit (the share becomes a subvolume), then goes back to a version that doesn't know it. All files must be there and writable, and after coming back the limit must still count"""
    def more(new, old):
        f, h = blob(v.work, 30, "q.bin"); lim = lambda: next(s for s in v.get("status")["shares"] if s["name"] == "docs"); v.post("share", name="docs", users=[], limit=100_000_000); until(lambda: not lim().get("busy"), "the limit works", 90); smb_ready(v); put(v, "docs", f"put {f} q.bin"); v.post("snapshot/create")
        t = v.post("totp/begin"); codes = v.post("totp/enable", code=extra.totp(t["secret"]), password=PW)["codes"]; v.post("totp/disable", password=PW, code=codes[0])
        switch(v); settled(v, old); smb_ready(v); ok(fetch(v, "docs", "q.bin") == h, f"back to {old} files in the once limited share still open"); put(v, "docs", f"put {f} r.bin"); v.post("user", name="new", password=U + "n"); switch(v); settled(v, new); smb_ready(v)
        s = until(lambda: (s := lim()) and not s.get("busy") and s, "ready", 90); print("  the limit after going back and forth", s.get("limit"), s.get("used")); v.post("share", name="docs", users=[], limit=100_000_000); until(lambda: not lim().get("busy"), "the limit works", 90); smb_ready(v)
        ok("NT_STATUS_DISK_FULL" in v.smbc("docs", "ann", U, f"put {f} s.bin; put {f} t.bin")[1] and fetch(v, "docs", "r.bin") == h, "back on the new version the limit is enforced, and files written by the old version are all there")
    shipped(v, "0.12.0", more)

def shipped13(v):
    """0.13 was in Thai only. After updating, everything is in English, plugins included once updated, and Thai can be chosen. Going back and forth keeps working"""
    def more(new, old):
        thai = lang.THAI.search; page = lambda: urllib.request.urlopen(f"http://{v.addr}:{v.web}/admin", timeout=30).read().decode(); plug = lambda: next(p for p in v.get("status")["plugins"] if p["id"] == "backup")
        ok('<html lang="en"' in page() and v.get("status")["lang"] == "en", "in English after updating from 0.13"); v.upload(open(os.path.join(ROOT, "dist/v0.13.0/backup-1.0.0.tnp"), "rb").read(), path="plugin/upload")
        st = dict(kind="rest", url="http://127.0.0.1:9/", password="vault-pass-1", at="03:30"); v.post("plugin/save", name="backup", enabled=True, vpn=False, shares=["docs"], settings=st, password=PW); until(lambda: plug()["state"] == "running", "backup 1.0.0", 60); ok(thai(plug()["name"]), "a plugin from 0.13 still works, in Thai")
        v.upload(plugins.tnp("backup"), path="plugin/upload"); until(lambda: plug()["state"] == "running" and plug()["version"] == "1.1.2", "backup 1.1.2", 60); p = plug(); ok(not thai(json.dumps(p, ensure_ascii=False)) and p["values"]["url"] == st["url"], "after updating it is in English with its old settings")
        v.post("lang", lang="th"); ok('<html lang="th"' in page() and thai(plug()["name"]), "Thai can be chosen"); switch(v); settled(v, old); smb_ready(v); until(lambda: plug()["state"] == "running", "the new plugin in the old version", 60); ok(thai(page()), f"back to {old}, and the new plugin runs there too")
        switch(v); settled(v, new); smb_ready(v); ok('<html lang="th"' in page() and v.get("status")["lang"] == "th", "back on the new version it is still in Thai")
    shipped(v, "0.13.0", more)

def shipped14(v): shipped(v, "0.14.0")
def shipped15(v):
    """a plugin turned on in 0.14.1 stays on after updating the NAS, then the plugin, and after going back"""
    def more(new, old):
        dav = lambda: next(p for p in v.get("status")["plugins"] if p["id"] == "webdav"); on = lambda ver, what: until(lambda: (p := dav())["state"] == "running" and p["version"] == ver, what, 60)
        switch(v); settled(v, old); smb_ready(v); v.upload(open(os.path.join(ROOT, "dist/v0.14.1/webdav-1.2.0.tnp"), "rb").read(), path="plugin/upload"); v.post("plugin/save", name="webdav", enabled=True, vpn=True, public=False, shares=["docs"], settings={}); on("1.2.0", "WebDAV in the old version")
        switch(v); settled(v, new); smb_ready(v); on("1.2.0", "the plugin after updating the NAS"); ok(not dav()["new_perms"], "the plugin stays on after updating the NAS")
        v.upload(plugins.tnp("webdav"), path="plugin/upload"); on("1.2.2", "the updated plugin"); ok(dav()["granted"] == ["docs"], "the updated plugin stays on with its share")
    shipped(v, "0.14.1", more)
def shipped16(v): shipped(v, "0.14.2")
def shipped17(v): shipped(v, "0.14.3")
def shipped18(v): shipped(v, "0.16.0")

def access2(v):
    """rights per person and moving files"""
    make(v, [v.disk("a", 900)], ["sda"]); perms.check(v, ok, refuses, until, blob)

def usbio(v):
    """Receiving an update must write the boot USB drive a few hundred times, not 2 KB at a time. After a power cut at any write the file system must be sound and the version in use untouched"""
    import fatcut
    from term import Term
    a = v.disk("a", 900); make(v, [a], ["sda"])
    for kind, what in (("good", "an empty slot"), ("app", "a slot with an old version")):
        v.post("power", action="off"); v.wait_off(); shutil.copy(v.usb, v.work + "/before"); v.usblog = v.work + "/usb.log"; open(v.usblog, "w").close(); v.start([a]); v.post("login", password=PW)
        t = time.time(); v.upload(bundle(kind), limit=400); t = time.time() - t; term = Term(v, PW); m = term.run("grep ' /boot ' /proc/mounts").split()[3].split(","); term.close(); v.post("power", action="off"); v.wait_off()
        n, bad, lost = fatcut.check(v.work + "/before", v.usblog, "a", "b"); v.usblog = None
        ok(n < 1500, f"updating{what} writes the USB drive {n} times in {t:.1f} seconds"); ok(not bad, f"a power cut after any write doesn't damage the USB drive {bad[:3]}"); ok(not lost, f"no space leaked {lost}")
        ok("ro" in m and "sync" in m, "the USB drive is read-only again when done"); v.start([a]); v.post("login", password=PW)

def filesui(v):
    """dragging files, details and the page of someone who can only view, in a real browser"""
    make(v, [v.disk("a", 900)], ["sda"]); v.post("user", name="bob", password=U + "b")
    v.post("share", name="งาน", users=["ann"], readers=["bob"]); v.post("share", name="รูปครอบครัว", users=["ann", "bob"]); v.post("share", name="หนัง", users=["bob"], readers=["ann"]); v.post("share/delete", name="docs")
    r = subprocess.run(["node", os.path.join(ROOT, "test/files_ui.js")], input=json.dumps(dict(url=f"http://127.0.0.1:{v.web}/", pw=dict(ann=U, bob=U + "b"), shots=os.environ.get("SHOTS", v.work))), capture_output=True, text=True, timeout=300)
    for l in r.stdout.splitlines(): print("  [browser]", l, flush=True)
    ok(r.returncode == 0, "the files page in the browser " + r.stderr[-800:])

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
    ok(not login("ann", "wrong-pass") and not login("ann", PW) and not login("nobody", ""), "a wrong password, the admin password and a name that doesn't exist can't open the files page")
    ann, bob = login(" Ann ", U), login("bob", U + "b"); ok(ann and bob, "the files page accepts a name a phone capitalized and added a space to")
    ok(v.smbc("docs", "Ann", U, "ls")[0] == 0 and v.smbc("docs", "ANN", U + "x", "ls")[0] != 0 and v.smbc("ลับ", "Ann", U, "ls")[0] != 0, "SMB accepts Ann, but passwords and rights are still checked the same")
    ok(req("GET", "me", ck=ann)[1]["shares"] == ["docs"], "only sees shares they have access to")
    bad = [req("GET", "list?" + qs(share="ลับ", path=""), ck=ann), req("GET", "list?" + qs(share="../..", path=""), ck=ann), req("GET", "list?" + qs(share=".snapshots", path=""), ck=ann),
           req("GET", "get?" + qs(share="docs", path="../ลับ"), ck=ann), req("GET", "get?" + qs(share="docs", path="/etc/passwd"), ck=ann), put_(ann, b"x", share="ลับ", path="", name="x"), put_(ann, b"x", share="docs", path="..", name="x")]
    ok(all(r[0] == 400 for r in bad), "can't open someone else's share or leave a share")
    s0 = v.cookie; v.cookie = ann; refuses("a user's cookie doesn't work for the admin page", v.get, "status"); v.cookie = s0
    ok(req("GET", "me", ck=s0)[0] == 401 and req("GET", "list?share=docs")[0] == 401, "a user must sign in first")
    f, h = blob(v.work, 40); data = open(f, "rb").read()
    n1, n2 = (put_(ann, data, share="docs", path="", name="รูป.jpg", mtime="1700000000000")[1]["name"] for _ in range(2))
    ok((n1, n2) == ("รูป.jpg", "รูป (2).jpg") and fetch(v, "docs", n1) == h == fetch(v, "docs", n2), "two files with the same name can be uploaded, neither is overwritten, and SMB shows the same")
    e = {x["name"]: x for x in req("GET", "list?share=docs&path=", ck=ann)[1]["entries"]}; ok(e["รูป.jpg"]["mtime"] == 1700000000, "the photo keeps its date")
    c, d, hh = req("GET", "get?" + qs(share="docs", path="รูป.jpg"), ck=ann, hdr={"Range": "bytes=1000000-1999999"}, raw=True)
    ok(c == 206 and d == data[1000000:2000000], "part of a file can be downloaded (videos can be skipped through)")
    put_(ann, b"<script>alert(1)</script>", share="docs", path="", name="x.html"); hh = req("GET", "get?" + qs(share="docs", path="x.html"), ck=ann, raw=True)[2]
    ok(hh["Content-Disposition"].startswith("attachment") and "octet" in hh["Content-Type"] and "sandbox" in hh["Content-Security-Policy"], "HTML files are downloaded, not opened as a web page")
    ok(req("POST", "mkdir", dict(share="docs", path="", name="งาน"), ck=ann)[0] == 200 and req("POST", "rename", dict(share="docs", path="x.html", name="รูป.jpg"), ck=ann)[0] == 400 and fetch(v, "docs", n1) == h, "renaming can't overwrite a file")
    put(v, "docs", f'put {f} "งาน/จากคอม.bin"; rename "งาน/จากคอม.bin" "งาน/ข.bin"; put {f} "งาน/ค.bin"; del "งาน/ค.bin"'); ok(True, "folders made in the web page can be written and deleted over SMB")
    ok(req("POST", "delete", dict(share="docs", paths=["งาน", ""]), ck=ann)[0] == 400 and req("POST", "delete", dict(share="docs", paths=["งาน", "x.html"]), ck=ann)[0] == 200, "several items can be deleted, but not a whole share")
    s = socket.create_connection(("127.0.0.1", v.web)); s.sendall((f"POST /api/files/put?{qs(share='docs', path='', name='half.bin')} HTTP/1.1\r\nHost: 127.0.0.1\r\nCookie: {ann}\r\nContent-Type: application/octet-stream\r\nContent-Length: 50000000\r\n\r\n").encode() + data[:9000000]); time.sleep(1); s.close(); time.sleep(1)
    ok("half" not in v.smbc("docs", "ann", U, "ls")[1] and "tinynas-upload" not in v.smbc("docs", "ann", U, "ls")[1], "a connection lost while sending leaves no half file")
    ok(put_(ann, None, share="docs", path="", name="z")[0] in (200, 400), "an empty request doesn't crash anything")
    n = 24 << 20; s = socket.create_connection(("127.0.0.1", v.web)); s.sendall((f"POST /api/files/put?{qs(share='docs', path='', name='ช้า.bin')} HTTP/1.1\r\nHost: 127.0.0.1\r\nCookie: {ann}\r\nContent-Type: application/octet-stream\r\nContent-Length: {n}\r\n\r\n").encode())
    for i in range(12): s.sendall(data[i * n // 12:(i + 1) * n // 12]); time.sleep(3.2)
    s.settimeout(30); r = s.recv(4096); ok(b" 200 " in r.split(b"\r\n")[0] and fetch(v, "docs", "ช้า.bin") == hashlib.sha256(data[:n]).hexdigest(), "a slow connection can take longer than 30 seconds and still get the whole file")
    rs = [put_(ann, data, share="ลับ", path="", name="x") for _ in range(5)]; ok(all(r[0] == 400 and "you don't have access" in r[1] for r in rs), "a big file that is refused gets the reason every time, not only a dropped connection")
    time.sleep(8); m = v.get("status")["mem_used"] / 1e6; ok(m <= 105, f"memory after using the files page {m:.0f} MB")
    v.post("user", name="ann", password="new-pass-1"); ok(req("GET", "me", ck=ann)[0] == 401 and req("GET", "me", ck=bob)[0] == 200, "a new password signs out open devices at once, others aren't affected")
    v.post("share", name="docs", users=["ann"]); ok(req("GET", "list?share=docs&path=", ck=bob)[0] == 400, "taking away access to a share works at once")
    ann = login("ann", "new-pass-1"); s = socket.create_connection(("127.0.0.1", v.web)); s.sendall((f"POST /api/files/put?{qs(share='docs', path='', name='half.bin')} HTTP/1.1\r\nHost: 127.0.0.1\r\nCookie: {ann}\r\nContent-Type: application/octet-stream\r\nContent-Length: 50000000\r\n\r\n").encode() + data[:3000000])
    g = socket.create_connection(("127.0.0.1", v.web)); g.setsockopt(socket.SOL_SOCKET, socket.SO_RCVBUF, 4096); g.sendall(f"GET /api/files/get?{qs(share='docs', path=n1)} HTTP/1.1\r\nHost: 127.0.0.1\r\nCookie: {ann}\r\n\r\n".encode()); g.recv(1000); time.sleep(1)
    t = time.time(); v.post("power", action="off"); v.wait_off(); log = open(v.log, errors="replace").read(); ok(time.time() - t < 20, f"shutting down while people send and download files takes {time.time() - t:.0f} seconds")
    v.start([b]); v.post("login", password=PW); v.wait_pool("degraded"); ann = login("ann", "new-pass-1"); r = put_(ann, b"x", share="docs", path="", name="x"); smb_ready_as(v, "new-pass-1")
    ok(r[0] == 400 and "read-only" in r[1] and req("GET", "me", ck=ann)[1]["readonly"], "one disk missing: viewing works but uploading doesn't, with the reason")
    names = v.smbc("docs", "ann", "new-pass-1", "ls")[1]; ok("half" not in names and "tinynas-upload" not in names, "shutting down in the middle of an upload leaves no half file")

def smb_ready_as(v, pw):
    until(lambda: v.smbc("docs", "ann", pw, "ls")[0] == 0, "SMB", 20)

def app(v):
    """The phone app: a certificate over real ACME (Pebble), HTTPS over VPN, Web Push notifications and staying signed in after a reboot"""
    import ssl
    from tailnet import Tailnet
    from push import Pebble, PushService
    short_trial(v, 60)
    a, b = v.disk("a"), v.disk("b"); make(v, [a, b], ["sda", "sdb"]); v.post("user", name="bob", password=U); v.post("user/vpn", name="ann", enabled=True)
    refuses("the phone app can't be turned on before VPN", v.post, "vpn/https", enabled=True)
    net, ca, push = Tailnet(v.work + "/net"), Pebble(v.work + "/ca"), PushService()
    st = lambda: quiet(lambda: v.get("status")["app"]["https"]) or {"state": ""}
    def req(path, body=None, ck="", web=None, tls=True):
        c = http.client.HTTPSConnection("127.0.0.1", web, timeout=30, context=ctx) if tls else http.client.HTTPConnection("127.0.0.1", web, timeout=30)
        if tls: c._context.check_hostname = False; c.sock = ctx.wrap_socket(socket.create_connection(("127.0.0.1", web), 30), server_hostname=name)  # checks the certificate against the real name even through a forwarded port
        c.request("GET" if body is None else "POST", path, None if body is None else json.dumps(body), {"Host": name, "Content-Type": "application/json", "Cookie": ck})
        r = c.getresponse(); d = r.read(); c.close(); return r.status, d.decode(errors="replace"), r.headers
    try:
        v.post("vpn", enabled=True, server=net.url); s = until(lambda: (x := v.get("status")["vpn"]) and x.get("url") and x, "link"); net.approve(s["url"])
        s = until(lambda: (x := v.get("status")["vpn"]) and x["state"] == "on" and x, "VPN"); name = s["name"]; ip = s["ip"]
        v.post("vpn/https", enabled=True); until(lambda: st()["state"] == "enable", "steps to turn on HTTPS"); ok(True, "for an account without certificates the web page shows the remaining steps")
        new = v.get("status")["version"] + "-app"; v.upload(bundle("app")); switch(v); settled(v, new)
        x = until(lambda: (x := st()) and x["state"] in ("on", "error") and x, "certificate", 90); ok(x["state"] == "on" and x["url"] == "https://" + name, f"got a certificate for {name} over ACME {x.get('detail', '')}")
        ctx = ssl.create_default_context(cafile=ca.root); w443, w80 = net.forward(ip, 443), net.forward(ip, 80)
        def tls_ok():
            with socket.create_connection(("127.0.0.1", w443), 20) as c, ctx.wrap_socket(c, server_hostname=name) as t: return t.version()
        t = time.time(); until(lambda: all(quiet(lambda: net.dial(ip, x).close() or 1) for x in (443, 80) * 3), "the VPN path is steady", 60)  # just booted: Tailscale switches paths for a moment and every port drops at once
        print(f"  the VPN path is steady within {time.time() - t:.0f} seconds"); ok(tls_ok(), "HTTPS opens over VPN and the certificate matches the name")
        r = req("/", web=w80, tls=False); ok(r[0] == 302 and r[2]["Location"] == f"https://{name}/", "opening the same name with HTTP leads to HTTPS")
        v.monitor(f"hostfwd_add tcp:127.0.0.1:{(p := __import__('vm').free_port())}-:443")
        def lan():
            with socket.create_connection(("127.0.0.1", p), 4) as c, ctx.wrap_socket(c, server_hostname=name): return True
        ok(not quiet(lan), "the HTTPS port is closed from the LAN")
        login = lambda n, w=w443: (r := req("/api/files/login", dict(name=n, password=U), web=w))[0] == 200 and r[2]["Set-Cookie"].split(";")[0]
        ann = login("Ann"); ok(ann and ann.startswith("__Host-u=") and not login("bob"), "only users with VPN access can sign in to the app")
        f, h = blob(v.work, 20); d = open(f, "rb").read(); c = ctx.wrap_socket(socket.create_connection(("127.0.0.1", w443), 60), server_hostname=name)
        c.sendall(f"POST /api/files/put?share=docs&path=&name=app.bin HTTP/1.1\r\nHost: {name}\r\nCookie: {ann}\r\nContent-Type: application/octet-stream\r\nContent-Length: {len(d)}\r\n\r\n".encode() + d); r = c.recv(4096); c.close()
        ok(b" 200 " in r.split(b"\r\n")[0] and fetch(v, "docs", "app.bin") == h, "20 MB uploaded over HTTPS and VPN is the same")
        p1, p2 = push.phone("p1"), push.phone("p2")
        ok(req("/api/app/subscribe", dict(sub=p1.sub()), web=w443)[0] == 401 and req("/api/app/subscribe", dict(sub=dict(p1.sub(), endpoint="https://10.0.2.2/x")), ann, w443)[0] == 400, "registering for notifications needs a sign-in and only accepts real services")
        for p_ in (p1, p2): r = req("/api/app/subscribe", dict(sub=p_.sub(), label=p_.name), ann, w443); ok(r[0] == 200 and len(p_.got) == 1, f"registered {p_.name} and got a confirmation message at once {r[1][:200]} {push.errors}")
        dv = v.get("status")["app"]["devices"]; ok([x["label"] for x in dv] == ["p1", "p2"], "the admin page shows the devices that get notifications")
        ui(v, name, w443, ca.root, p1)
        time.sleep(5); print(f"  memory with VPN, HTTPS and notifications on {v.get('status')['mem_used'] / 1e6:.0f} MB")
        n = ca.issued(); v.post("power", action="off"); v.wait_off(); p2.status = 503
        v.start([b]); v.post("login", password=PW)
        until(lambda: any("A storage disk is missing" in g["title"] for g in p1.got), "notification about the missing disk", 150); g = p1.got[-1]
        ok(g["urgent"] and g["urgency"] == "high", "a missing disk notifies the app by itself as urgent, even when another device can't be reached")
        p2.status = 201; until(lambda: any("A storage disk is missing" in g["title"] for g in p2.got), "sending again", 90); time.sleep(65)
        ok([sum("A storage disk is missing" in g["title"] for g in p.got) for p in (p1, p2)] == [1, 1], "the device that couldn't be reached gets it later, and nobody gets it twice")
        until(lambda: st()["state"] == "on", "HTTPS after the reboot", 90); until(lambda: quiet(tls_ok), "HTTPS over VPN", 60)
        ok(ca.issued() == n == 1, "uses the same certificate after a reboot, no new one"); r = req("/api/files/me", ck=ann, web=w443); ok(r[0] == 200, "the app is still signed in after the NAS reboots")
        r = req("/api/app/alerts", ck=ann, web=w443); j = json.loads(r[1]); ok(any("A storage disk is missing" in x["title"] for x in j["active"]) and any("A storage disk is missing" in x["title"] for x in j["history"]), "the bell in the app shows open matters and the history")
        ids = {d["label"]: d["id"] for d in v.get("status")["app"]["devices"]}; v.post("app/remove", name=ids["p2"]); k = len(p1.got)
        v.post("user", name="ann", password="new-pass-1"); until(lambda: len(p1.got) > k, "goodbye message", 90)
        ok("Please sign in again" in p1.got[-1]["title"] and req("/api/files/me", ck=ann, web=w443)[0] == 401 and not v.get("status")["app"]["devices"], "a new password signs the app out, stops notifications and says why")
        v.post("vpn/https", enabled=False); ok(st()["state"] == "off", "the phone app can be turned off"); time.sleep(4); ok(not quiet(tls_ok) and req("/", web=w80, tls=False)[0] == 200, "after turning it off HTTP works again")
        ok(not push.errors, f"every message can be decrypted and has a valid signature {push.errors}")
    finally: push.close(); ca.close(); net.close()

def ui(v, name, port, root, phone):
    """a real browser in phone size trusts the certificate through an installed CA, checking isn't turned off"""
    home = v.work + "/home"; db = home + "/.pki/nssdb"; os.makedirs(db)
    subprocess.run(["certutil", "-d", "sql:" + db, "-N", "--empty-password"], check=True); subprocess.run(["certutil", "-d", "sql:" + db, "-A", "-t", "C,,", "-n", "test", "-i", root], check=True)
    r = subprocess.run(["node", os.path.join(ROOT, "test/app_ui.js")], input=json.dumps(dict(name=name, port=port, home=home, user="ann", password=U, sub=phone.sub(), push=phone.got[0]["raw"], shots=os.environ.get("SHOTS", v.work), admin=f"http://127.0.0.1:{v.web}/admin", adminpw=PW)), capture_output=True, text=True, timeout=150)
    for l in r.stdout.splitlines(): print("  [browser]", l, flush=True)
    ok(r.returncode == 0, "the app in the browser " + r.stderr[-800:])

ALL = dict(twosys=twosys, isosata=isosata, isonvme=isonvme, isovirtio=isovirtio, raid=raid, raidbad=raidbad, raidfull=raidfull, raidui=raidui, app=app, files=files, isocd=isocd, isocdefi=isocdefi, isousb=isousb, isousbefi=isousbefi, shipped=shipped, shipped5=shipped5, shipped6=shipped6, shipped7=shipped7, shipped8=shipped8, shipped9=shipped9, shipped10=shipped10, shipped11=shipped11, shipped12=shipped12, shipped13=shipped13, shipped14=shipped14, shipped15=shipped15, shipped16=shipped16, shipped17=shipped17, shipped18=shipped18, access2=access2, filesui=filesui, usbio=usbio, upgrade=upgrade, update=update, updatebad=updatebad, static=static, space=space, restore=restore, care=care, vpn=vpn, access=access, rot=rot, degraded=degraded, uefi=uefi, lowmem=lowmem)
import net6, wifi, plugins, term, hosted, perms, docker, funnel, extra, lang, look
ALL.update(plugins.suites(ok, refuses, make, put, fetch, blob, until, smb_ready, PW, U))
ALL.update(term.suites(ok, refuses, make, put, fetch, blob, until, PW, U))
ALL.update(wifi.suites(ok, refuses, make, put, fetch, blob, until, smb_ready, PW, U))
ALL.update(extra.suites(ok, refuses, make, put, fetch, blob, until, smb_ready, bundle, switch, settled, short_trial, PW, U))
ALL.update(docker.suites(ok, refuses, make, put, fetch, blob, until, smb_ready, PW, U))
ALL.update(net6.suites(ok, refuses, make, put, fetch, blob, until, smb_ready, PW, U))
ALL.update(funnel.suites(ok, refuses, make, blob, until, smb_ready, bundle, switch, settled, short_trial, PW, U))
ALL.update(lang.suites(ok, make, put, until, smb_ready, Ntfy, PW, U))
ALL.update(look.suites(ok, refuses, make, put, until, smb_ready, Ntfy, PW, U))
ALL.update(hosted.suites(ok, refuses, make, put, fetch, blob, until, PW, U, admin_ui))
if len(sys.argv) == 2:
    with tempfile.TemporaryDirectory(prefix="tinynas-") as w:
        rel = getattr(ALL[sys.argv[1]], "release", None); v = hosted.Linux(w, rel) if rel else VM(w)  # a real Ubuntu, or TinyNAS OS
        try: ALL[sys.argv[1]](v)
        except BaseException:
            print("--- the NAS screen ---\n" + open(v.log, errors="replace").read()[-1500:], flush=True); raise
        finally: v.kill()
else:
    todo = sys.argv[1:] or list(ALL); run = []; bad = []
    while todo or run:  # at most 3 machines at once
        while todo and len(run) < 3:
            n = todo.pop(0); run.append((n, subprocess.Popen([sys.executable, __file__, n]), time.time()))
        for r in run[:]:
            if r[1].poll() is not None:
                run.remove(r); print(f"{'passed' if r[1].returncode == 0 else 'failed'}: {r[0]} ({time.time() - r[2]:.0f} seconds)", flush=True)
                if r[1].returncode: bad.append(r[0])
        time.sleep(.3)
    sys.exit(bool(bad))
