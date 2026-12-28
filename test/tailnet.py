"""Fake VPN on this machine: Headscale + DERP + tailscaled clients (userspace mode)
Needs .cache/hs/headscale and .cache/tsbin/{tailscaled,tailscale,derper}  Needs root to add the IP 10.0.2.2 to lo"""
import fcntl, json, os, re, socket, struct, subprocess, threading, time
from vm import ROOT, free_port

HS, BIN = os.path.join(ROOT, ".cache/hs/headscale"), os.path.join(ROOT, ".cache/tsbin/")
HOST = "10.0.2.2"  # the host's address as seen from the VM

def add_lo_addr():
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:
        fcntl.ioctl(s, 0x8916, struct.pack("16sH2s4s8x", b"lo:tn", socket.AF_INET, b"\0\0", socket.inet_aton(HOST)))
        fcntl.ioctl(s, 0x891c, struct.pack("16sH2s4s8x", b"lo:tn", socket.AF_INET, b"\0\0", socket.inet_aton("255.255.255.255")))

class Tailnet:
    def __init__(self, work):
        add_lo_addr(); os.makedirs(work); self.w, self.ps = work, []
        self.port, self.derp, self.stun = free_port(), free_port(), free_port()
        self.url = f"http://{HOST}:{self.port}"
        log = open(work + "/derper.log", "w")
        self.ps.append(subprocess.Popen([BIN + "derper", "-a", f":{self.derp}", "-http-port", "-1", "-stun-port", str(self.stun), "-hostname", HOST,
                                         "-certmode", "manual", "-certdir", work, "-c", work + "/derper.json"], stdout=log, stderr=log))
        for _ in range(50):
            m = re.search(r"sha256-raw:[0-9a-f]+", open(work + "/derper.log").read())
            if m: break
            time.sleep(.2)
        with open(work + "/derp.yaml", "w") as f:
            f.write(f"""regions:
  900:
    regionid: 900
    regioncode: t
    regionname: t
    nodes:
      - {{name: t, regionid: 900, hostname: {HOST}, ipv4: {HOST}, derpport: {self.derp}, stunport: {self.stun}, certname: "{m.group(0)}"}}
""")
        with open(work + "/hs.yaml", "w") as f:
            f.write(f"""server_url: {self.url}
listen_addr: 0.0.0.0:{self.port}
metrics_listen_addr: 127.0.0.1:0
grpc_listen_addr: 127.0.0.1:{free_port()}
noise: {{private_key_path: {work}/noise.key}}
prefixes: {{v4: 100.64.0.0/10, allocation: sequential}}
derp: {{server: {{enabled: false}}, urls: [], paths: [{work}/derp.yaml], auto_update_enabled: false}}
disable_check_updates: true
database: {{type: sqlite, sqlite: {{path: {work}/db.sqlite}}}}
dns: {{magic_dns: true, base_domain: tail.test, override_local_dns: false}}
unix_socket: {work}/hs.sock
logtail: {{enabled: false}}
policy: {{mode: database}}
""")
        log = open(work + "/hs.log", "w")
        self.ps.append(subprocess.Popen([HS, "-c", work + "/hs.yaml", "serve"], stdout=log, stderr=log))
        for _ in range(60):
            if os.path.exists(work + "/hs.sock"): break
            time.sleep(.2)
        self.uid = self.hs("users", "create", "home")["id"]
        self.client()

    def hs(self, *a):
        r = subprocess.run([HS, "-c", self.w + "/hs.yaml", "--force", "-o", "json", *a], capture_output=True, text=True)
        if r.returncode: raise Exception(f"headscale {a}: {r.stdout}{r.stderr}")
        return json.loads(r.stdout) if r.stdout.strip() else None

    def allow_funnel(self, on=True):
        """Stands in for allowing Funnel on the Tailscale website (see testca.sh)"""
        with open(self.w + "/policy.json", "w") as f:
            json.dump(dict(acls=[dict(action="accept", src=["*"], dst=["*:*"])], nodeAttrs=[dict(target=["*"], attr=["randomize-client-port"])] if on else []), f)
        subprocess.run([HS, "-c", self.w + "/hs.yaml", "policy", "set", "-f", f.name], check=True, capture_output=True)

    def client(self):
        self.sock = self.w + "/c.sock"; self.socks = free_port(); log = open(self.w + "/client.log", "w")
        self.ps.append(subprocess.Popen([BIN + "tailscaled", "--tun=userspace-networking", "--no-logs-no-support", "--state=mem:", "--statedir=" + self.w,
            "--socket=" + self.sock, f"--socks5-server=127.0.0.1:{self.socks}"], stdout=log, stderr=log))
        while not os.path.exists(self.sock): time.sleep(.1)
        k = self.hs("preauthkeys", "create", "-u", str(self.uid))["key"]
        subprocess.run([BIN + "tailscale", "--socket", self.sock, "up", "--login-server", self.url, "--authkey", k, "--hostname", "phone"], check=True, timeout=40)

    def approve(self, url):
        """Stands in for the person who opens the sign-in link"""
        self.hs("auth", "register", "--user", "home", "--auth-id", url.rsplit("/", 1)[1])

    def dial(self, ip, port, timeout=15):
        s = socket.create_connection(("127.0.0.1", self.socks), timeout)
        s.sendall(b"\5\1\0"); s.recv(2)
        s.sendall(b"\5\1\0\1" + socket.inet_aton(ip) + struct.pack(">H", port)); r = s.recv(10)
        if len(r) < 2 or r[1]: s.close(); raise ConnectionError(f"VPN can't reach {ip}:{port} at all")
        return s

    def forward(self, ip, port):
        """Opens a local port that forwards over the VPN for smbclient and urllib"""
        l = socket.create_server(("127.0.0.1", 0))
        def pipe(a, b):
            try:
                while d := a.recv(65536): b.sendall(d)
            except OSError: pass
            for x in (a, b):
                try: x.shutdown(socket.SHUT_RDWR)
                except OSError: pass
        def loop():
            while True:
                c, _ = l.accept()
                for left in (2, 1, 0):  # SOCKS in tailscaled gives up after 5 seconds, but a real phone keeps retrying SYN for longer
                    try: r = self.dial(ip, port); break
                    except OSError as e: print(f"  connecting to {ip}:{port} over VPN failed: {e!r}", flush=True); r = None
                if not r: c.close(); continue
                r.settimeout(None)
                for x in ((c, r), (r, c)): threading.Thread(target=pipe, args=x, daemon=True).start()
        threading.Thread(target=loop, daemon=True).start()
        return l.getsockname()[1]

    def close(self):
        for p in reversed(self.ps): p.kill(); p.wait()
