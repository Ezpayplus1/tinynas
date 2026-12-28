"""Public website through Funnel: a fake relay that forwards to the NAS PeerAPI over VPN with the same headers as the real one, and the test suite"""
import hashlib, http.client, json, os, socket, ssl, subprocess, sys, threading, time, urllib.parse
from vm import ROOT
from tailnet import BIN, Tailnet

PORT = 14443  # same as funnelTest in the test build
OUT = os.path.join(ROOT, ".cache/out")

class Funnel:
    def __init__(self, net, name, port):
        self.net, self.name, self.port, self.src, self.codes = net, name, port, "203.0.113.9", []
        self.l = socket.create_server(("0.0.0.0", PORT), backlog=64)
        threading.Thread(target=self.loop, daemon=True).start()

    def peer(self):
        """(ip, PeerAPI port) as seen by another machine on the VPN"""
        s = json.loads(subprocess.run([BIN + "tailscale", "--socket", self.net.sock, "status", "--json"], capture_output=True, text=True, check=True).stdout)
        p = next(p for p in s["Peer"].values() if p["DNSName"].rstrip(".") == self.name)
        ip, _, port = next(u for u in p["PeerAPIURL"] if "[" not in u)[7:].partition(":")
        return ip, int(port)

    def dial(self, port=None, src=None):
        ip, api = self.peer(); r = self.net.dial(ip, api); src = src or self.src
        r.sendall((f"POST /v0/ingress HTTP/1.1\r\nHost: {ip}:{api}\r\nTailscale-Ingress-Src: {'[' + src + ']' if ':' in src else src}:5555\r\n"
                   f"Tailscale-Ingress-Target: {self.name}:{port or self.port}\r\nContent-Length: 0\r\n\r\n").encode())
        h = b""
        while not h.endswith(b"\r\n\r\n"):
            b = r.recv(1)
            if not b: break
            h += b
        code = int(h.split(b" ")[1]) if h else 0; self.codes.append(code)
        if code != 101: r.close(); raise ConnectionError(f"The NAS refused the connection from Funnel: {h[:60]}")
        r.settimeout(60); return r

    def loop(self):
        def pipe(a, b):
            try:
                while d := a.recv(65536): b.sendall(d)
            except OSError: pass
            for x in (a, b):
                try: x.shutdown(socket.SHUT_RDWR)
                except OSError: pass
        def serve(c):
            try: r = self.dial()
            except (OSError, StopIteration, subprocess.CalledProcessError): c.close(); return
            for x in ((c, r), (r, c)): threading.Thread(target=pipe, args=x, daemon=True).start()
        while True:
            try: c, _ = self.l.accept()
            except OSError: return
            threading.Thread(target=serve, args=(c,), daemon=True).start()

    def close(self): self.l.close()

def suites(ok, refuses, make, blob, until, smb_ready, bundle, switch, settled, short_trial, PW, U):
    from plugins import tnp, probe
    from push import Pebble
    def quiet(f, *a, **k):
        try: return f(*a, **k)
        except (OSError, ValueError, TypeError, http.client.HTTPException): return None  # TypeError: the NAS has no PeerAPI yet, right after tailscaled restarts
    def fapi(v, ck, where, /, **b):
        c = http.client.HTTPConnection("127.0.0.1", v.web, timeout=30); c.request("POST", "/api/files/" + where, json.dumps(b), {"Content-Type": "application/json", "Cookie": ck}); r = c.getresponse(); d = json.loads(r.read()); assert r.status == 200, d; return d, r.headers
    def web(v): return next(p for p in v.get("status")["plugins"] if p["id"] == "web")
    def site(v): return web(v).get("site") or {"state": ""}
    def save(v, public, enabled=True): v.post("plugin/save", name="web", enabled=enabled, vpn=True, public=public, shares=[], settings=dict(site="เว็บ"))
    def wait(v, state, limit=90):
        s = until(lambda: (s := site(v))["state"] in (state, "error") and s, "state " + state, limit); assert s["state"] == state, s; return s
    def put(v, share, text, name, user="ann"):
        with open(v.work + "/up", "w") as f: f.write(text)
        r = v.smbc(share, user, U, f"put {v.work}/up {name}"); assert r[0] == 0, r

    class Visitor:
        """Someone outside: sees only the public name and port, and trusts only certificates from the CA"""
        def __init__(self, ca, f): self.ctx, self.f = ssl.create_default_context(cafile=ca.root), f; self.ca = ca.root
        def raw(self, **k): return self.ctx.wrap_socket(self.f.dial(**k), server_hostname=self.f.name)
        def get(self, path="/", method="GET", host=None, **hdr):
            c = http.client.HTTPSConnection("x", timeout=60); c.sock = self.raw()
            c.request(method, path, headers={"Host": host or f"{self.f.name}:{self.f.port}", **hdr}); r = c.getresponse(); b = r.read(); c.close(); return r.status, b, r.headers

    def outside(v, x, f):
        """What outsiders can and can't do"""
        r = x.get(); ok(r[0] == 200 and "หน้าร้าน" in r[1].decode(), f"outsiders can open the website at {f.name}:{f.port} with a valid certificate")
        ok(all("หน้าร้าน" not in (b := x.get(p))[1].decode() and b[0] == 404 for p in ("/admin", "/api/state", "/api/status", "/api/files/me", "/setup", urllib.parse.quote("/docs/ลับ.txt"), "/../docs/x", "/.env")), "the admin page, the API, other shares and hidden files can't be opened")
        r = subprocess.run(["curl", "-s", "--http2", "--noproxy", "*", "--cacert", x.ca, "--connect-to", f"::127.0.0.1:{PORT}", "-w", " %{http_version} %{http_code}", f"https://{f.name}:{f.port}/"], capture_output=True, text=True, timeout=60).stdout
        ok("หน้าร้าน" in r and r.endswith(" 2 200"), "opens over HTTP/2 like a normal browser")
        ok([x.get(method=m)[0] for m in ("POST", "PUT", "DELETE")] == [405] * 3 and x.get(method="HEAD")[0] == 200, "read only")
        ok([x.get(host=h)[0] for h in ("evil.example", "tinynas", "127.0.0.1")] == [421] * 3, "other names are refused")
        for p in (22, 80, 443, 445, 8080, 8081):
            try: f.dial(port=p).close(); ok(False, f"port {p} is open from outside")
            except ConnectionError: pass
        ok(True, "every other port is closed from outside")

    def funnel(v):
        v.fwd = [8080]; short_trial(v, 60); a = v.disk("a", 1500); make(v, [a], ["sda"]); smb_ready(v); v.post("share", name="เว็บ", users=[]); v.post("user/vpn", name="ann", enabled=True)
        put(v, "เว็บ", "<h1>หน้าร้าน</h1>", "index.html"); put(v, "เว็บ", "รหัส", ".env"); put(v, "docs", "ความลับ", "ลับ.txt"); big, h = blob(v.work, 20); v.smbc("เว็บ", "ann", U, f"put {big} big.bin")
        v.upload(tnp("web"), path="plugin/upload"); p = web(v); ok(p["web"]["public"] and not p["public"] and "site" not in p, "after installing, the website isn't public yet")
        save(v, True); ok(site(v)["state"] == "vpn", "without VPN it says to turn VPN on first"); net, ca, f = Tailnet(v.work + "/net"), Pebble(v.work + "/ca"), None
        v.upload(probe(id="other", web=dict(port=9000, auth="none", public=True)), path="plugin/upload"); refuses("only one plugin can be public at a time", v.post, "plugin/save", name="other", enabled=True, public=True, shares=["docs"], settings={}); v.post("plugin/remove", name="other")
        refuses("a plugin with a sign-in page can't ask to be public", v.upload, probe(id="other", web=dict(port=9000, auth="user", public=True)), path="plugin/upload")
        try:
            v.post("vpn", enabled=True, server=net.url); s = until(lambda: (x := v.get("status")["vpn"]) and x.get("url") and x, "link"); net.approve(s["url"])
            s = until(lambda: (x := v.get("status")["vpn"]) and x["state"] == "on" and x, "VPN"); name, ip = s["name"], s["ip"]
            until(lambda: site(v)["state"] == "unsupported", "state"); ok(True, "a VPN server without Funnel is reported as it is")
            new = v.get("status")["version"] + "-app"; v.upload(bundle("app")); switch(v); settled(v, new); v.wait_pool("ok"); f = Funnel(net, name, 8443); x = Visitor(ca, f)
            time.sleep(6); ok(not quiet(x.raw), "not allowed yet, outsiders can't get in")
            t = time.time(); net.allow_funnel(); s = wait(v, "on"); ok(s["url"] == f"https://{name}:8443", f"once allowed it opens by itself in {time.time() - t:.0f} seconds {s['url']}")
            outside(v, x, f); t = time.time(); r = x.get("/big.bin"); ok(hashlib.sha256(r[1]).hexdigest() == h, f"a 20 MB download from outside is identical ({time.time() - t:.1f} seconds)")
            f.src = "2001:db8::5"; ok(x.get()[0] == 200, "outsiders on IPv6 can open it"); f.src = "203.0.113.9"
            held = []
            for _ in range(40):
                if not (c := quiet(x.raw)): break
                held.append(c)
            f.src = "198.51.100.7"; ok(len(held) == 32 and x.get()[0] == 200, f"one person can hold at most {len(held)} connections open, others still get in"); [c.close() for c in held]
            st = v.get("status"); ok(st["app"]["https"]["state"] == "off", "the phone app stays off as before")
            w80 = net.forward(ip, 80); c = http.client.HTTPConnection("127.0.0.1", w80, timeout=30); c.request("GET", "/admin", headers={"Host": name}); ok(c.getresponse().status == 200, "the usual way into the NAS over VPN is unchanged")
            sm = net.forward(ip, 445); t = time.time(); r = v.smbc("เว็บ", "ann", U, f"get big.bin {v.work}/got", sm); ok(r[0] == 0 and hashlib.sha256(open(v.work + "/got", "rb").read()).hexdigest() == h, f"SMB over VPN works at the same time ({time.time() - t:.1f} seconds)")
            ui(v, s["url"])
            # Share links use the same door but turn on and off separately from the website
            ck = fapi(v, "", "login", name="ann", password=U)[1]["Set-Cookie"].split(";")[0]; l = fapi(v, ck, "link", share="เว็บ", path="big.bin", days=1)[0]; u = l["link"]["path_url"]; ok(not l["public"] and x.get(u)[0] == 404, "links aren't open to outsiders yet, and the door open for the website doesn't let them through")
            v.post("links/public", enabled=True); s2 = until(lambda: (y := v.get("status")["links"]["site"])["state"] == "on" and y, "public link", 60); l = fapi(v, ck, "link", share="docs", path="ลับ.txt", days=1)[0]; ok(l["public"].startswith(s2["url"]) and x.get(l["link"]["path_url"] + "/get")[1].decode() == "ความลับ" and hashlib.sha256(x.get(u + "/get")[1]).hexdigest() == h, f"outsiders can open share links at {s2['url']}")
            ok("หน้าร้าน" in x.get()[1].decode() and all(x.get(p)[0] in (400, 404) for p in ("/admin", "/api/files/me", "/api/files/links", "/_s/", "/_s/" + "A" * 26, u + "/../../../admin", l["link"]["path_url"] + "/get/../../../api/status")), "the website is still there, and the other NAS pages stay closed from outside")
            save(v, False); time.sleep(3); ok(until(lambda: (quiet(x.get, u) or [0])[0] == 200, "links only", 60) and x.get()[0] in (404, 503), "links still work after the website is turned off"); save(v, True); wait(v, "on"); v.post("links/public", enabled=False); ok(x.get(u)[0] == 404 and x.get()[0] == 200, "turning links off shuts outsiders out right away, the website stays")
            v.post("share/delete", name="เว็บ"); until(lambda: quiet(x.get)[0] == 503, "share gone", 20); ok(True, "the share was deleted, outsiders are told it is closed for now"); v.post("share", name="เว็บ", users=[]); until(lambda: (quiet(x.get) or [0])[0] == 200, "share is back", 30); ok(True, "once the share is back, the website returns at the same link")
            save(v, False); ok((quiet(x.get) or [404])[0] in (404, 503), "turning it off shuts outsiders out right away"); time.sleep(5); f.codes.clear(); ok(not quiet(x.raw) and 101 not in f.codes and "site" not in web(v), "Funnel withdrawn from Tailscale")
            c = http.client.HTTPConnection("127.0.0.1", v.ports[8080], timeout=10); c.request("GET", "/"); ok(c.getresponse().status == 200, "after turning off public access the website still works at home")
            save(v, True); ok(wait(v, "on")["url"] == f"https://{name}:8443" and x.get()[0] == 200, "turning it on again gives the same link")
            v.post("power", action="off"); v.wait_off(); ok(not quiet(x.raw), "with the machine off, outsiders can't get in"); v.start([a]); v.post("login", password=PW); v.wait_pool("ok"); s = wait(v, "on", 150)
            ok(s["url"] == f"https://{name}:8443" and x.get()[0] == 200 and ca.issued() == 1, "after a reboot it opens by itself, same link, same certificate")
            print(f"  memory with a public website {v.get('status')['mem_used'] / 1e6:.0f} MB")
            v.post("vpn", enabled=False); ok(site(v)["state"] == "vpn" and not quiet(x.raw), "turning off VPN also closes the public website")
        finally:
            if f: f.close()
            ca.close(); net.close()

    def ui(v, url):
        shots = os.environ.get("SHOTS") or os.path.join(OUT, "shots"); os.makedirs(shots, exist_ok=True)
        r = subprocess.run(["node", os.path.join(ROOT, "test/funnel_ui.js"), f"http://127.0.0.1:{v.web}", PW, url, shots], capture_output=True, text=True, timeout=120); print(r.stdout, flush=True); ok(r.returncode == 0, "turn the public website on and off on the admin page " + r.stderr[-1200:])

    def linux(v):
        """On Ubuntu where the owner already has Tailscale with their own serve settings"""
        net, ca, f = Tailnet(v.work + "/net"), Pebble(v.work + "/ca"), None; mine = {"TCP": {"8443": {"TCPForward": "127.0.0.1:22"}, "5432": {"TCPForward": "127.0.0.1:22"}}}
        conf = lambda: json.loads(v.out("curl -s --unix-socket /run/tailscale/tailscaled.sock http://local-tailscaled.sock/localapi/v0/serve-config")) or {}
        try:
            v.start([v.disk("a", 700)]); v.send(os.path.join(OUT, "tailscaled-test"), "/tmp/tailscaled"); k = net.hs("preauthkeys", "create", "-u", str(net.uid))["key"]
            v.sh(f"""install -m 755 /tmp/tailscaled /usr/sbin/
printf '[Service]\nExecStart=/usr/sbin/tailscaled --no-logs-no-support --state=/var/lib/tailscale/tailscaled.state --socket=/run/tailscale/tailscaled.sock\nRuntimeDirectory=tailscale\nStateDirectory=tailscale\n[Install]\nWantedBy=multi-user.target\n' > /etc/systemd/system/tailscaled.service
systemctl enable -q --now tailscaled; until [ -S /run/tailscale/tailscaled.sock ]; do sleep .2; done""")
            def local(method, path, body): v.sh(f"curl -sS --fail-with-body --unix-socket /run/tailscale/tailscaled.sock -X {method} -d '{json.dumps(body)}' http://local-tailscaled.sock/localapi/v0/{path}")
            # tailscaled in the test build is a small one, so the tailscale up command can't be used with it
            local("PATCH", "prefs", dict(ControlURL=net.url, ControlURLSet=True, WantRunning=True, WantRunningSet=True, Hostname="mypc", HostnameSet=True)); local("POST", "start", dict(AuthKey=k)); local("POST", "login-interactive", {})
            until(lambda: '"BackendState":"Running"' in v.out("curl -s --unix-socket /run/tailscale/tailscaled.sock http://local-tailscaled.sock/localapi/v0/status | tr -d ' \\t'"), "the machine's Tailscale", 40); local("POST", "serve-config", mine)
            v.install(run=os.path.join(OUT, "test-app.run")); v.post("setup", password=PW); v.post("pool", disks=v.pick("sda"), confirm="sda"); v.post("user", name="ann", password=U); v.post("share", name="docs", users=[]); v.post("share", name="เว็บ", users=[])
            put(v, "เว็บ", "<h1>หน้าร้าน</h1>", "index.html"); put(v, "เว็บ", "รหัส", ".env"); put(v, "docs", "ความลับ", "ลับ.txt"); v.upload(tnp("web"), path="plugin/upload"); save(v, True)
            s = until(lambda: (x := v.get("status")["vpn"])["state"] == "on" and x, "VPN", 60); name = s["name"]; wait(v, "enable"); ok(True, "an account without Funnel is told the step that is left"); ok(conf() == mine, "the owner's settings aren't touched while waiting")
            f = Funnel(net, name, 10000); x = Visitor(ca, f); net.allow_funnel(); s = wait(v, "on"); ok(s["url"] == f"https://{name}:10000", f"port 8443 is in use, so it uses {s['url']}"); outside(v, x, f)
            c = conf(); ok({k: c["TCP"][k] for k in mine["TCP"]} == mine["TCP"] and list(c["AllowFunnel"]) == [f"{name}:10000"], "the owner's settings are all there, and only our port is opened to the outside")
            ck = fapi(v, "", "login", name="ann", password=U)[1]["Set-Cookie"].split(";")[0]; v.post("links/public", enabled=True); until(lambda: v.get("status")["links"]["site"]["state"] == "on", "public link", 60); l = fapi(v, ck, "link", share="docs", path="ลับ.txt", days=1)[0]; u = l["link"]["path_url"]
            ok(l["public"].startswith(s["url"]) and x.get(u + "/get")[1].decode() == "ความลับ" and x.get("/admin")[0] in (400, 404), "outsiders can open share links, the admin page stays closed"); v.post("links/public", enabled=False); ok(x.get(u)[0] == 404 and x.get()[0] == 200, "the website stays after links are turned off")
            v.sh("systemctl restart tailscaled"); time.sleep(3); until(lambda: (quiet(x.get) or [0])[0] == 200, "Tailscale restarted", 60); ok(True, "the website comes back by itself after the machine's Tailscale restarts")
            v.sh("systemctl stop tinynas"); ok(conf() == mine, "stopping TinyNAS leaves no port open"); v.sh("systemctl start tinynas"); until(lambda: (quiet(x.get) or [0])[0] == 200, "restart", 90); ok(ca.issued() == 1, "after a restart the website is back at the same link with the same certificate")
            v.sh("sh /opt/tinynas/app/uninstall.sh"); ok(conf() == mine and not quiet(x.raw), "after uninstalling, the machine's Tailscale settings are back as they were")
        finally:
            if f: f.close()
            ca.close(); net.close()
    linux.release = "noble"
    return dict(funnel=funnel, linuxfunnel=linux)
