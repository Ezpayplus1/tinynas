"""ชุดทดสอบปลั๊กอิน Docker: docker (แอป ไฟล์ อัปเดต ลบ), dockernet (พอร์ต เครือข่าย), dockerlinux (Docker ของ Ubuntu)"""
import http.client, json, os, re, socket, subprocess, time, urllib.parse
import hosted
from plugins import lan, tnp
from registry import Registry
from term import Term
from vm import ROOT

HI = "mkdir -p /www{1}; echo {0} > /www{1}/index.html; exec httpd -f -p {1} -h /www{1}"

def suites(ok, refuses, make, put, fetch, blob, until, smb_ready, PW, U):
    def raw(v, port, path="/", body=None, timeout=60, cookie=True, addr=None, **hdr):
        c = http.client.HTTPConnection(addr or v.addr, v.web if port == 80 else v.ports.get(port, port), timeout=timeout)
        h = dict(hdr, **({"Cookie": v.cookie} if cookie else {}), **({"Content-Type": "application/json"} if body is not None else {}))
        try: c.request("GET" if body is None else "POST", path, None if body is None else json.dumps(body), h); r = c.getresponse(); return r.status, r.read().decode()
        finally: c.close()
    def dk(v, path, **body):
        s, b = raw(v, 8200, "/api/" + path, body or None); d = json.loads(b)
        if s != 200: raise ValueError(d["error"])
        return d
    def quiet(f, *a, **k):
        try: return f(*a, **k)
        except (OSError, ValueError, http.client.HTTPException): return None
    def hi(v, port, **k): return (quiet(raw, v, port, timeout=4, cookie=False, **k) or (0, ""))[1].strip()
    def view(v): return next(p for p in v.get("status")["plugins"] if p["id"] == "docker")
    def plog(v): return raw(v, 80, "/api/plugin/log?id=docker")[1]
    def on(v, shares=(), pw=PW, vpn=True, **settings):
        v.post("plugin/save", name="docker", enabled=True, vpn=vpn, shares=list(shares), settings=dict(tz="Asia/Bangkok", **settings), password=pw)
    def ready(v, limit=120):
        try: return until(lambda: (s := quiet(dk, v, "state")) and s["ready"] and s, "dockerd พร้อม", limit)
        except AssertionError: print(json.dumps(view(v), ensure_ascii=False), plog(v), flush=True); raise
    def app(v, id): return next((a for a in dk(v, "state")["apps"] if a["id"] == id), None)
    def done(v, id, state="running", limit=90):
        """รอให้งานจบ คืนข้อผิดพลาดถ้ามี"""
        a = until(lambda: (a := app(v, id)) is None and dict(job=None, state="gone") or (not (a["job"] or {}).get("busy") and a), f"งานของ {id}", limit)
        if state: ok(a["state"] == state, f"{id} {state}" + ("" if a["state"] == state else ": " + json.dumps(a, ensure_ascii=False) + json.dumps(dk(v, "job?id=" + id), ensure_ascii=False)))
        return (a["job"] or {}).get("error", "")
    def compose(v, id, text, env="", create=True): dk(v, "app", id=id, compose=text, env_file=env, manual=True, create=create)
    def form(v, id, image, **k): dk(v, "app", id=id, image=image, create=True, **k)
    def sh(v, id, cmd): s = app(v, id)["services"]; return dk(v, "exec", id=s[0]["id"], cmd=cmd)["log"].strip()

    def docker(v):
        """แอปใน TinyNAS OS ตั้งแต่ติดตั้งจนลบ"""
        r = Registry(); r.image("web:1", 'id -u:-g; env | grep -E "TZ|PUID|WORD" | sort; echo "$WORD" > /config/word; mkdir -p /media/แอป; echo a > /media/แอป/a.txt; date +%z; ' + HI.format("one", 80), ["80/tcp"])
        r.image("hold:1", "trap 'echo bye > /data/bye; exit' TERM; echo x > /data/x; while :; do sleep 1; done"); r.image("crash:1", "echo เสียแล้ว; sleep 1; exit 3")
        v.mem = 2048; v.fwd = [8200, 8096, 8097]; a = v.disk("a", 3000); make(v, [a], ["sda"]); v.post("share", name="หนัง", users=[]); v.post("share", name="ลับ", users=["ann"]); smb_ready(v)
        base = v.get("status")["mem_used"] / 1e6; v.upload(tnp("docker"), path="plugin/upload"); p = view(v)
        ok(p["need_pass"] and p["state"] == "off" and "docker" in p["perms"], "ติดตั้งแล้วยังไม่เปิด ต้องใส่รหัสก่อน: " + " / ".join(p["perms"]))
        refuses("เปิดโดยไม่ใส่รหัสผ่าน", on, v, pw=""); refuses("เปิดด้วยรหัสผิด", on, v, pw="wrong-password"); t = time.time()
        on(v, ["หนัง"], mirror=f"http://10.0.2.2:{r.port}"); s = ready(v); print(f"  dockerd พร้อมใน {time.time() - t:.0f} วินาที แรม {base:.0f} -> {v.get('status')['mem_used'] / 1e6:.0f} MB", flush=True)
        ok(s["own"] and s["version"].startswith("29.") and s["shares"] == ["หนัง"] and s["apps"] == s["others"] == [], "Docker " + s["version"]); ok(raw(v, 8200, "/api/state", cookie=False)[0] == 401, "หน้า Docker เปิดได้เฉพาะผู้ดูแล")
        ok(raw(v, 8200, "/api/act", dict(id="x", do="start"), Origin="http://127.0.0.1:1")[0] == 403, "เว็บอื่นสั่งแทนผู้ดูแลไม่ได้")

        form(v, "web", "web:1", ports=[dict(out=8096, **{"in": 80}, proto="tcp")], env=[dict(key="WORD", value='a"$HOME ก: #')],
             folders=[dict(path="config", **{"in": "/config"}), dict(share="หนัง", **{"in": "/media"})]); done(v, "web")
        until(lambda: hi(v, 8096) == "one", "เปิดแอปที่พอร์ต 8096", 20); ok(app(v, "web")["links"] == [8096], "แอปจากแบบฟอร์มเปิดที่พอร์ต 8096")
        l = dk(v, "logs?id=" + app(v, "web")["services"][0]["id"])["log"]; ok("TZ=Asia/Bangkok" in l and "PUID=" in l and 'WORD=a"$HOME ก: #' in l, "ตัวแปรถึงแอปตามที่พิมพ์ทุกตัวอักษร"); ok(sh(v, "web", "cat /config/word") == 'a"$HOME ก: #', "รันคำสั่งในแอปได้")
        rm = "cd แอป; del a.txt; ls"; r0 = v.smbc("หนัง", "ann", U, rm)[1]; ok("a.txt" in v.smbc("หนัง", "ann", U, "cd แอป; ls")[1], "ไฟล์ที่แอปเขียนในแชร์เห็นผ่าน SMB")
        dk(v, "own", share="หนัง"); until(lambda: not dk(v, "job?id=" + urllib.parse.quote(" หนัง"))["busy"], "คืนสิทธิ์", 60); r1 = v.smbc("หนัง", "ann", U, rm)[1]
        ok("a.txt" in r0 and "a.txt" not in r1, "ไฟล์ของ root ในแชร์ลบไม่ได้จนกว่าจะกดคืนสิทธิ์")
        ok("DENIED" not in v.smbc("หนัง", "ann", U, "mkdir ใหม่")[1], "แชร์ยังเขียนได้หลังคืนสิทธิ์")

        bad = lambda what, src, word: ok(word in (raised(v, src) or ""), what)
        def raised(v, src):
            try: compose(v, "nope", f"services:\n  a:\n    image: web:1\n    volumes: ['{src}:/x']\n")
            except ValueError as e: return str(e)
        bad("โฟลเดอร์ที่ไม่มีใน NAS ถูกปฏิเสธพร้อมบอกทางแก้", "/opt/x", "./"); bad("แชร์ที่ไม่ได้อนุญาต", "${SHARES}/ลับ", "ลับ"); bad("ข้อมูลภายในของ Docker", "/data/docker", "./"); bad("ออกนอกโฟลเดอร์แอป", "../web", "./")
        try: compose(v, "nope", "services:\n  a: [1]\n"); e = ""
        except ValueError as x: e = str(x)
        ok("compose" in e and app(v, "nope") is None, "ไฟล์ compose ผิดรูปแบบ: " + e.replace("\n", " ")[:160])

        r.image("web:1", HI.format("two", 80), ["80/tcp"]); dk(v, "act", id="web", do="restart"); done(v, "web"); until(lambda: hi(v, 8096) == "one", "เริ่มใหม่ยังเป็นรุ่นเดิม", 20)
        dk(v, "act", id="web", do="update"); done(v, "web"); until(lambda: hi(v, 8096) == "two", "อัปเดตแล้วได้รุ่นใหม่", 20); ok(sh(v, "web", "cat /config/word") == 'a"$HOME ก: #', "อัปเดตแล้วข้อมูลของแอปยังอยู่")
        dk(v, "act", id="web", do="stop"); done(v, "web", "stopped"); ok(hi(v, 8096) == "", "หยุดแล้วพอร์ตปิด"); dk(v, "act", id="web", do="start"); done(v, "web")

        c = dk(v, "app?id=web"); compose(v, "web", c["compose"].replace("8096:80", "80:80"), create=False); e = done(v, "web", None); ok("พอร์ต" in e, "พอร์ตที่ระบบใช้อยู่: " + e[:140]); ok(v.get("status")["plugins"], "หน้าผู้ดูแลยังเปิดได้")
        compose(v, "web", c["compose"].replace("8096:80", "8097:80"), create=False); done(v, "web"); until(lambda: hi(v, 8097) == "two", "แก้พอร์ตแล้วใช้ได้", 20)
        compose(v, "two", "services:\n  crash:\n    image: crash:1\n    restart: always\n  hold:\n    image: hold:1\n    init: true\n    volumes: ['./data:/data', 'vol:/v', '/etc/localtime:/etc/localtime:ro']\nvolumes: {vol: {}}\n"); e = done(v, "two", None); ok(e == "", "แอปสองส่วน " + e)
        p = until(lambda: (p := view(v))["report"]["level"] == "warn" and p, "แอปที่ล้มเองซ้ำ ๆ ขึ้นเตือน", 30); ok("two-crash" in p["report"]["text"], "หน้าผู้ดูแลเตือนว่าแอปไหนมีปัญหา: " + p["report"]["text"])
        cid = next(s["id"] for s in app(v, "two")["services"] if s["name"] == "hold"); ok(dk(v, "exec", id=cid, cmd="date +%z")["log"].strip() == "+0700", "แอปที่ผูก /etc/localtime ได้เวลาไทย")

        t = time.time(); v.post("plugin/save", name="docker", enabled=False, vpn=True, shares=["หนัง"], settings=dict(tz="Asia/Bangkok", mirror=f"http://10.0.2.2:{r.port}")); until(lambda: view(v)["state"] == "off", "ปิดปลั๊กอิน", 40); print(f"  ปิดใน {time.time() - t:.0f} วินาที", flush=True)
        x = Term(v, PW); ok("br-" not in x.run("ip link") and x.run("cat /proc/sys/net/ipv4/ip_forward") == "0" and x.run("ps | grep -c '[d]ockerd'") == "0" and "docker" not in x.run("ls /sys/fs/cgroup; grep -E 'overlay|nsfs' /proc/mounts"), "ปิดแล้วไม่เหลือเครือข่าย โปรเซส หรือ mount ของ Docker")
        ok(x.run("cat /data/.plugins/docker/data/apps/two/data/bye") == "bye", "ปิดปลั๊กอินแล้วแอปได้สั่งปิดตัวเองเรียบร้อย"); x.close()
        on(v, ["หนัง"], pw="", mirror=f"http://10.0.2.2:{r.port}"); ready(v); until(lambda: hi(v, 8097) == "two", "เปิดใหม่ไม่ต้องใส่รหัสซ้ำ แอปที่เคยทำงานกลับมาเอง", 60)
        v.post("power", action="reboot"); v.wait_up(); v.post("login", password=PW); until(lambda: hi(v, 8097) == "two", "รีบูตแล้วแอปกลับมาเอง", 120)

        dk(v, "act", id="two", do="remove"); done(v, "two", "gone"); ok(app(v, "two") is None, "ลบแอปแล้วหาย แม้มีไฟล์ที่เป็นของ root"); x = Term(v, PW); ok(x.run("ls /data/.plugins/docker/data/apps") == "web", "โฟลเดอร์ของแอปหายจริง")
        n = dk(v, "prune", x=1)["freed"]; ok(n > 0, f"ล้างอิมเมจได้พื้นที่คืน {n}"); ok(int(x.run("cat /sys/fs/cgroup/plugin.docker/memory.max")) < 1700e6, "แอปใช้แรมได้ไม่หมดเครื่อง")
        x.close(); v.post("plugin/remove", name="docker"); x = Term(v, PW); ok(x.run("ls -A /data/.plugins").find("docker") < 0, "ถอนปลั๊กอินแล้วไม่เหลือข้อมูลค้าง"); ok("ใหม่" in v.smbc("หนัง", "ann", U, "ls")[1], "ไฟล์ในแชร์ยังอยู่")

    def dockernet(v):
        """พอร์ตของแอปเข้าได้เฉพาะในบ้าน แอปคนละตัวมองไม่เห็นกัน NAS ไม่กลายเป็นเราเตอร์ ใช้วงแลนจำลอง ต้องรันด้วย root"""
        v.mem = 2048; N = 78; me, nas, far = f"192.168.{N}.1", f"192.168.{N}.10", "8.8.9.9"; ip = lambda c, check=True: subprocess.run("ip " + c, shell=True, check=check, capture_output=True)
        with lan(v, N):
            r = Registry(me); mirror = f"http://{me}:{r.port}"; r.image("web:1", HI.format("$NAME", 80), ["80/tcp"]); r.image("host:1", "(" + HI.format("hidden", 9101) + ") & " + HI.format("host", 9100), ["9100/tcp"])
            r.image("echo:1", "exec nc -u -l -p 5353 -e cat", ["5353/udp"]); r.image("client:1", "sleep 100000")
            make(v, [v.disk("a", 3000)], ["sda"]); v.upload(tnp("docker"), path="plugin/upload"); on(v, mirror=mirror); ready(v)
            ip(f"addr add {far}/32 dev tnas{N}"); before = Term(v, PW); mods = before.run("ls /sys/module | grep -cE '^(ip_tables|br_netfilter)$'"); ok(mods == "0", "ไม่ได้โหลดโมดูลไฟร์วอลล์แบบเก่า"); before.close()
            def reach(port, src=None, to=nas):
                try: socket.create_connection((to, port), 3, (src, 0) if src else None).close(); return True
                except OSError: return False
            both = "services:\n  front:\n    image: web:1\n    environment: {NAME: %s}\n    ports: ['%d:80'%s]\n  back:\n    image: web:1\n    environment: {NAME: %s-back}\n"
            compose(v, "a", both % ("a", 8301, ", '127.0.0.1:8309:80'", "a")); compose(v, "b", both % ("b", 8302, "", "b")); done(v, "a"); done(v, "b")
            for p, w in ((8301, "a"), (8302, "b")): until(lambda: hi(v, p) == w, f"พอร์ต {p}", 20)
            ok(not reach(8301, far) and reach(8301), "คนนอกบ้านเข้าพอร์ตของแอปไม่ได้"); ok(not reach(8309), "พอร์ตที่แอปผูกกับ 127.0.0.1 ไม่เปิดออกมา")
            ip_of = lambda id, s: sh2(v, id, s, "hostname -i")
            def sh2(v, id, svc, cmd): return dk(v, "exec", id=next(x["id"] for x in app(v, id)["services"] if x["name"] == svc), cmd=cmd)["log"].strip()
            ok(sh2(v, "a", "front", "wget -qO- http://back/") == "a-back", "ส่วนต่าง ๆ ของแอปเดียวกันเรียกหากันด้วยชื่อได้"); ok(sh2(v, "a", "front", "nslookup back 2>&1 | grep -c Address") != "0", "DNS ในแอป")
            bb = ip_of("b", "back"); ok(re.fullmatch(r"172\.\d+\.\d+\.\d+", bb) and "a-back" not in sh2(v, "a", "front", f"wget -T 3 -qO- http://{bb}/ 2>&1") and "b-back" not in sh2(v, "a", "front", f"wget -T 3 -qO- http://{bb}/ 2>&1"), f"แอป a เข้าแอป b ที่ {bb} ไม่ได้")
            ok(sh2(v, "a", "front", f"wget -T 5 -qO- {mirror}/ping") == nas, "แอปออกไปข้างนอกในชื่อ IP ของ NAS")
            ip(f"route add 172.16.0.0/12 via {nas}"); ok(not reach(80, to=bb) and not reach(80, far, bb), "เข้า IP ภายในของแอปจากวงแลนโดยตรงไม่ได้"); ip("route del 172.16.0.0/12", False)
            s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(0x0800)); s.bind((f"tnas{N}", 0)); s.settimeout(.5); ip(f"route add 203.0.113.0/24 via {nas}"); q = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); t = time.time(); seen = 0
            while time.time() - t < 4:
                q.sendto(b"route-me", ("203.0.113.7", 9))
                try: seen += (f := s.recv(2000))[6:12] == bytes.fromhex("525400123456") and b"route-me" in f
                except socket.timeout: pass
            ip("route del 203.0.113.0/24", False); ok(seen == 0, "NAS ไม่ส่งต่อแพ็กเก็ตให้เครื่องอื่นในวงแลน")

            form(v, "hostnet", "host:1", host=True); form(v, "udp", "echo:1", ports=[dict(out=5353, **{"in": 5353}, proto="udp")]); done(v, "hostnet"); done(v, "udp"); until(lambda: hi(v, 9100) == "host", "network host", 20); ok(True, "แอปแบบ network host เปิดที่พอร์ตที่อิมเมจประกาศ")
            ok("hidden" in sh(v, "hostnet", "wget -qO- http://127.0.0.1:9101/") and not reach(9101), "พอร์ตที่ไม่ได้ประกาศยังปิดอยู่")
            q.settimeout(2); q.sendto(b"ping", (nas, 5353)); ok(q.recv(99) == b"ping", "พอร์ต UDP ใช้ได้"); q.close()
            dk(v, "act", id="hostnet", do="remove"); done(v, "hostnet", "gone"); form(v, "hostnet", "host:1", host=True, ports=[dict(out=0, **{"in": 9101}, proto="tcp")]); done(v, "hostnet"); until(lambda: hi(v, 9101) == "hidden", "พอร์ตที่บอกเองในแบบฟอร์ม", 20); ok(True, "เพิ่มพอร์ตของแอปแบบ network host เองได้")
            m = v.get("status"); print(f"  แรมทั้งระบบเมื่อเปิด 6 คอนเทนเนอร์ {m['mem_used'] / 1e6:.0f} MB", flush=True)
            ok(reach(80) and not reach(80, far) and v.smbc("docs", "ann", U, "ls")[0] == 0, "หน้าผู้ดูแลและ SMB ยังเป็นปกติ")
            v.post("plugin/save", name="docker", enabled=False, vpn=True, shares=[], settings=dict(tz="Asia/Bangkok", mirror=mirror)); until(lambda: view(v)["state"] == "off", "ปิด", 40); ok(not any(map(reach, (8301, 8302, 9100, 9101))), "ปิดปลั๊กอินแล้วทุกพอร์ตปิด")

    def dockerui(v):
        """หน้าปลั๊กอินในเบราว์เซอร์จริง ใช้วงแลนจำลองเพราะลิงก์ของแอปชี้ไปที่พอร์ตจริง"""
        v.mem = 2048
        with lan(v, 79):
            r = Registry("192.168.79.1"); r.image("web:1", "echo เริ่มแล้ว; " + HI.format("one", 80), ["80/tcp"]); make(v, [v.disk("a", 3000)], ["sda"]); v.upload(tnp("docker"), path="plugin/upload")
            on(v, mirror=f"http://192.168.79.1:{r.port}"); ready(v); v.post("plugin/remove", name="docker"); v.upload(tnp("docker"), path="plugin/upload"); shots = os.environ.get("SHOTS", v.work)
            v.post("plugin/save", name="docker", enabled=False, vpn=True, shares=[], settings=dict(tz="Asia/Bangkok", mirror=f"http://192.168.79.1:{r.port}"))
            n = subprocess.run(["node", os.path.join(ROOT, "test/docker_ui.js"), f"http://{v.addr}", PW, shots], capture_output=True, text=True, timeout=500)
            print(n.stdout, end="", flush=True); ok(n.returncode == 0, "หน้า Docker ในเบราว์เซอร์ " + n.stderr[-1500:])

    def dockerlinux(v):
        """ใช้ Docker ที่ Ubuntu มีอยู่แล้ว ของเดิมในเครื่องต้องไม่ถูกแตะ"""
        r = Registry(); r.image("web:1", "id -u:-g; mkdir -p /config /media/แอป; echo สวัสดี > /config/word; echo a > /media/แอป/a.txt; " + HI.format("one", 80), ["80/tcp"]); r.image("old:1", HI.format("old", 80), ["80/tcp"])
        v.mem = 2048; v.fwd = [8200, 8096, 8088]; v.start([v.disk("a", 900)]); web = lambda: json.dumps(v.get("status")["plugins"], ensure_ascii=False)
        v.sh(f"""echo '{{"registry-mirrors": ["http://10.0.2.2:{r.port}"]}}' > /etc/docker/daemon.json; systemctl restart docker; docker run -d --name old --restart always -p 8088:80 -l com.docker.compose.project=taken old:1; docker volume create keepme""")
        before = lambda: v.out("docker ps -a --format '{{.Names}} {{.Image}} {{.State}}' --filter name=old; docker volume ls -q; docker network ls --format '{{.Name}}' | sort; cat /etc/docker/daemon.json; iptables -S; stat -c '%U %a' /run/docker.sock"); was = before()
        v.sh("systemctl mask --now docker.socket docker containerd; rm -f /run/docker.sock"); v.install(); v.post("setup", password=PW); v.post("pool", disks=v.pick("sda"), confirm="sda"); v.post("user", name="ann", password=U)
        for n in ("docs", "หนัง"): v.post("share", name=n, users=[])
        v.upload(tnp("docker"), path="plugin/upload"); refuses("เปิดด้วยรหัสผิด", on, v, pw="wrong-password"); on(v, ["หนัง"])
        p = until(lambda: (p := view(v)).get("report") and p, "ปลั๊กอินเปิด", 60); ok(p["state"] == "running" and "ยังไม่มี Docker" in p["report"]["text"] and not dk(v, "state")["ready"], "เครื่องที่ไม่มี Docker: " + p["report"]["text"])
        v.sh("systemctl unmask docker.socket docker containerd; systemctl start docker"); s = ready(v, 60); ok(not s["own"] and [o["name"] for o in s["others"]] == ["old"], f"ติดตั้ง Docker แล้วใช้ได้เองโดยไม่ต้องเปิดปลั๊กอินใหม่ (Docker {s['version']}) และเห็นคอนเทนเนอร์เดิม")
        until(lambda: hi(v, 8088) == "old", "คอนเทนเนอร์เดิม", 30)

        try: form(v, "taken", "web:1"); e = ""
        except ValueError as x: e = str(x)
        ok("อยู่แล้ว" in e, "ไม่ทับโปรเจกต์ที่เจ้าของเครื่องมีอยู่: " + e)
        form(v, "web", "web:1", ports=[dict(out=8096, **{"in": 80}, proto="tcp")], folders=[dict(path="config", **{"in": "/config"}), dict(share="หนัง", **{"in": "/media"})]); e = done(v, "web"); until(lambda: hi(v, 8096) == "one", "เปิดแอป " + e, 20)
        d = "/srv/tinynas/.plugins/docker/data/apps/web"; ok(v.out(f"cat {d}/config/word") == "สวัสดี" and v.out("cat /srv/tinynas/หนัง/แอป/a.txt") == "a", "ข้อมูลของแอปและแชร์อยู่ใน NAS ถูกที่"); ok(sh(v, "web", "cat /config/word") == "สวัสดี", "รันคำสั่งในแอปได้")
        ok(v.out("ls /srv/tinynas") and v.sh("ls /data", check=False)[0] != 0, "ไม่มีโฟลเดอร์แปลกโผล่ในเครื่อง")
        rm = "cd แอป; del a.txt; ls"; v.smbc("หนัง", "ann", U, rm); a = v.out("ls /srv/tinynas/หนัง/แอป"); dk(v, "own", share="หนัง"); until(lambda: not dk(v, "job?id=" + urllib.parse.quote(" หนัง"))["busy"], "คืนสิทธิ์", 60); v.smbc("หนัง", "ann", U, rm); ok(a == "a.txt" and v.out("ls /srv/tinynas/หนัง/แอป") == "", "คืนสิทธิ์ไฟล์ในแชร์ได้")
        refuses("ล้างอิมเมจของเครื่องไม่ได้", dk, v, "prune", x=1); ok(until(lambda: view(v)["report"]["ports"] == ["8088/tcp", "8096/tcp"], "พอร์ต", 20), "เห็นพอร์ตที่เปิดอยู่")

        # VPN ของ NAS ใช้ชื่อการ์ด tailscale0: แอปเข้าถึงได้เมื่อผู้ดูแลอนุญาตเท่านั้น (จำลองการ์ดด้วย veth)
        v.sh("ip netns add far; ip link add tailscale0 type veth peer name t1 netns far; ip addr add 100.64.0.1/10 dev tailscale0; ip link set tailscale0 up; ip -n far addr add 100.64.0.2/10 dev t1; ip -n far link set t1 up")
        far = lambda p: v.sh(f"ip netns exec far timeout 4 bash -c 'exec 3<>/dev/tcp/100.64.0.1/{p}'", check=False)[0] == 0
        until(lambda: far(8096), "แอปเปิดผ่าน VPN", 15); ok(not far(22), "VPN ไม่พาไปถึงบริการอื่นของเครื่อง")
        on(v, ["หนัง"], pw="", vpn=False); until(lambda: view(v)["state"] == "running" and not far(8096), "ปิดการใช้ผ่าน VPN", 30); ok(hi(v, 8096) == "one" and not far(8088), "ปิด VPN ของปลั๊กอินแล้วเข้าแอปผ่าน VPN ไม่ได้ ในบ้านยังได้"); v.sh("ip link del tailscale0; ip netns del far")

        r.image("web:1", HI.format("two", 80), ["80/tcp"]); dk(v, "act", id="web", do="update"); done(v, "web"); until(lambda: hi(v, 8096) == "two", "อัปเดตแอป", 20)
        v.post("plugin/save", name="docker", enabled=False, vpn=True, shares=["หนัง"], settings=dict(tz="Asia/Bangkok")); until(lambda: view(v)["state"] == "off", "ปิด", 40); ok(hi(v, 8096) == "two", "ปิดปลั๊กอินแล้วแอปยังทำงาน เพราะเป็น Docker ของเครื่อง"); on(v, ["หนัง"], pw=""); ready(v)
        dk(v, "act", id="web", do="remove"); done(v, "web", "gone"); ok("web" not in v.out("ls /srv/tinynas/.plugins/docker/data/apps"), "ลบแอปแล้วโฟลเดอร์หาย"); v.sh("docker rmi web:1 >/dev/null 2>&1", check=False); ok(before() == was, "ของเดิมใน Docker ของเครื่องเหมือนก่อนติดตั้ง" + ("" if before() == was else ": " + before() + was))

        v.install("--no-web-update"); until(lambda: quiet(v.get, "state"), "กลับมา", 60); v.post("login", password=PW); p = until(lambda: (p := quiet(view, v)) and p["state"] != "starting" and p, "ปลั๊กอิน", 60)
        ok(p["state"] != "running" and "--no-web-update" in p["detail"], "เจ้าของเครื่องที่ใช้ --no-web-update ปิดทางนี้ด้วย: " + p["detail"]); refuses("เปิดใหม่ก็ไม่ได้", on, v, pw=PW)
        v.sh("sh /opt/tinynas/app/uninstall.sh"); ok(before() == was and hi(v, 8088) == "old", "ถอน TinyNAS แล้ว Docker ของเครื่องยังทำงาน")
    dockerlinux.release = "docker"

    suites.on, suites.ready = on, ready  # ชุด shipped10 ใช้ด้วย
    return dict(docker=docker, dockernet=dockernet, dockerui=dockerui, dockerlinux=dockerlinux)
