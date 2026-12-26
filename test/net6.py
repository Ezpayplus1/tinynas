"""ชุดทดสอบ IPv6: Ubuntu หนึ่งเครื่องเป็นเราเตอร์ที่แจกช่วงที่อยู่สาธารณะ ต่อสายแลนจำลองถึง NAS
คนในบ้านเข้าได้ คนบนอินเทอร์เน็ตเข้าไม่ได้ แม้ทุกเครื่องใช้ที่อยู่สาธารณะเหมือนกัน"""
import json, time, urllib.request
import plugins
from linux import Linux
from registry import Registry
from vm import free_port

RELAY = """import fcntl, os, select, socket, struct, sys
t = os.open("/dev/net/tun", os.O_RDWR); fcntl.ioctl(t, 0x400454ca, struct.pack("16sH", b"lan6", 0x1002))
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.bind(("", 7000)); to = ("10.0.2.2", int(sys.argv[1]))
while True:
    for f in select.select([t, s], [], [])[0]:
        if f is s: os.write(t, s.recv(2000))
        else: s.sendto(os.read(t, 2000), to)
"""

def network(*prefixes):
    return "[Match]\nName=lan6\n[Link]\nMTUBytes=1400\n[Network]\nIPv6SendRA=yes\n" + "".join(f"Address={p}1/64\n" for p in prefixes) + \
        "[IPv6SendRA]\nRouterLifetimeSec=1800\nEmitDNS=no\n" + "".join(f"[IPv6Prefix]\nPrefix={p}/64\nPreferredLifetimeSec=1800\nValidLifetimeSec=3600\n" for p in prefixes)

def suites(ok, refuses, make, put, fetch, blob, until, smb_ready, PW, U):
    def router(v):
        """คืนเราเตอร์ที่ต่อสายกับพอร์ตที่สองของ v แล้ว"""
        a, b = free_port(), free_port(); v.nic = ",ipv6=off"  # ไม่ให้เครือข่ายในตัวของ QEMU แจก IPv6 แข่ง
        v.extra = ["-netdev", f"socket,id=six,udp=127.0.0.1:{a},localaddr=127.0.0.1:{b}", "-device", "e1000e,netdev=six"]
        r = Linux(v.work + "/router"); r.start(); r._ask(f"hostfwd_add udp:127.0.0.1:{a}-:7000")
        r.sh(f"cat > /root/relay.py <<'X'\n{RELAY}X\nsystemd-run -q --unit relay python3 /root/relay.py {b}; ip addr add 2001:db8:bad::1/128 dev lo")
        return r

    def announce(r, *prefixes):
        r.sh(f"cat > /etc/systemd/network/lan6.network <<'X'\n{network(*prefixes)}X\nchmod 644 /etc/systemd/network/lan6.network; networkctl reload; networkctl reconfigure lan6; sysctl -qw net.ipv6.conf.all.forwarding=1")  # ไม่เปิดส่งต่อ = ประกาศว่าไม่ใช่เราเตอร์ NAS จะถอดเส้นทางออก

    def opens(r, ip, port, src="", ns=""):
        return r.sh(f"{ns} python3 -c \"import socket; s = socket.socket(socket.AF_INET6); s.settimeout(4); s.bind(('{src}' or '::', 0)); s.connect(('{ip}', {port}))\"", check=False)[0] == 0

    def pings(r, ip, src):
        return r.sh(f"""python3 -c "import socket; s = socket.socket(socket.AF_INET6, socket.SOCK_RAW, 58); s.settimeout(5); s.bind(('{src}', 0)); s.sendto(bytes([128, 0, 0, 0, 7, 7, 0, 1]), ('{ip}', 0))
while s.recv(99)[:1] != bytes([129]): pass" """, check=False)[0] == 0

    def ipv6(v):
        r = router(v)
        try:
            announce(r, "2001:db8:1::", "fd00:1::"); v.fwd = [8080, 8200]; v.mem = 2048
            d = v.disk("a", 3000); make(v, [d], ["sda"]); f, h = blob(v.work, 5)
            mine = lambda p: next((x for x in v.get("status")["ips6"] if x.startswith(p)), None)
            g = until(lambda: mine("2001:db8:1:"), "ได้ที่อยู่สาธารณะจากเราเตอร์"); u = until(lambda: mine("fd00:1:"), "ได้ที่อยู่ในบ้าน")
            ok(True, f"เคอร์เนลตั้ง IPv6 ให้เอง: {g} และ {u}")
            until(lambda: opens(r, g, 80), "คนในบ้านเปิดหน้าเว็บผ่าน IPv6 สาธารณะได้", 20)
            got = {f"{n}:{p}": opens(r, a, p) for n, a in (("สาธารณะ", g), ("ในบ้าน", u)) for p in (80, 445)}
            ok(all(got.values()) and not opens(r, g, 443), f"เว็บและ SMB เปิดครบทั้งสองที่อยู่ ส่วน HTTPS เปิดเฉพาะทาง VPN เหมือน IPv4 {got}")
            ok('"fatal"' in r.out(f"curl -gsS -m 20 http://[{g}]/api/state"), "หน้าเว็บตอบชื่อที่เป็น IPv6")
            bad = "2001:db8:bad::1"; ok(pings(r, g, bad), "เส้นทางจากอินเทอร์เน็ตถึง NAS ใช้ได้จริง (ping ถึง)")
            ok(not any(opens(r, g, p, bad) for p in (80, 443, 445)), "คนบนอินเทอร์เน็ตเข้าไม่ได้ทั้งเว็บและ SMB")
            v.smb = r_tunnel(r, g, 445); put(v, "docs", f"put {f} big.bin"); ok(fetch(v, "docs", "big.bin") == h, "รับส่งไฟล์ SMB ผ่าน IPv6 ถูกต้อง"); r.unforward()
            v.upload(plugins.tnp("web"), path="plugin/upload")
            v.post("plugin/save", name="web", enabled=True, vpn=True, shares=[], settings={"site": "docs"})
            until(lambda: opens(r, g, 8080), "พอร์ตของปลั๊กอินเปิดบน IPv6", 40); ok(not opens(r, g, 8080, bad), "พอร์ตของปลั๊กอินก็ปิดจากอินเทอร์เน็ต")
            reg = Registry(); reg.image("web:1", "exec httpd -f -p 80 -h /bin", ["80/tcp"]); v.upload(plugins.tnp("docker"), path="plugin/upload")
            v.post("plugin/save", name="docker", enabled=True, vpn=True, shares=[], settings={"tz": "UTC", "mirror": f"http://10.0.2.2:{reg.port}"}, password=PW)
            def dk(path, body=None):
                q = urllib.request.Request(f"http://127.0.0.1:{v.ports[8200]}/api/{path}", body and json.dumps(body).encode(), {"Cookie": v.cookie, "Content-Type": "application/json"})
                try: return json.load(urllib.request.urlopen(q, timeout=60))
                except urllib.error.HTTPError as e: return {"error": e.read().decode()}
                except OSError: return {}
            until(lambda: dk("state").get("ready"), "Docker", 120); ok(dk("app", dict(create=True, id="web", image="web:1", ports=[{"out": 8301, "in": 80, "proto": "tcp"}])).get("ok"), "เปิดแอปใน Docker")
            until(lambda: (a := dk("state")["apps"]) and not a[0]["job"]["busy"], "เปิดแอป", 90)
            until(lambda: opens(r, g, 8301), "พอร์ตของแอปใน Docker เปิดบน IPv6", 90); ok(not opens(r, g, 8301, bad), "พอร์ตของแอปใน Docker ก็ปิดจากอินเทอร์เน็ต")
            announce(r, "2001:db8:2::"); g2 = until(lambda: mine("2001:db8:2:"), "ผู้ให้บริการเปลี่ยนช่วงที่อยู่", 60)
            until(lambda: opens(r, g2, 80), "ไฟร์วอลล์ตามช่วงใหม่เอง", 20); ok(not opens(r, g2, 80, bad), "ช่วงใหม่ก็ยังปิดจากอินเทอร์เน็ต")
        finally: r.kill()

    def r_tunnel(r, ip, port):
        import socket, subprocess
        p = free_port(); r.fw = subprocess.Popen(r._ssh("ssh", "-p") + ["-N", "-L", f"127.0.0.1:{p}:[{ip}]:{port}", "somchai@127.0.0.1"])
        for _ in range(40):
            try: socket.create_connection(("127.0.0.1", p), 1).close(); return p
            except OSError: time.sleep(.5)
        raise AssertionError("ssh -L ไม่ขึ้น")

    def ipv6linux(v):
        v.start([v.disk("a", 700)]); v.sh("""ip netns add six; ip link add o0 type veth peer name o1 netns six; ip addr add 2001:db8:1::1/64 dev o0 nodad; ip link set o0 up
ip -n six addr add 2001:db8:1::2/64 dev o1 nodad; ip -n six addr add 2001:db8:bad::1/128 dev o1 nodad; ip -n six link set lo up; ip -n six link set o1 up; ip -6 route add 2001:db8:bad::/48 via 2001:db8:1::2
ip addr add 10.77.0.1/24 dev o0; ip route add default via 10.77.0.2 dev o0 metric 5000; systemd-run -q --unit other python3 -m http.server --bind :: 9000""")
        v.install(); v.post("setup", password=PW); ns, bad, g = "ip netns exec six", "2001:db8:bad::1", "2001:db8:1::1"; make_(v)
        until(lambda: opens(v, g, 80, ns=ns), "คนในบ้านเปิดหน้าเว็บผ่าน IPv6 ได้", 30); ok(opens(v, g, 445, ns=ns), "SMB เปิดบน IPv6")
        ok(opens(v, g, 9000, bad, ns), "โปรแกรมเดิมของเครื่องยังเปิดให้คนนอกเหมือนเดิม"); ok(not opens(v, g, 80, bad, ns) and not opens(v, g, 445, bad, ns), "แต่ NAS ไม่เปิดให้คนนอก")
        v.sh("ip addr del 2001:db8:1::1/64 dev o0; ip addr add 2001:db8:2::1/64 dev o0 nodad; ip -n six addr add 2001:db8:2::2/64 dev o1 nodad")
        until(lambda: opens(v, "2001:db8:2::1", 80, ns=ns), "ช่วงที่อยู่เปลี่ยน ไฟร์วอลล์ตามเอง", 30)

    def make_(v):
        v.post("pool", disks=v.pick("sda"), confirm="sda"); v.post("user", name="ann", password=U); v.post("share", name="docs", users=[])

    ipv6linux.release = "noble"
    return {"ipv6": ipv6, "ipv6linux": ipv6linux}
