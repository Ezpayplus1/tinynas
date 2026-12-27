"""เว็บสาธารณะผ่าน Funnel: รีเลย์จำลองที่ส่งต่อเข้า PeerAPI ของ NAS ผ่าน VPN ด้วยหัวชุดเดียวกับของจริง และชุดทดสอบ"""
import hashlib, http.client, json, os, socket, ssl, subprocess, sys, threading, time, urllib.parse
from vm import ROOT
from tailnet import BIN, Tailnet

PORT = 14443  # ตรงกับ funnelTest ในบิลด์ทดสอบ
OUT = os.path.join(ROOT, ".cache/out")

class Funnel:
    def __init__(self, net, name, port):
        self.net, self.name, self.port, self.src, self.codes = net, name, port, "203.0.113.9", []
        self.l = socket.create_server(("0.0.0.0", PORT), backlog=64)
        threading.Thread(target=self.loop, daemon=True).start()

    def peer(self):
        """(ip, พอร์ต PeerAPI) จากมุมของเครื่องอื่นใน VPN"""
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
        if code != 101: r.close(); raise ConnectionError(f"NAS ปฏิเสธสายจาก Funnel: {h[:60]}")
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
        except (OSError, ValueError, http.client.HTTPException): return None
    def fapi(v, ck, where, /, **b):
        c = http.client.HTTPConnection("127.0.0.1", v.web, timeout=30); c.request("POST", "/api/files/" + where, json.dumps(b), {"Content-Type": "application/json", "Cookie": ck}); r = c.getresponse(); d = json.loads(r.read()); assert r.status == 200, d; return d, r.headers
    def web(v): return next(p for p in v.get("status")["plugins"] if p["id"] == "web")
    def site(v): return web(v).get("site") or {"state": ""}
    def save(v, public, enabled=True): v.post("plugin/save", name="web", enabled=enabled, vpn=True, public=public, shares=[], settings=dict(site="เว็บ"))
    def wait(v, state, limit=90):
        s = until(lambda: (s := site(v))["state"] in (state, "error") and s, "สถานะ " + state, limit); assert s["state"] == state, s; return s
    def put(v, share, text, name, user="ann"):
        with open(v.work + "/up", "w") as f: f.write(text)
        r = v.smbc(share, user, U, f"put {v.work}/up {name}"); assert r[0] == 0, r

    class Visitor:
        """คนข้างนอก: เห็นแค่ชื่อกับพอร์ตสาธารณะ และเชื่อใบรับรองจาก CA เท่านั้น"""
        def __init__(self, ca, f): self.ctx, self.f = ssl.create_default_context(cafile=ca.root), f; self.ca = ca.root
        def raw(self, **k): return self.ctx.wrap_socket(self.f.dial(**k), server_hostname=self.f.name)
        def get(self, path="/", method="GET", host=None, **hdr):
            c = http.client.HTTPSConnection("x", timeout=60); c.sock = self.raw()
            c.request(method, path, headers={"Host": host or f"{self.f.name}:{self.f.port}", **hdr}); r = c.getresponse(); b = r.read(); c.close(); return r.status, b, r.headers

    def outside(v, x, f):
        """สิ่งที่คนนอกทำได้และทำไม่ได้"""
        r = x.get(); ok(r[0] == 200 and "หน้าร้าน" in r[1].decode(), f"คนนอกเปิดเว็บได้ที่ {f.name}:{f.port} ใบรับรองถูกต้อง")
        ok(all("หน้าร้าน" not in (b := x.get(p))[1].decode() and b[0] == 404 for p in ("/admin", "/api/state", "/api/status", "/api/files/me", "/setup", urllib.parse.quote("/docs/ลับ.txt"), "/../docs/x", "/.env")), "หน้าผู้ดูแล API แชร์อื่น และไฟล์ที่ซ่อนไว้เปิดไม่ได้")
        r = subprocess.run(["curl", "-s", "--http2", "--noproxy", "*", "--cacert", x.ca, "--connect-to", f"::127.0.0.1:{PORT}", "-w", " %{http_version} %{http_code}", f"https://{f.name}:{f.port}/"], capture_output=True, text=True, timeout=60).stdout
        ok("หน้าร้าน" in r and r.endswith(" 2 200"), "เปิดด้วย HTTP/2 แบบเบราว์เซอร์ทั่วไปได้")
        ok([x.get(method=m)[0] for m in ("POST", "PUT", "DELETE")] == [405] * 3 and x.get(method="HEAD")[0] == 200, "อ่านได้อย่างเดียว")
        ok([x.get(host=h)[0] for h in ("evil.example", "tinynas", "127.0.0.1")] == [421] * 3, "เรียกด้วยชื่ออื่นไม่ได้")
        for p in (22, 80, 443, 445, 8080, 8081):
            try: f.dial(port=p).close(); ok(False, f"พอร์ต {p} เปิดจากข้างนอก")
            except ConnectionError: pass
        ok(True, "พอร์ตอื่นทั้งหมดปิดจากข้างนอก")

    def funnel(v):
        v.fwd = [8080]; short_trial(v, 60); a = v.disk("a", 1500); make(v, [a], ["sda"]); smb_ready(v); v.post("share", name="เว็บ", users=[]); v.post("user/vpn", name="ann", enabled=True)
        put(v, "เว็บ", "<h1>หน้าร้าน</h1>", "index.html"); put(v, "เว็บ", "รหัส", ".env"); put(v, "docs", "ความลับ", "ลับ.txt"); big, h = blob(v.work, 20); v.smbc("เว็บ", "ann", U, f"put {big} big.bin")
        v.upload(tnp("web"), path="plugin/upload"); p = web(v); ok(p["web"]["public"] and not p["public"] and "site" not in p, "ติดตั้งแล้วเว็บยังไม่เป็นสาธารณะ")
        save(v, True); ok(site(v)["state"] == "vpn", "ยังไม่เปิด VPN บอกว่าต้องเปิดก่อน"); net, ca, f = Tailnet(v.work + "/net"), Pebble(v.work + "/ca"), None
        v.upload(probe(id="other", web=dict(port=9000, auth="none", public=True)), path="plugin/upload"); refuses("เปิดสาธารณะได้ทีละปลั๊กอิน", v.post, "plugin/save", name="other", enabled=True, public=True, shares=["docs"], settings={}); v.post("plugin/remove", name="other")
        refuses("ปลั๊กอินที่มีหน้าเข้าสู่ระบบขอเป็นสาธารณะไม่ได้", v.upload, probe(id="other", web=dict(port=9000, auth="user", public=True)), path="plugin/upload")
        try:
            v.post("vpn", enabled=True, server=net.url); s = until(lambda: (x := v.get("status")["vpn"]) and x.get("url") and x, "ลิงก์"); net.approve(s["url"])
            s = until(lambda: (x := v.get("status")["vpn"]) and x["state"] == "on" and x, "VPN"); name, ip = s["name"], s["ip"]
            until(lambda: site(v)["state"] == "unsupported", "สถานะ"); ok(True, "เซิร์ฟเวอร์ VPN ที่ไม่มี Funnel บอกตามจริง")
            new = v.get("status")["version"] + "-app"; v.upload(bundle("app")); switch(v); settled(v, new); v.wait_pool("ok"); f = Funnel(net, name, 8443); x = Visitor(ca, f)
            time.sleep(6); ok(not quiet(x.raw), "ยังไม่ได้อนุญาต คนนอกเข้าไม่ได้")
            t = time.time(); net.allow_funnel(); s = wait(v, "on"); ok(s["url"] == f"https://{name}:8443", f"อนุญาตแล้วเปิดเองใน {time.time() - t:.0f} วินาที {s['url']}")
            outside(v, x, f); t = time.time(); r = x.get("/big.bin"); ok(hashlib.sha256(r[1]).hexdigest() == h, f"โหลด 20 MB จากข้างนอกตรงกัน ({time.time() - t:.1f} วินาที)")
            f.src = "2001:db8::5"; ok(x.get()[0] == 200, "คนนอกที่ใช้ IPv6 เปิดได้"); f.src = "203.0.113.9"
            held = []
            for _ in range(40):
                if not (c := quiet(x.raw)): break
                held.append(c)
            f.src = "198.51.100.7"; ok(len(held) == 32 and x.get()[0] == 200, f"คนเดียวเปิดค้างได้ไม่เกิน {len(held)} สาย คนอื่นยังเข้าได้"); [c.close() for c in held]
            st = v.get("status"); ok(st["app"]["https"]["state"] == "off", "แอปบนมือถือยังปิดอยู่ตามเดิม")
            w80 = net.forward(ip, 80); c = http.client.HTTPConnection("127.0.0.1", w80, timeout=30); c.request("GET", "/admin", headers={"Host": name}); ok(c.getresponse().status == 200, "เข้า NAS ผ่าน VPN ทางเดิมไม่ถูกเปลี่ยน")
            sm = net.forward(ip, 445); t = time.time(); r = v.smbc("เว็บ", "ann", U, f"get big.bin {v.work}/got", sm); ok(r[0] == 0 and hashlib.sha256(open(v.work + "/got", "rb").read()).hexdigest() == h, f"SMB ผ่าน VPN ใช้ได้พร้อมกัน ({time.time() - t:.1f} วินาที)")
            ui(v, s["url"])
            # ลิงก์แชร์ใช้ประตูเดียวกัน เปิดปิดแยกจากเว็บ
            ck = fapi(v, "", "login", name="ann", password=U)[1]["Set-Cookie"].split(";")[0]; l = fapi(v, ck, "link", share="เว็บ", path="big.bin", days=1)[0]; u = l["link"]["path_url"]; ok(not l["public"] and x.get(u)[0] == 404, "ยังไม่เปิดลิงก์ให้คนนอก ประตูที่เปิดเว็บอยู่ก็ไม่ให้ผ่าน")
            v.post("links/public", enabled=True); s2 = until(lambda: (y := v.get("status")["links"]["site"])["state"] == "on" and y, "ลิงก์สาธารณะ", 60); l = fapi(v, ck, "link", share="docs", path="ลับ.txt", days=1)[0]; ok(l["public"].startswith(s2["url"]) and x.get(l["link"]["path_url"] + "/get")[1].decode() == "ความลับ" and hashlib.sha256(x.get(u + "/get")[1]).hexdigest() == h, f"คนนอกเปิดลิงก์แชร์ได้ที่ {s2['url']}")
            ok("หน้าร้าน" in x.get()[1].decode() and all(x.get(p)[0] in (400, 404) for p in ("/admin", "/api/files/me", "/api/files/links", "/_s/", "/_s/" + "A" * 26, u + "/../../../admin", l["link"]["path_url"] + "/get/../../../api/status")), "เว็บเดิมยังอยู่ และหน้าอื่นของ NAS ยังปิดจากข้างนอก")
            save(v, False); time.sleep(3); ok(until(lambda: (quiet(x.get, u) or [0])[0] == 200, "ลิงก์อย่างเดียว", 60) and x.get()[0] in (404, 503), "ปิดเว็บแล้วลิงก์ยังใช้ได้"); save(v, True); wait(v, "on"); v.post("links/public", enabled=False); ok(x.get(u)[0] == 404 and x.get()[0] == 200, "ปิดลิงก์แล้วคนนอกเปิดไม่ได้ทันที เว็บยังอยู่")
            v.post("share/delete", name="เว็บ"); until(lambda: quiet(x.get)[0] == 503, "แชร์หาย", 20); ok(True, "แชร์ถูกลบ คนนอกได้ข้อความว่าปิดชั่วคราว"); v.post("share", name="เว็บ", users=[]); until(lambda: (quiet(x.get) or [0])[0] == 200, "แชร์กลับมา", 30); ok(True, "แชร์กลับมาแล้วเว็บกลับมาที่ลิงก์เดิม")
            save(v, False); ok((quiet(x.get) or [404])[0] in (404, 503), "กดปิดแล้วคนนอกเข้าไม่ได้ทันที"); time.sleep(5); f.codes.clear(); ok(not quiet(x.raw) and 101 not in f.codes and "site" not in web(v), "Funnel ถูกถอนออกจาก Tailscale")
            c = http.client.HTTPConnection("127.0.0.1", v.ports[8080], timeout=10); c.request("GET", "/"); ok(c.getresponse().status == 200, "ปิดสาธารณะแล้วเว็บในบ้านยังใช้ได้")
            save(v, True); ok(wait(v, "on")["url"] == f"https://{name}:8443" and x.get()[0] == 200, "เปิดใหม่ได้ลิงก์เดิม")
            v.post("power", action="off"); v.wait_off(); ok(not quiet(x.raw), "เครื่องปิด คนนอกเข้าไม่ได้"); v.start([a]); v.post("login", password=PW); v.wait_pool("ok"); s = wait(v, "on", 150)
            ok(s["url"] == f"https://{name}:8443" and x.get()[0] == 200 and ca.issued() == 1, "รีบูตแล้วเปิดเอง ลิงก์เดิม ใช้ใบรับรองเดิม")
            print(f"  แรมเมื่อเปิดเว็บสาธารณะ {v.get('status')['mem_used'] / 1e6:.0f} MB")
            v.post("vpn", enabled=False); ok(site(v)["state"] == "vpn" and not quiet(x.raw), "ปิด VPN แล้วเว็บสาธารณะปิดตาม")
        finally:
            if f: f.close()
            ca.close(); net.close()

    def ui(v, url):
        shots = os.environ.get("SHOTS") or os.path.join(OUT, "shots"); os.makedirs(shots, exist_ok=True)
        r = subprocess.run(["node", os.path.join(ROOT, "test/funnel_ui.js"), f"http://127.0.0.1:{v.web}", PW, url, shots], capture_output=True, text=True, timeout=120); print(r.stdout, flush=True); ok(r.returncode == 0, "เปิดปิดเว็บสาธารณะในหน้าผู้ดูแล " + r.stderr[-1200:])

    def linux(v):
        """บน Ubuntu ที่เจ้าของเครื่องมี Tailscale และตั้งค่า serve ของตัวเองไว้ก่อน"""
        net, ca, f = Tailnet(v.work + "/net"), Pebble(v.work + "/ca"), None; mine = {"TCP": {"8443": {"TCPForward": "127.0.0.1:22"}, "5432": {"TCPForward": "127.0.0.1:22"}}}
        conf = lambda: json.loads(v.out("curl -s --unix-socket /run/tailscale/tailscaled.sock http://local-tailscaled.sock/localapi/v0/serve-config")) or {}
        try:
            v.start([v.disk("a", 700)]); v.send(os.path.join(OUT, "tailscaled-test"), "/tmp/tailscaled"); k = net.hs("preauthkeys", "create", "-u", str(net.uid))["key"]
            v.sh(f"""install -m 755 /tmp/tailscaled /usr/sbin/
printf '[Service]\nExecStart=/usr/sbin/tailscaled --no-logs-no-support --state=/var/lib/tailscale/tailscaled.state --socket=/run/tailscale/tailscaled.sock\nRuntimeDirectory=tailscale\nStateDirectory=tailscale\n[Install]\nWantedBy=multi-user.target\n' > /etc/systemd/system/tailscaled.service
systemctl enable -q --now tailscaled; until [ -S /run/tailscale/tailscaled.sock ]; do sleep .2; done""")
            def local(method, path, body): v.sh(f"curl -sS --fail-with-body --unix-socket /run/tailscale/tailscaled.sock -X {method} -d '{json.dumps(body)}' http://local-tailscaled.sock/localapi/v0/{path}")
            # tailscaled ในบิลด์ทดสอบเป็นฉบับย่อ คำสั่ง tailscale up จึงใช้ด้วยไม่ได้
            local("PATCH", "prefs", dict(ControlURL=net.url, ControlURLSet=True, WantRunning=True, WantRunningSet=True, Hostname="mypc", HostnameSet=True)); local("POST", "start", dict(AuthKey=k)); local("POST", "login-interactive", {})
            until(lambda: '"BackendState":"Running"' in v.out("curl -s --unix-socket /run/tailscale/tailscaled.sock http://local-tailscaled.sock/localapi/v0/status | tr -d ' \\t'"), "Tailscale ของเครื่อง", 40); local("POST", "serve-config", mine)
            v.install(run=os.path.join(OUT, "test-app.run")); v.post("setup", password=PW); v.post("pool", disks=v.pick("sda"), confirm="sda"); v.post("user", name="ann", password=U); v.post("share", name="docs", users=[]); v.post("share", name="เว็บ", users=[])
            put(v, "เว็บ", "<h1>หน้าร้าน</h1>", "index.html"); put(v, "เว็บ", "รหัส", ".env"); put(v, "docs", "ความลับ", "ลับ.txt"); v.upload(tnp("web"), path="plugin/upload"); save(v, True)
            s = until(lambda: (x := v.get("status")["vpn"])["state"] == "on" and x, "VPN", 60); name = s["name"]; wait(v, "enable"); ok(True, "บัญชีที่ยังไม่เปิด Funnel บอกขั้นตอนที่เหลือ"); ok(conf() == mine, "ระหว่างรอไม่แตะค่าของเจ้าของเครื่อง")
            f = Funnel(net, name, 10000); x = Visitor(ca, f); net.allow_funnel(); s = wait(v, "on"); ok(s["url"] == f"https://{name}:10000", f"พอร์ต 8443 ถูกใช้อยู่ จึงใช้ {s['url']}"); outside(v, x, f)
            c = conf(); ok({k: c["TCP"][k] for k in mine["TCP"]} == mine["TCP"] and list(c["AllowFunnel"]) == [f"{name}:10000"], "ค่าของเจ้าของเครื่องอยู่ครบ และเปิดสู่ข้างนอกเฉพาะพอร์ตของเรา")
            ck = fapi(v, "", "login", name="ann", password=U)[1]["Set-Cookie"].split(";")[0]; v.post("links/public", enabled=True); until(lambda: v.get("status")["links"]["site"]["state"] == "on", "ลิงก์สาธารณะ", 60); l = fapi(v, ck, "link", share="docs", path="ลับ.txt", days=1)[0]; u = l["link"]["path_url"]
            ok(l["public"].startswith(s["url"]) and x.get(u + "/get")[1].decode() == "ความลับ" and x.get("/admin")[0] in (400, 404), "คนนอกเปิดลิงก์แชร์ได้ หน้าผู้ดูแลยังปิด"); v.post("links/public", enabled=False); ok(x.get(u)[0] == 404 and x.get()[0] == 200, "ปิดลิงก์แล้วเว็บยังอยู่")
            v.sh("systemctl restart tailscaled"); time.sleep(3); until(lambda: (quiet(x.get) or [0])[0] == 200, "Tailscale เริ่มใหม่", 60); ok(True, "Tailscale ของเครื่องเริ่มใหม่แล้วเว็บกลับมาเอง")
            v.sh("systemctl stop tinynas"); ok(conf() == mine, "หยุด TinyNAS แล้วไม่เหลือพอร์ตเปิดค้าง"); v.sh("systemctl start tinynas"); until(lambda: (quiet(x.get) or [0])[0] == 200, "เริ่มใหม่", 90); ok(ca.issued() == 1, "เริ่มใหม่แล้วเว็บกลับมาที่ลิงก์เดิม ใบรับรองเดิม")
            v.sh("sh /opt/tinynas/app/uninstall.sh"); ok(conf() == mine and not quiet(x.raw), "ถอนการติดตั้งแล้วค่า Tailscale ของเครื่องกลับเป็นเหมือนเดิม")
        finally:
            if f: f.close()
            ca.close(); net.close()
    linux.release = "noble"
    return dict(funnel=funnel, linuxfunnel=linux)
