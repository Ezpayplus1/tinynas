"""Plugin suites in a VM: plug (installing, permissions, web, WebDAV), plugbackup (real backups), pluglan (DLNA and Syncthing on a simulated LAN)"""
import base64, contextlib, fcntl, glob, gzip, http.client, io, json, os, re, shutil, socket, subprocess, tarfile, time, urllib.parse, urllib.request, urllib.error
from vm import ROOT, OUT, free_port
from term import loud, unmounts

@contextlib.contextmanager
def lan(v, net):
    """a simulated LAN (tap + DHCP) where the NAS has its own IP and real ports. Must run as root"""
    lock = open(os.path.join(OUT, "lan.lock"), "w"); fcntl.flock(lock, fcntl.LOCK_EX)  # two dnsmasq can't take the DHCP port at the same time
    tap, sh = f"tnas{net}", lambda c, check=True: subprocess.run(c, shell=True, check=check, capture_output=True)
    sh(f"ip link del {tap}", False); sh(f"ip tuntap add {tap} mode tap && ip addr add 192.168.{net}.1/24 dev {tap} && ip link set {tap} up")
    procs = [subprocess.Popen(["dnsmasq", "-k", "-C", "/dev/null", "-p", "0", "-i", tap, "--bind-interfaces", f"--dhcp-range=192.168.{net}.10,192.168.{net}.10,1h", f"--dhcp-leasefile={v.work}/leases"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)]
    v.tap(tap, f"192.168.{net}.10")
    try: yield procs
    finally:
        for p in procs: p.kill()
        v.kill(); sh(f"ip link del {tap}", False); lock.close()

def tnp(name): return open(f"{OUT}/plugins/{name}-{json.load(open(f'{ROOT}/plugins/{name}/plugin.json'))['version']}.tnp", "rb").read()  # the build folder can hold older versions too
def probe(**change):
    b = os.path.join(OUT, "probe")
    subprocess.run(["go", "build", "-trimpath", "-o", b, "."], cwd=os.path.join(ROOT, "test/probe"), env=dict(os.environ, CGO_ENABLED="0"), check=True)
    m = dict(api=1, id="probe", name="evil plugin", version="1.0", arch="amd64", description="", license="", exec=["bin/probe"], memory_mb=64, shares="ro", web=dict(port=9000, auth="admin"))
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
        return until(lambda: (p := view(v, id))["state"] == "running" and p, f"{id} running", 40)
    def used(v): return v.get("status")["mem_used"] / 1e6

    def plug(v):
        v.fwd = [8080, 8081, 9000, 9001]; a = v.disk("a", 1500); make(v, [a], ["sda"]); base = used(v)
        v.post("user", name="bob", password=U + "b"); v.post("share", name="เว็บ", users=[]); v.post("share", name="ลับ", users=["bob"]); smb_ready(v)
        ok(v.get("status")["plugins"] == [], "no plugins at the start")
        good = tnp("web")
        refuses("a file that isn't a plugin", install, v, b"hello" * 100); refuses("a file with its end missing", install, v, good[:-5000])
        ck, v.cookie = v.cookie, ""; refuses("someone not signed in can't install", install, v, good); v.cookie = ck
        ok(install(v, good) == "web" and install(v, tnp("webdav")) == "webdav", "two plugins installed")
        ok(view(v, "webdav")["settings"] == [], "a plugin without settings sends an empty list, not null")
        ok(view(v, "web")["state"] == "off" and not quiet(http_, v, 8080, timeout=3), "after installing it doesn't run and opens no port")
        refuses("turning it on without choosing a share", v.post, "plugin/save", name="web", enabled=True, shares=[], settings={}); refuses("turning it on with a share that doesn't exist", v.post, "plugin/save", name="web", enabled=True, settings=dict(site="ไม่มี"))

        # --- web
        enable(v, "web", site="เว็บ"); until(lambda: quiet(http_, v, 8080, timeout=5), "port 8080")
        ok("The website is ready" in until(lambda: (r := http_(v, 8080))[0] == 200 and r[1].decode(), "first page"), "an empty website tells how to start")
        p = os.path.join(v.work, "index.html"); open(p, "w").write("<h1>hi</h1>"); put(v, "เว็บ", f"put {p} index.html")
        r = http_(v, 8080); ok(r[1] == b"<h1>hi</h1>" and "text/html" in r[2]["Content-Type"], "a file copied over SMB changes the website at once")
        ok(http_(v, 8080, "/../../etc/passwd")[0] == 404 and http_(v, 8080, "/", "PUT", b"x")[0] == 405, "can't leave the share or write")
        ok(http_(v, 8080, Host="evil.example")[0] == 403, "DNS rebinding is stopped on plugin ports too")

        # --- WebDAV
        enable(v, "webdav", ["docs", "ลับ"]); ann, bob = ("ann", U), ("bob", U + "b"); until(lambda: http_(v, 8081)[0] == 401, "WebDAV answers")
        ok(http_(v, 8081, user=("ann", "wrong-password"))[0] == 401 and http_(v, 8081, user=("x", "y"))[0] == 401, "a wrong password doesn't get in")
        ls = lambda u: urllib.parse.unquote(http_(v, 8081, "/", "PROPFIND", user=u, Depth="1")[1].decode())
        ok("/docs/" in ls(ann) and "/ลับ/" not in ls(ann) and "/ลับ/" in ls(bob) and "/เว็บ/" not in ls(bob), "everyone only sees shares they may use and the plugin was given")
        f, h = blob(v.work, 40); t = time.time()
        with open(f, "rb") as fh: ok(http_(v, 8081, "/docs/รูป.bin", "PUT", fh, ann, timeout=180, **{"Content-Length": str(os.path.getsize(f)), "X-OC-Mtime": "1700000000"})[0] == 201, f"40 MB uploaded over WebDAV ({time.time() - t:.0f} seconds)")
        ok(fetch(v, "docs", "รูป.bin") == h, "SMB shows the same file"); v.smbc("docs", "ann", U, "rename รูป.bin b.bin")
        ok(v.smbc("docs", "ann", U, "allinfo b.bin")[1].count("2023") >= 1, "the photo keeps its date, and SMB can change files made by WebDAV")
        ok(http_(v, 8081, "/ลับ/x", "PUT", b"x", ann)[0] in (403, 404, 409) and v.smbc("ลับ", "bob", U + "b", "ls x")[0] != 0 and http_(v, 8081, "/ลับ/x", "PUT", b"x", bob)[0] == 201, "write access is the same as over SMB")
        v.post("share", name="ลับ", users=["bob"], readers=["ann"]); ok("/ลับ/" in ls(ann) and http_(v, 8081, "/ลับ/x", user=ann)[:2] == (200, b"x"), "someone who can only view sees the share and opens files over WebDAV")
        dst = f"http://127.0.0.1:{v.ports[8081]}/" + urllib.parse.quote("ลับ/y"); no = [http_(v, 8081, "/ลับ/x", "PUT", b"y", ann)[0], http_(v, 8081, "/ลับ/y", "PUT", b"y", ann)[0], http_(v, 8081, "/ลับ/x", "DELETE", user=ann)[0], http_(v, 8081, "/ลับ/d", "MKCOL", user=ann)[0], http_(v, 8081, "/docs/b.bin", "COPY", user=ann, Destination=dst)[0], http_(v, 8081, "/docs/b.bin", "MOVE", user=ann, Destination=dst)[0], http_(v, 8081, "/ลับ/x", "LOCK", user=ann)[0]]
        ok(no == [403] * 7 and http_(v, 8081, "/ลับ/x", user=bob)[1] == b"x" and http_(v, 8081, "/ลับ/x", "PUT", b"x", bob)[0] in (201, 204), f"but can't change anything in any way {no}"); v.post("share", name="ลับ", users=["bob"])
        if shutil.which("litmus"):
            r = subprocess.run(["litmus", "-k", f"http://127.0.0.1:{v.ports[8081]}/docs/", *ann], capture_output=True, text=True, timeout=300, cwd=v.work)
            fails = re.findall(r"^ *\d+\. (\S+?)\.+ (FAIL.*)", r.stdout, re.M); open(os.path.join(ROOT, ".cache/out/litmus.txt"), "w").write(r.stdout)
            known = {"propfind_invalid2", "fail_complex_cond_put", "lock_shared", "owner_modify", "propset", "propget", "propmove", "propdeletes", "propreplace", "propnullns", "prophighunicode", "propvalnspace", "propremoveset", "propsetremove", "propwformed", "propextended", "propcopy", "propmanyns", "propcopy_coll"}
            real = [x for x in fails if x[0] not in known]
            ok(not real, f"the standard WebDAV tests (litmus) pass, except for limits of the library and storing extra properties {len(fails)} items" + str(real or ""))
        v.post("user", name="ann", password=U + "2"); ok(http_(v, 8081, user=ann)[0] == 401 and http_(v, 8081, "/docs/b.bin", "HEAD", user=("ann", U + "2"))[0] == 200, "after a password change the old one stops working for WebDAV at once")
        v.post("user", name="ann", password=U); smb_ready(v); ok(True, f"memory {base:.0f} MB before plugins, {used(v):.0f} MB with web and WebDAV on")

        # --- the box
        put(v, "docs", f"put {p} hello.txt"); install(v, probe()); enable(v, "probe", ["docs"]); c = v.cookie
        ok(until(lambda: (r := http_(v, 9000))[0] == 401 and r[1].decode(), "page of the evil plugin").count("/admin") == 1, "a plugin's admin page needs a sign-in")
        g = json.loads(until(lambda: (r := http_(v, 9000, cookie=c, timeout=30))[0] == 200 and r[1], "results of breaking out")); print(json.dumps(g, ensure_ascii=False)[:1500], flush=True)
        ok(g["broke"] is None, f"no way to break out worked {g['broke'] or ''}")
        ok(g["uid"] == 1000 and "CapEff:0000000000000000" in g["caps"] and "CapBnd:0000000000000000" in g["caps"] and "NoNewPrivs:1" in g["caps"], "has no root rights and can't get them")
        ok(g["shares"] == "docs" and g["doc"] == "<h1>hi</h1>" and g["ifaces"] == "lo", "only sees the share it was given, read-only, and has no network"); ok(len(g["pids"]) <= 2, f"only sees its own processes {g['pids']}")
        ok(http_(v, 9000, "/", "POST", b"", cookie=c, Origin=f"http://127.0.0.1:{v.ports[8080]}")[0] == 403, "a page from another port can't act as the admin")
        n = int(http_(v, 9000, "/fork", cookie=c, timeout=90)[1]); ok(n < 512, f"the number of processes is limited ({n})")
        quiet(http_, v, 9000, "/bomb", cookie=c, timeout=60); s = until(lambda: (p := view(v, "probe"))["state"] == "error" and p, "killed because of memory", 40)
        ok("Used more than 64 MB" in s["detail"], "only the one using too much memory is stopped: " + s["detail"]); ok(fetch(v, "docs", "b.bin") == h and http_(v, 8080)[0] == 200, "SMB and other plugins aren't disturbed")
        until(lambda: view(v, "probe")["state"] == "running" and (r := quiet(http_, v, 9000, cookie=c, timeout=20)) and r[0] == 200, "comes back by itself", 60)
        http_(v, 9000, "/link", cookie=c); ok(http_(v, 9000, cookie=c)[0] == 502 and "root" not in json.dumps(view(v, "probe")), "the socket can't be replaced by a link to trick the system")

        # --- an update that asks for more, and port clashes
        refuses("port clash with another plugin", install, v, probe(id="other", web=dict(port=8080, auth="none"))); refuses("a port of the system", install, v, probe(id="other", network=True, ports=[dict(port=41641, proto="udp")]))
        install(v, probe(version="1.1")); s = until(lambda: (p := view(v, "probe"))["state"] == "running" and p, "the new version goes on", 30); ok(s["version"] == "1.1" and s["granted"] == ["docs"], "after the update it goes on with the old settings")
        install(v, probe(version="1.2", shares="rw", network=True)); s = view(v, "probe"); ok(not s["enabled"] and s["new_perms"] and s["state"] == "off", "a version that asks for more stays off until the admin confirms")
        enable(v, "probe", ["docs"]); g = json.loads(until(lambda: (r := http_(v, 9000, cookie=c, timeout=30))[0] == 200 and r[1], "the version with a network"))
        ok("write /shares/docs/x" in g["broke"] and "eth0" in g["ifaces"] and not [x for x in g["broke"] if not x.startswith(("connect", "write /shares/docs"))], f"after confirming it only gets what it asked for {g['broke']}")
        install(v, probe(id="plain", shares="", web=None)); ok(not view(v, "plain")["new_perms"], "a plugin never turned on doesn't say it needs more"); v.post("plugin/save", name="plain", enabled=True, shares=[], settings={}); ok(view(v, "plain")["enabled"], "a plugin that asks for nothing is on")
        install(v, probe(id="plain", shares="", web=None, network=True, version="1.1")); s = view(v, "plain"); ok(not s["enabled"] and s["new_perms"], "when its new version asks for something it is off and the page says why"); v.post("plugin/remove", name="plain")
        v.post("plugin/remove", name="probe"); ok(view(v, "probe") is None and not quiet(http_, v, 9000, timeout=3), "the port closes after deleting it")

        # --- a missing share, reboot, restore points
        v.post("share/delete", name="เว็บ"); s = view(v, "web"); ok(s["state"] == "waiting" and "เว็บ" in s["detail"] and not quiet(http_, v, 8080, timeout=3), "the share is gone, the plugin stops and says why: " + s["detail"])
        v.post("share", name="เว็บ", users=[]); until(lambda: view(v, "web")["state"] == "running", "the share is back", 20); ok(True, "the share is back and it goes on by itself")
        v.post("snapshot/create"); sn = v.get("snapshots")[0]["id"]; refuses("plugin data through a restore point", v.get, "snapshots/browse?" + urllib.parse.urlencode(dict(snap=sn, share=".plugins", path="")))
        loud(v, PW); t = time.time(); v.post("power", action="off"); v.wait_off(); ok(unmounts(v) == 1, f"the disks are unmounted and it shuts down cleanly in {time.time() - t:.0f} seconds even with plugins running")
        v.start([a]); v.post("login", password=PW); v.wait_pool("ok"); until(lambda: view(v, "webdav")["state"] == "running" and view(v, "web")["state"] == "running", "after booting", 40)
        ok(http_(v, 8080)[1] == b"<h1>hi</h1>" and http_(v, 8081, "/docs/b.bin", "HEAD", user=ann)[2]["Content-Length"] == str(40 << 20), "after a reboot the plugins come back by themselves")

    def plugbackup(v):
        v.fwd = [8082]; a = v.disk("a", 1500); make(v, [a], ["sda"]); v.post("share", name="restore", users=[]); smb_ready(v); f, h = blob(v.work, 30); put(v, "docs", f"put {f} big.bin")
        port = free_port(); store = os.path.join(v.work, "vault"); os.mkdir(store)
        srv = lambda: subprocess.Popen([os.environ.get("REST_SERVER", os.path.join(CACHE, "hs/rest-server")), "--path", store, "--listen", f"127.0.0.1:{port}", "--no-auth"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        rs = srv()
        try:
            install(v, tnp("backup")); s = view(v, "backup"); ok(s["values"]["kind"] == "s3" and s["values"]["daily"] == "7", "the default values are there")
            conf = dict(kind="rest", url=f"http://10.0.2.2:{port}/nas", user="", secret="", password="vault-password", at="00:00", daily="7", weekly="4", monthly="12", restore="restore")
            refuses("no encryption password", v.post, "plugin/save", name="backup", enabled=True, shares=["docs"], settings=dict(conf, password=""))
            enable(v, "backup", ["docs"], **conf); s = view(v, "backup"); ok("vault-password" not in json.dumps(v.get("status")) and "password" in s["secrets"], "passwords are never sent back")
            def api(path, body=None):
                c, d, _ = http_(v, 8082, "/api/" + path, "POST" if body is not None else "GET", json.dumps(body).encode() if body is not None else None, cookie=v.cookie, timeout=120, **{"Content-Type": "application/json"})
                if c != 200: raise ValueError(d.decode())
                return json.loads(d)
            until(lambda: quiet(api, "state"), "the backup page"); ok(http_(v, 8082, "/api/state")[0] == 401, "only the admin can open the backup page")
            t = time.time(); s = until(lambda: (x := api("state"))["last_ok"] and not x["job"] and x, "the first backup by itself", 200); ok(s["history"][0]["ok"], f"the first backup runs by itself once it is on ({time.time() - t:.0f} seconds): {s['history'][0]['text']}")
            raw = b"".join(open(x, "rb").read() for x in glob.glob(store + "/nas/data/*/*")); ok(len(raw) > 30e6 and open(f, "rb").read(4096) not in raw, "the data at the destination is encrypted")
            peak = used(v); v.smbc("docs", "ann", U, "del big.bin"); p = os.path.join(v.work, "n"); open(p, "w").write("note"); put(v, "docs", f"put {p} note.txt")
            api("backup", {}); refuses("clicking twice", api, "backup", {}); s = until(lambda: (x := api("state")) and not x["job"] and len(x["history"]) == 2 and x, "second backup", 120); ok(s["history"][0]["ok"] and s["history"][0]["seconds"] < 60, "the second one only sends what changed: " + s["history"][0]["text"])
            snaps = api("snapshots"); ok(len(snaps) == 2, "the destination has two backups")
            q = lambda i, path: api("ls?" + urllib.parse.urlencode(dict(snap=snaps[i]["id"], path=path)))["entries"]
            ok([e["name"] for e in q(0, "/shares/docs")] == ["big.bin"] and [e["name"] for e in q(1, "/shares/docs")] == ["note.txt"], "the files in each backup can be browsed"); refuses("looking outside the share", q, 0, "/data")
            api("restore", dict(snap=snaps[0]["id"], path="/shares/docs/big.bin", dir=False)); s = until(lambda: (x := api("state")) and not x["job"] and x["history"][0]["kind"] == "restore" and x, "restore", 90)
            ok(s["history"][0]["ok"], s["history"][0]["text"]); d = re.search("“(.+?)”", s["history"][0]["text"])[1]; ok(fetch(v, "restore", d + "/big.bin") == h, "a deleted file comes back byte for byte and opens over SMB")
            rs.kill(); rs.wait(); api("backup", {}); s = until(lambda: (x := api("state")) and not x["job"] and x["error"] and x, "destination down", 240) if os.environ.get("SLOW") else None
            if not s: v.post("plugin/save", name="backup", enabled=False, shares=["docs"], settings={})
            v.post("plugin/save", name="backup", enabled=False, shares=["docs"], settings={}); rs = srv(); time.sleep(1)
            enable(v, "backup", ["docs"], **dict(conf, password="another-password")); until(lambda: quiet(api, "state"), "the backup page"); time.sleep(1); quiet(api, "backup", {})
            s = until(lambda: (x := api("state")) and not x["job"] and x["error"] and x, "wrong password", 120); ok("The encryption password doesn't match" in s["error"] and view(v, "backup")["report"]["level"] == "warn", "a different password is reported clearly, and no new storage is made: " + s["error"])
            v.post("plugin/save", name="backup", enabled=True, shares=["docs"], settings={}); ok(view(v, "backup")["secrets"] == ["password"], "an empty password field keeps the old one"); ok(True, f"memory after the first backup {peak:.0f} MB")
        finally: rs.kill()

    def pluglan(v):
        """The NAS is on a simulated LAN (tap + DHCP), because DLNA and Syncthing find each other with multicast/broadcast. Must run as root"""
        with lan(v, 77) as procs:
            a = v.disk("a", 1500); make(v, [a], ["sda"]); v.post("share", name="ซิงก์", users=[]); smb_ready(v); f, h = blob(v.work, 3, "หนัง.mp4"); put(v, "docs", f'put "{f}" "หนัง.mp4"')
            install(v, tnp("media")); install(v, tnp("sync")); base = used(v); enable(v, "media", ["docs"], name="ทีวีบ้านเรา")
            s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.setsockopt(socket.IPPROTO_IP, socket.IP_MULTICAST_IF, socket.inet_aton("192.168.77.1")); s.settimeout(3)
            def search():
                s.sendto(b'M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: "ssdp:discover"\r\nMX: 1\r\nST: urn:schemas-upnp-org:device:MediaServer:1\r\n\r\n', ("239.255.255.250", 1900))
                try: d, who = s.recvfrom(4096); return who[0] == v.addr and re.search(rb"(?i)location: (\S+)", d)[1].decode()
                except socket.timeout: return None
            loc = until(search, "the TV search finds it", 60); ok(loc.startswith("http://192.168.77.10:1338/"), "a TV on the LAN finds the NAS " + loc)
            ok("ทีวีบ้านเรา" in urllib.request.urlopen(loc, timeout=10).read().decode(), "shows the name that was set")
            def browse(oid):
                b = f'<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/"><s:Body><u:Browse xmlns:u="urn:schemas-upnp-org:service:ContentDirectory:1"><ObjectID>{oid}</ObjectID><BrowseFlag>BrowseDirectChildren</BrowseFlag><Filter>*</Filter><StartingIndex>0</StartingIndex><RequestedCount>0</RequestedCount><SortCriteria></SortCriteria></u:Browse></s:Body></s:Envelope>'
                r = urllib.request.Request("http://192.168.77.10:1338/ctl", b.encode(), {"SOAPACTION": '"urn:schemas-upnp-org:service:ContentDirectory:1#Browse"', "Content-Type": "text/xml"})
                import html; return html.unescape(html.unescape(urllib.request.urlopen(r, timeout=20).read().decode()))
            top = browse("0"); d = re.search(r'container id="([^"]+)"[^>]*>.*?docs', top)[1]; m = browse(d); u = re.search(r"<res[^>]*>(http://[^<]+/res[^<]*)</res>", m)[1].replace("&amp;", "&")
            import hashlib; ok(hashlib.sha256(urllib.request.urlopen(u, timeout=60).read()).hexdigest() == h if len(h) == 64 else urllib.request.urlopen(u, timeout=60).status == 200, "the TV can go through folders and open a film with a Thai name, byte for byte")
            r = urllib.request.Request(u, headers={"Range": "bytes=1000-1999"}); ok(len(urllib.request.urlopen(r, timeout=20).read()) == 1000, "films can be skipped through (only a part is requested)")

            # --- Syncthing: pairs with a real Syncthing on another machine on the LAN
            enable(v, "sync", ["ซิงก์"], private="true"); v.ports[8384] = 8384
            until(lambda: (r := quiet(http_, v, 8384, cookie=v.cookie)) and r[0] == 200, "Syncthing page", 90); ok(http_(v, 8384)[0] == 401, "only the admin can open the Syncthing page")
            pg = http_(v, 8384, cookie=v.cookie); csrf = [c.split(";")[0] for c in pg[2].get_all("Set-Cookie") or [] if "CSRF" in c][0]; k, tok = csrf.split("=", 1)
            def st(path, body=None, method=None):
                r = http_(v, 8384, "/rest/" + path, method or ("POST" if body is not None else "GET"), json.dumps(body).encode() if body is not None else None, cookie=v.cookie + "; " + csrf, **{"X-" + k: tok, "Content-Type": "application/json"})
                if r[0] != 200: raise ValueError(f"{r[0]} {r[1][:200]}")
                return json.loads(r[1]) if r[1].strip() else None
            nas = st("system/status")["myID"]; o = st("config/options"); ok(not o["globalAnnounceEnabled"] and not o["relaysEnabled"] and o["urAccepted"] == -1 and not o["crashReportingEnabled"], "in private mode it doesn't contact outside servers")
            hm, sb, gp = os.path.join(v.work, "st"), os.path.join(OUT, "plugins/sync/bin/syncthing"), free_port(); os.makedirs(v.work + "/pc"); subprocess.run([sb, "generate", "--home", hm, "--no-port-probing"], check=True, capture_output=True)
            x = open(hm + "/config.xml").read(); key = re.search("<apikey>(.*?)</apikey>", x)[1]; x = re.sub("<(globalAnnounceEnabled|relaysEnabled|natEnabled)>true", r"<\1>false", x); open(hm + "/config.xml", "w").write(x)
            procs.append(subprocess.Popen([sb, "serve", "--home", hm, "--no-browser", "--no-upgrade", f"--gui-address=127.0.0.1:{gp}"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL))
            def pc(path, body=None, method=None):
                r = urllib.request.Request(f"http://127.0.0.1:{gp}/rest/{path}", json.dumps(body).encode() if body is not None else None, {"X-API-Key": key}, method=method)
                with urllib.request.urlopen(r, timeout=20) as z: d = z.read(); return json.loads(d) if d.strip() else None
            me = until(lambda: (q := quiet(pc, "system/status")) and q["myID"], "Syncthing on the computer", 60)
            pc("config/devices/" + nas, dict(deviceID=nas, name="nas", addresses=["dynamic"]), "PUT"); st("config/devices/" + me, dict(deviceID=me, name="pc", addresses=["dynamic"]), "PUT")
            fold = lambda p: dict(id="f1", label="f", path=p, type="sendreceive", devices=[dict(deviceID=nas), dict(deviceID=me)], fsWatcherEnabled=True, fsWatcherDelayS=1, rescanIntervalS=20)
            st("config/folders/f1", fold("/shares/ซิงก์"), "PUT"); pc("config/folders/f1", fold(v.work + "/pc"), "PUT")
            open(v.work + "/pc/จากคอม.txt", "w").write("hello from pc"); out = v.work + "/got"
            def got(): v.smbc("ซิงก์", "ann", U, f'get "จากคอม.txt" {out}'); return os.path.exists(out) and open(out).read() == "hello from pc"
            until(got, "the computer's file reaches the NAS", 150); ok(True, "they find each other on the LAN, and the computer's file reaches the NAS")
            put(v, "ซิงก์", f'put {out} "จาก NAS.txt"'); until(lambda: os.path.exists(v.work + "/pc/จาก NAS.txt"), "the NAS file reaches the computer", 90); ok(True, "a file copied over SMB reaches the computer")
            ok(True, f"memory {base:.0f} MB → {used(v):.0f} MB with DLNA on and Syncthing syncing")
            v.post("share/delete", name="ซิงก์"); ok(view(v, "sync")["state"] == "waiting", "after removing the share Syncthing stops"); time.sleep(5); ok(os.path.exists(v.work + "/pc/จากคอม.txt"), "files on the computer aren't deleted along with it")
            # a port that wasn't declared must be closed, even if a plugin with a network opens it itself
            for port in (22000, 8384):
                try: socket.create_connection((v.addr, port), 3).close(); shut = False
                except OSError: shut = True
                ok(shut, f"port {port} closed when the plugin stops")

    def plugui(v):
        """The admin does everything through the web page with a real browser"""
        with lan(v, 78) as procs:
            port = free_port(); vault = f"http://192.168.78.1:{port}/nas/"; os.makedirs(v.work + "/vault")
            procs.append(subprocess.Popen([os.environ.get("REST_SERVER", os.path.join(CACHE, "hs/rest-server")), "--path", v.work + "/vault", "--listen", f"192.168.78.1:{port}", "--no-auth"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL))
            a = v.disk("a", 1500); make(v, [a], ["sda"]); v.post("share", name="เว็บ", users=[]); smb_ready(v)
            shots = os.path.join(CACHE, "out/shots"); shutil.rmtree(shots, ignore_errors=True); os.makedirs(shots)
            r = subprocess.run(["node", os.path.join(ROOT, "test/plugins_ui.js"), f"http://{v.addr}", PW, os.path.join(OUT, "plugins"), shots, vault], timeout=240, capture_output=True, text=True)
            print(r.stdout, flush=True); ok(r.returncode == 0, "installing, settings, on, off and deleting a plugin all work in the web page " + r.stderr[-1500:])
    return dict(plug=plug, plugbackup=plugbackup, pluglan=pluglan, plugui=plugui)
