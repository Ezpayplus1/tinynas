"""Suites for the Docker plugin: docker (apps, files, updates, deleting), dockernet (ports, network), dockerlinux (Ubuntu's Docker)"""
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
        try: return until(lambda: (s := quiet(dk, v, "state")) and s["ready"] and s, "dockerd ready", limit)
        except AssertionError: print(json.dumps(view(v), ensure_ascii=False), plog(v), flush=True); raise
    def app(v, id): return next((a for a in dk(v, "state")["apps"] if a["id"] == id), None)
    def done(v, id, state="running", limit=90):
        """waits for the job to end and returns its error, if any"""
        a = until(lambda: (a := app(v, id)) is None and dict(job=None, state="gone") or (not (a["job"] or {}).get("busy") and a), f"the job of {id}", limit)
        if state: ok(a["state"] == state, f"{id} {state}" + ("" if a["state"] == state else ": " + json.dumps(a, ensure_ascii=False) + json.dumps(dk(v, "job?id=" + id), ensure_ascii=False)))
        return (a["job"] or {}).get("error", "")
    def compose(v, id, text, env="", create=True): dk(v, "app", id=id, compose=text, env_file=env, manual=True, create=create)
    def form(v, id, image, **k): dk(v, "app", id=id, image=image, create=True, **k)
    def sh(v, id, cmd): s = app(v, id)["services"]; return dk(v, "exec", id=s[0]["id"], cmd=cmd)["log"].strip()

    def docker(v):
        """Apps in TinyNAS OS from installing to deleting"""
        r = Registry(); r.image("web:1", 'id -u:-g; env | grep -E "TZ|PUID|WORD" | sort; echo "$WORD" > /config/word; mkdir -p /media/แอป; echo a > /media/แอป/a.txt; date +%z; ' + HI.format("one", 80), ["80/tcp"])
        r.image("hold:1", "trap 'echo bye > /data/bye; exit' TERM; echo x > /data/x; while :; do sleep 1; done"); r.image("crash:1", "echo broken; sleep 1; exit 3")
        v.mem = 2048; v.fwd = [8200, 8096, 8097]; a = v.disk("a", 3000); make(v, [a], ["sda"]); v.post("share", name="หนัง", users=[]); v.post("share", name="ลับ", users=["ann"]); smb_ready(v)
        base = v.get("status")["mem_used"] / 1e6; v.upload(tnp("docker"), path="plugin/upload"); p = view(v)
        ok(p["need_pass"] and p["state"] == "off" and "docker" in p["perms"], "after installing it is off, and needs the password: " + " / ".join(p["perms"]))
        refuses("turning it on without the password", on, v, pw=""); refuses("turning it on with a wrong password", on, v, pw="wrong-password"); t = time.time()
        on(v, ["หนัง"], mirror=f"http://10.0.2.2:{r.port}"); s = ready(v); print(f"  dockerd ready in {time.time() - t:.0f} seconds, memory {base:.0f} -> {v.get('status')['mem_used'] / 1e6:.0f} MB", flush=True)
        ok(s["own"] and s["version"].startswith("29.") and s["shares"] == ["หนัง"] and s["apps"] == s["others"] == [], "Docker " + s["version"]); ok(raw(v, 8200, "/api/state", cookie=False)[0] == 401, "only the admin can open the Docker page")
        ok(raw(v, 8200, "/api/act", dict(id="x", do="start"), Origin="http://127.0.0.1:1")[0] == 403, "another website can't act as the admin")

        form(v, "web", "web:1", ports=[dict(out=8096, **{"in": 80}, proto="tcp")], env=[dict(key="WORD", value='a"$HOME ก: #')],
             folders=[dict(path="config", **{"in": "/config"}), dict(share="หนัง", **{"in": "/media"})]); done(v, "web")
        until(lambda: hi(v, 8096) == "one", "opening the app on port 8096", 20); ok(app(v, "web")["links"] == [8096], "an app from the form opens on port 8096")
        l = dk(v, "logs?id=" + app(v, "web")["services"][0]["id"])["log"]; ok("TZ=Asia/Bangkok" in l and "PUID=" in l and 'WORD=a"$HOME ก: #' in l, "the variable reaches the app exactly as typed"); ok(sh(v, "web", "cat /config/word") == 'a"$HOME ก: #', "commands can be run in the app")
        rm = "cd แอป; del a.txt; ls"; r0 = v.smbc("หนัง", "ann", U, rm)[1]; ok("a.txt" in v.smbc("หนัง", "ann", U, "cd แอป; ls")[1], "files the app writes in a share are visible over SMB")
        dk(v, "own", share="หนัง"); until(lambda: not dk(v, "job?id=" + urllib.parse.quote(" หนัง"))["busy"], "fixing ownership", 60); r1 = v.smbc("หนัง", "ann", U, rm)[1]
        ok("a.txt" in r0 and "a.txt" not in r1, "root's files in the share can't be deleted until ownership is fixed")
        ok("DENIED" not in v.smbc("หนัง", "ann", U, "mkdir ใหม่")[1], "the share is still writable after fixing ownership")

        bad = lambda what, src, word: ok(word in (raised(v, src) or ""), what)
        def raised(v, src):
            try: compose(v, "nope", f"services:\n  a:\n    image: web:1\n    volumes: ['{src}:/x']\n")
            except ValueError as e: return str(e)
        bad("a folder the NAS doesn't have is refused, and it tells what to do", "/opt/x", "./"); bad("a share that isn't allowed", "${SHARES}/ลับ", "ลับ"); bad("Docker's own data", "/data/docker", "./"); bad("out of the app folder", "../web", "./")
        try: compose(v, "nope", "services:\n  a: [1]\n"); e = ""
        except ValueError as x: e = str(x)
        ok("compose" in e and app(v, "nope") is None, "a malformed compose file: " + e.replace("\n", " ")[:160])

        r.image("web:1", HI.format("two", 80), ["80/tcp"]); dk(v, "act", id="web", do="restart"); done(v, "web"); until(lambda: hi(v, 8096) == "one", "a restart keeps the same version", 20)
        dk(v, "act", id="web", do="update"); done(v, "web"); until(lambda: hi(v, 8096) == "two", "an update brings the new version", 20); ok(sh(v, "web", "cat /config/word") == 'a"$HOME ก: #', "the app's data is still there after the update")
        dk(v, "act", id="web", do="stop"); done(v, "web", "stopped"); ok(hi(v, 8096) == "", "the port closes when stopped"); dk(v, "act", id="web", do="start"); done(v, "web")

        c = dk(v, "app?id=web"); compose(v, "web", c["compose"].replace("8096:80", "80:80"), create=False); e = done(v, "web", None); ok("Another program is using this port" in e, "a port the system uses: " + e[:140]); ok(v.get("status")["plugins"], "the admin page still opens")
        compose(v, "web", c["compose"].replace("8096:80", "8097:80"), create=False); done(v, "web"); until(lambda: hi(v, 8097) == "two", "works after changing the port", 20)
        compose(v, "two", "services:\n  crash:\n    image: crash:1\n    restart: always\n  hold:\n    image: hold:1\n    init: true\n    volumes: ['./data:/data', 'vol:/v', '/etc/localtime:/etc/localtime:ro']\nvolumes: {vol: {}}\n"); e = done(v, "two", None); ok(e == "", "an app with two parts " + e)
        p = until(lambda: (p := view(v))["report"]["level"] == "warn" and p, "an app that keeps crashing gets a warning", 30); ok("two-crash" in p["report"]["text"], "the admin page tells which app has a problem: " + p["report"]["text"])
        cid = next(s["id"] for s in app(v, "two")["services"] if s["name"] == "hold"); ok(dk(v, "exec", id=cid, cmd="date +%z")["log"].strip() == "+0700", "an app that binds /etc/localtime gets the NAS time zone")

        t = time.time(); v.post("plugin/save", name="docker", enabled=False, vpn=True, shares=["หนัง"], settings=dict(tz="Asia/Bangkok", mirror=f"http://10.0.2.2:{r.port}")); until(lambda: view(v)["state"] == "off", "turning the plugin off", 40); print(f"  off in {time.time() - t:.0f} seconds", flush=True)
        x = Term(v, PW); ok("br-" not in x.run("ip link") and x.run("cat /proc/sys/net/ipv4/ip_forward") == "0" and x.run("ps | grep -c '[d]ockerd'") == "0" and "docker" not in x.run("ls /sys/fs/cgroup; grep -E 'overlay|nsfs' /proc/mounts"), "after turning it off no Docker network, process or mount is left")
        ok(x.run("cat /data/.plugins/docker/data/apps/two/data/bye") == "bye", "turning the plugin off let the app shut down properly"); x.close()
        on(v, ["หนัง"], pw="", mirror=f"http://10.0.2.2:{r.port}"); ready(v); until(lambda: hi(v, 8097) == "two", "turning it on again needs no password, and the running apps come back", 60)
        v.post("power", action="reboot"); v.wait_up(); v.post("login", password=PW); until(lambda: hi(v, 8097) == "two", "after a reboot the apps come back", 120)

        dk(v, "act", id="two", do="remove"); done(v, "two", "gone"); ok(app(v, "two") is None, "a deleted app is gone, even with files that belong to root"); x = Term(v, PW); ok(x.run("ls /data/.plugins/docker/data/apps") == "web", "the app's folder is really gone")
        n = dk(v, "prune", x=1)["freed"]; ok(n > 0, f"cleaning up images gives space back {n}"); ok(int(x.run("cat /sys/fs/cgroup/plugin.docker/memory.max")) < 1700e6, "an app can't use up all the memory")
        x.close(); v.post("plugin/remove", name="docker"); x = Term(v, PW); ok(x.run("ls -A /data/.plugins").find("docker") < 0, "removing the plugin leaves no data behind"); ok("ใหม่" in v.smbc("หนัง", "ann", U, "ls")[1], "files in the share are still there")

    def dockernet(v):
        """App ports only open at home, apps can't see each other, and the NAS doesn't become a router. Uses a simulated LAN, must run as root"""
        v.mem = 2048; N = 78; me, nas, far = f"192.168.{N}.1", f"192.168.{N}.10", "8.8.9.9"; ip = lambda c, check=True: subprocess.run("ip " + c, shell=True, check=check, capture_output=True)
        with lan(v, N):
            r = Registry(me); mirror = f"http://{me}:{r.port}"; r.image("web:1", HI.format("$NAME", 80), ["80/tcp"]); r.image("host:1", "(" + HI.format("hidden", 9101) + ") & " + HI.format("host", 9100), ["9100/tcp"])
            r.image("echo:1", "exec nc -u -l -p 5353 -e cat", ["5353/udp"]); r.image("client:1", "sleep 100000")
            make(v, [v.disk("a", 3000)], ["sda"]); v.upload(tnp("docker"), path="plugin/upload"); on(v, mirror=mirror); ready(v)
            ip(f"addr add {far}/32 dev tnas{N}"); before = Term(v, PW); mods = before.run("ls /sys/module | grep -cE '^(ip_tables|br_netfilter)$'"); ok(mods == "0", "the old firewall modules aren't loaded"); before.close()
            def reach(port, src=None, to=nas):
                try: socket.create_connection((to, port), 3, (src, 0) if src else None).close(); return True
                except OSError: return False
            both = "services:\n  front:\n    image: web:1\n    environment: {NAME: %s}\n    ports: ['%d:80'%s]\n  back:\n    image: web:1\n    environment: {NAME: %s-back}\n"
            compose(v, "a", both % ("a", 8301, ", '127.0.0.1:8309:80'", "a")); compose(v, "b", both % ("b", 8302, "", "b")); done(v, "a"); done(v, "b")
            for p, w in ((8301, "a"), (8302, "b")): until(lambda: hi(v, p) == w, f"port {p}", 20)
            ok(not reach(8301, far) and reach(8301), "strangers can't reach app ports"); ok(not reach(8309), "a port bound to 127.0.0.1 isn't opened")
            ip_of = lambda id, s: sh2(v, id, s, "hostname -i")
            def sh2(v, id, svc, cmd): return dk(v, "exec", id=next(x["id"] for x in app(v, id)["services"] if x["name"] == svc), cmd=cmd)["log"].strip()
            ok(sh2(v, "a", "front", "wget -qO- http://back/") == "a-back", "parts of the same app find each other by name"); ok(sh2(v, "a", "front", "nslookup back 2>&1 | grep -c Address") != "0", "DNS in the app")
            bb = ip_of("b", "back"); ok(re.fullmatch(r"172\.\d+\.\d+\.\d+", bb) and "a-back" not in sh2(v, "a", "front", f"wget -T 3 -qO- http://{bb}/ 2>&1") and "b-back" not in sh2(v, "a", "front", f"wget -T 3 -qO- http://{bb}/ 2>&1"), f"app a can't reach app b at {bb} ")
            ok(sh2(v, "a", "front", f"wget -T 5 -qO- {mirror}/ping") == nas, "apps go out with the NAS IP")
            ip(f"route add 172.16.0.0/12 via {nas}"); ok(not reach(80, to=bb) and not reach(80, far, bb), "the app's internal IP can't be reached directly from the LAN"); ip("route del 172.16.0.0/12", False)
            s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW, socket.htons(0x0800)); s.bind((f"tnas{N}", 0)); s.settimeout(.5); ip(f"route add 203.0.113.0/24 via {nas}"); q = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); t = time.time(); seen = 0
            while time.time() - t < 4:
                q.sendto(b"route-me", ("203.0.113.7", 9))
                try: seen += (f := s.recv(2000))[6:12] == bytes.fromhex("525400123456") and b"route-me" in f
                except socket.timeout: pass
            ip("route del 203.0.113.0/24", False); ok(seen == 0, "the NAS doesn't forward packets for other machines on the LAN")

            form(v, "hostnet", "host:1", host=True); form(v, "udp", "echo:1", ports=[dict(out=5353, **{"in": 5353}, proto="udp")]); done(v, "hostnet"); done(v, "udp"); until(lambda: hi(v, 9100) == "host", "network host", 20); ok(True, "an app with network host opens the port its image declares")
            ok("hidden" in sh(v, "hostnet", "wget -qO- http://127.0.0.1:9101/") and not reach(9101), "a port that wasn't declared stays closed")
            q.settimeout(2); q.sendto(b"ping", (nas, 5353)); ok(q.recv(99) == b"ping", "UDP ports work"); q.close()
            dk(v, "act", id="hostnet", do="remove"); done(v, "hostnet", "gone"); form(v, "hostnet", "host:1", host=True, ports=[dict(out=0, **{"in": 9101}, proto="tcp")]); done(v, "hostnet"); until(lambda: hi(v, 9101) == "hidden", "a port entered in the form", 20); ok(True, "ports can be added to an app with network host")
            m = v.get("status"); print(f"  memory of the whole system with 6 containers {m['mem_used'] / 1e6:.0f} MB", flush=True)
            ok(reach(80) and not reach(80, far) and v.smbc("docs", "ann", U, "ls")[0] == 0, "the admin page and SMB are still fine")
            v.post("plugin/save", name="docker", enabled=False, vpn=True, shares=[], settings=dict(tz="Asia/Bangkok", mirror=mirror)); until(lambda: view(v)["state"] == "off", "off", 40); ok(not any(map(reach, (8301, 8302, 9100, 9101))), "turning the plugin off closes every port")

    def dockerui(v):
        """The plugin page in a real browser, on a simulated LAN because app links point to real ports"""
        v.mem = 2048
        with lan(v, 79):
            r = Registry("192.168.79.1"); r.image("web:1", "echo started; " + HI.format("one", 80), ["80/tcp"]); make(v, [v.disk("a", 3000)], ["sda"]); v.upload(tnp("docker"), path="plugin/upload")
            on(v, mirror=f"http://192.168.79.1:{r.port}"); ready(v); v.post("plugin/remove", name="docker"); v.upload(tnp("docker"), path="plugin/upload"); shots = os.environ.get("SHOTS", v.work)
            v.post("plugin/save", name="docker", enabled=False, vpn=True, shares=[], settings=dict(tz="Asia/Bangkok", mirror=f"http://192.168.79.1:{r.port}"))
            n = subprocess.run(["node", os.path.join(ROOT, "test/docker_ui.js"), f"http://{v.addr}", PW, shots], capture_output=True, text=True, timeout=500)
            print(n.stdout, end="", flush=True); ok(n.returncode == 0, "the Docker page in the browser " + n.stderr[-1500:])

    def dockerlinux(v):
        """Uses the Docker Ubuntu already has. What was there must not be touched"""
        r = Registry(); r.image("web:1", "id -u:-g; mkdir -p /config /media/แอป; echo สวัสดี > /config/word; echo a > /media/แอป/a.txt; " + HI.format("one", 80), ["80/tcp"]); r.image("old:1", HI.format("old", 80), ["80/tcp"])
        v.mem = 2048; v.fwd = [8200, 8096, 8088]; v.start([v.disk("a", 900)]); web = lambda: json.dumps(v.get("status")["plugins"], ensure_ascii=False)
        v.sh(f"""echo '{{"registry-mirrors": ["http://10.0.2.2:{r.port}"]}}' > /etc/docker/daemon.json; systemctl restart docker; docker run -d --name old --restart always -p 8088:80 -l com.docker.compose.project=taken old:1; docker volume create keepme""")
        before = lambda: v.out("docker ps -a --format '{{.Names}} {{.Image}} {{.State}}' --filter name=old; docker volume ls -q; docker network ls --format '{{.Name}}' | sort; cat /etc/docker/daemon.json; iptables -S; stat -c '%U %a' /run/docker.sock"); was = before()
        v.sh("systemctl mask --now docker.socket docker containerd; rm -f /run/docker.sock"); v.install(); v.post("setup", password=PW); v.post("pool", disks=v.pick("sda"), confirm="sda"); v.post("user", name="ann", password=U)
        for n in ("docs", "หนัง"): v.post("share", name=n, users=[])
        v.upload(tnp("docker"), path="plugin/upload"); refuses("turning it on with a wrong password", on, v, pw="wrong-password"); on(v, ["หนัง"])
        p = until(lambda: (p := view(v)).get("report") and p, "plugin on", 60); ok(p["state"] == "running" and "has no Docker yet" in p["report"]["text"] and not dk(v, "state")["ready"], "a machine without Docker: " + p["report"]["text"])
        v.sh("systemctl unmask docker.socket docker containerd; systemctl start docker"); s = ready(v, 60); ok(not s["own"] and [o["name"] for o in s["others"]] == ["old"], f"works by itself after installing Docker, without turning the plugin on again (Docker {s['version']}) and sees the existing container")
        until(lambda: hi(v, 8088) == "old", "the existing container", 30)

        try: form(v, "taken", "web:1"); e = ""
        except ValueError as x: e = str(x)
        ok("already has a project" in e, "the owner's own project isn't overwritten: " + e)
        form(v, "web", "web:1", ports=[dict(out=8096, **{"in": 80}, proto="tcp")], folders=[dict(path="config", **{"in": "/config"}), dict(share="หนัง", **{"in": "/media"})]); e = done(v, "web"); until(lambda: hi(v, 8096) == "one", "opening the app " + e, 20)
        d = "/srv/tinynas/.plugins/docker/data/apps/web"; ok(v.out(f"cat {d}/config/word") == "สวัสดี" and v.out("cat /srv/tinynas/หนัง/แอป/a.txt") == "a", "app data and shares are in the right place on the NAS"); ok(sh(v, "web", "cat /config/word") == "สวัสดี", "commands can be run in the app")
        ok(v.out("ls /srv/tinynas") and v.sh("ls /data", check=False)[0] != 0, "no strange folder appeared on the machine")
        rm = "cd แอป; del a.txt; ls"; v.smbc("หนัง", "ann", U, rm); a = v.out("ls /srv/tinynas/หนัง/แอป"); dk(v, "own", share="หนัง"); until(lambda: not dk(v, "job?id=" + urllib.parse.quote(" หนัง"))["busy"], "fixing ownership", 60); v.smbc("หนัง", "ann", U, rm); ok(a == "a.txt" and v.out("ls /srv/tinynas/หนัง/แอป") == "", "ownership of files in shares can be fixed")
        refuses("the machine's images can't be cleaned up", dk, v, "prune", x=1); ok(until(lambda: view(v)["report"]["ports"] == ["8088/tcp", "8096/tcp"], "port", 20), "sees the open ports")

        # the NAS VPN uses the card name tailscale0: apps can only be reached if the admin allows it (the card is simulated with veth)
        v.sh("ip netns add far; ip link add tailscale0 type veth peer name t1 netns far; ip addr add 100.64.0.1/10 dev tailscale0; ip link set tailscale0 up; ip -n far addr add 100.64.0.2/10 dev t1; ip -n far link set t1 up")
        far = lambda p: v.sh(f"ip netns exec far timeout 4 bash -c 'exec 3<>/dev/tcp/100.64.0.1/{p}'", check=False)[0] == 0
        until(lambda: far(8096), "the app opens over VPN", 15); ok(not far(22), "VPN doesn't lead to other services of the machine")
        on(v, ["หนัง"], pw="", vpn=False); until(lambda: view(v)["state"] == "running" and not far(8096), "turning VPN use off", 30); ok(hi(v, 8096) == "one" and not far(8088), "with VPN off for the plugin the app can't be opened over VPN, at home it still can"); v.sh("ip link del tailscale0; ip netns del far")

        r.image("web:1", HI.format("two", 80), ["80/tcp"]); dk(v, "act", id="web", do="update"); done(v, "web"); until(lambda: hi(v, 8096) == "two", "updating the app", 20)
        v.post("plugin/save", name="docker", enabled=False, vpn=True, shares=["หนัง"], settings=dict(tz="Asia/Bangkok")); until(lambda: view(v)["state"] == "off", "off", 40); ok(hi(v, 8096) == "two", "with the plugin off the apps keep running, because it is the machine's Docker"); on(v, ["หนัง"], pw=""); ready(v)
        dk(v, "act", id="web", do="remove"); done(v, "web", "gone"); ok("web" not in v.out("ls /srv/tinynas/.plugins/docker/data/apps"), "a deleted app's folder is gone"); v.sh("docker rmi web:1 >/dev/null 2>&1", check=False); ok(before() == was, "what was in the machine's Docker is the same as before installing" + ("" if before() == was else ": " + before() + was))

        v.install("--no-web-update"); until(lambda: quiet(v.get, "state"), "back", 60); v.post("login", password=PW); p = until(lambda: (p := quiet(view, v)) and p["state"] != "starting" and p, "plugin", 60)
        ok(p["state"] != "running" and "--no-web-update" in p["detail"], "--no-web-update by the machine's owner closes this way too: " + p["detail"]); refuses("and it can't be turned on again", on, v, pw=PW)
        v.sh("sh /opt/tinynas/app/uninstall.sh"); ok(before() == was and hi(v, 8088) == "old", "after uninstalling TinyNAS the machine's Docker still works")
    dockerlinux.release = "docker"

    suites.on, suites.ready = on, ready  # also used by the shipped10 suite
    return dict(docker=docker, dockernet=dockernet, dockerui=dockerui, dockerlinux=dockerlinux)
