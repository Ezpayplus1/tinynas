"""Helpers to boot TinyNAS in QEMU and call its API"""
import json, os, shutil, socket, subprocess, time, urllib.request, urllib.error

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
OUT = os.path.join(ROOT, ".cache/out")

def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0)); return s.getsockname()[1]

class VM:
    def __init__(self, work, mem=512, uefi=False):
        self.work, self.mem, self.uefi, self.p, self.usblog = work, mem, uefi, None, None
        os.makedirs(work, exist_ok=True)
        self.usb = os.path.join(work, "usb.img"); shutil.copy(os.path.join(OUT, "tinynas.img"), self.usb)
        self.log = os.path.join(work, "console.log"); open(self.log, "w").close()
        self.cookie = ""
        self.addr, self.lan, self.fwd, self.ports = "127.0.0.1", None, [], {}  # fwd = more ports for plugins
        self.extra, self.nic = [], ""  # more options for QEMU and for the first LAN card
        self.hub = ""  # not empty = two LAN cards in the same network, the value is the hostfwd of the second one
        self.guest = "10.0.2.15"  # the addresses web/smb point to, web2/smb2 point to the other one

    def disk(self, name, mb=600):
        p = os.path.join(self.work, name)
        with open(p, "wb") as f: f.truncate(mb << 20)
        return p

    def windows_disk(self, name, mb=600):
        """a disk that was used with Windows: an MBR table with one NTFS entry at sector 2048"""
        p = self.disk(name, mb)
        with open(p, "r+b") as f:
            f.seek(446); f.write(bytes([0, 0, 0, 0, 7, 0, 0, 0]) + (2048).to_bytes(4, "little") + (200000).to_bytes(4, "little"))
            f.seek(510); f.write(b"\x55\xaa"); f.seek(2048 * 512); f.write(b"\xeb\x52\x90NTFS    ")
        return p

    def tap(self, dev, addr):
        """connects to a simulated LAN on the test machine instead of QEMU's own network"""
        self.lan, self.addr = dev, addr

    def start(self, disks, slow=None, net="", wait=True, nvme=None, rtc=0, cd=None):
        self.web, self.smb, self.web2, self.smb2 = (free_port() for _ in range(4))
        g2 = "10.0.2.50" if self.guest == "10.0.2.15" else "10.0.2.15"
        f = lambda web, smb, ip: f"hostfwd=tcp:127.0.0.1:{web}-{ip}:80,hostfwd=tcp:127.0.0.1:{smb}-{ip}:445"
        # another LAN: with an empty address QEMU forwards to the first IP its DHCP gives out in that network
        fwd = f(self.web, self.smb, "") if net else f(self.web, self.smb, self.guest) + "," + f(self.web2, self.smb2, g2)
        self.ports = {p: free_port() for p in self.fwd}
        fwd += "".join(f",hostfwd=tcp:127.0.0.1:{h}-{'' if net else self.guest}:{g}" for g, h in self.ports.items())
        nic = f"user,id=n{net}{self.nic},{fwd}"
        if self.lan:
            self.web, self.smb = 80, 445; nic = f"tap,id=n,ifname={self.lan},script=no,downscript=no"
        self.mon = os.path.join(self.work, "mon.sock")
        a = ["qemu-system-x86_64", "-machine", "q35", "-cpu", "max", "-accel", "tcg,thread=multi", "-smp", "2", "-m", str(self.mem),
             "-display", "none", "-serial", "file:" + self.log, "-monitor", f"unix:{self.mon},server,nowait",
             "-device", "qemu-xhci", *(["-drive", f"if=none,id=usb,format=raw,file={self.usb}" if not self.usblog else f"if=none,id=usb,driver=blklogwrites,file.driver=raw,file.file.driver=file,file.file.filename={self.usb},log.driver=raw,log.file.driver=file,log.file.filename={self.usblog}", "-device", "usb-storage,drive=usb,bootindex=1"] if self.usb else []),
             *(["-netdev", nic, "-device", "e1000e,netdev=n"] if not self.hub else ["-netdev", nic + "," + self.hub, "-netdev", "hubport,id=up,hubid=0,netdev=n", *(x for i, n in enumerate(("eth", "air"))
                for x in ("-netdev", f"hubport,id={n},hubid=0", "-device", f"e1000e,netdev={n},mac=52:54:00:12:34:{56 + i}"))]), *self.extra]
        if self.uefi:
            v = os.path.join(self.work, "vars.fd")
            if not os.path.exists(v): shutil.copy("/usr/share/OVMF/OVMF_VARS_4M.fd", v)
            a += ["-drive", "if=pflash,format=raw,readonly=on,file=/usr/share/OVMF/OVMF_CODE_4M.fd", "-drive", f"if=pflash,format=raw,file={v}"]
        if rtc:
            a += ["-rtc", "base=" + time.strftime("%Y-%m-%dT%H:%M:%S", time.gmtime(time.time() + rtc))]
        if cd:
            a += ["-drive", f"if=none,id=cd,media=cdrom,readonly=on,file={cd}", "-device", "ide-cd,drive=cd,bus=ide.5,bootindex=0"]
        if nvme:
            a += ["-drive", f"if=none,id=nv,format=raw,file={nvme}", "-device", "nvme,id=nv0,drive=nv,serial=NV1"]
        for i, d in enumerate(disks):  # q35 has AHCI built in
            thr = ",throttling.bps-write=3000000" if d == slow else ""
            a += ["-drive", f"if=none,id=d{i},format=raw,file={d}{thr}", "-device", f"ide-hd,drive=d{i},bus=ide.{i},serial=S{os.path.basename(d)}"]
        self.p = subprocess.Popen(a); t = time.time()
        if not wait: return
        while True:
            if self.p.poll() is not None: raise Exception("QEMU stopped")
            try:
                if not self.get("state")["fatal"]: break
            except (OSError, ValueError): pass
            if time.time() - t > 90: raise Exception("didn't boot within 90 seconds: " + open(self.log, errors="replace").read()[-3000:])
            time.sleep(.5)
        return time.time() - t

    def _call(self, path, body=None):
        r = urllib.request.Request(f"http://{self.addr}:{self.web}/api/{path}", None if body is None else json.dumps(body).encode(),
                                   {"Content-Type": "application/json", "Cookie": self.cookie})
        try:
            with urllib.request.urlopen(r, timeout=60) as f:
                if f.headers.get("Set-Cookie"): self.cookie = f.headers["Set-Cookie"].split(";")[0]
                return json.load(f)
        except urllib.error.HTTPError as e:
            raise ValueError(e.read().decode())
    def get(self, p): return self._call(p)
    def post(self, p, **b): return self._call(p, b)

    def upload(self, data, limit=120, path="update"):
        r = urllib.request.Request(f"http://{self.addr}:{self.web}/api/{path}", data, {"Content-Type": "application/octet-stream", "Cookie": self.cookie})
        try:
            with urllib.request.urlopen(r, timeout=limit) as f: d = json.load(f); return d["version"] if path == "update" else d
        except urllib.error.HTTPError as e:
            raise ValueError(e.read().decode())
    def wait_up(self, limit=120):
        """wait for the reboot: a new process doesn't know the old sign-in"""
        t = time.time()
        while time.time() - t < limit:
            try: self.get("status")
            except ValueError:
                try:
                    if not self.get("state")["fatal"]: return
                except (OSError, ValueError): pass
            except OSError: pass
            time.sleep(.5)
        raise AssertionError("didn't come back after the reboot: " + open(self.log, errors="replace").read()[-1500:])
    def swap(self):
        self.web, self.web2, self.smb, self.smb2 = self.web2, self.web, self.smb2, self.smb
    def usb_cmd(self, cmd, *a, **k):
        return subprocess.run([cmd, "-i", self.usb + "@@1M", *a], check=True, capture_output=True, env=dict(os.environ, MTOOLS_SKIP_CHECK="1"), **k).stdout

    def pick(self, *names):
        ds = {d["name"]: d for d in self.get("status")["disks"]}
        return [{"name": n, "seq": ds[n]["seq"]} for n in names]
    def wait_pool(self, *states, limit=90):
        t = time.time()
        while time.time() - t < limit:
            p = self.get("status")["pool"]
            if p["state"] in states: return p
            time.sleep(.5)
        raise Exception(f"the pool is stuck at {p}")

    def smbc(self, share, user, pw, cmd, port=None):
        r = subprocess.run(["smbclient", f"//{self.addr}/{share}", "-p", str(port or self.smb), "-U", f"{user}%{pw}", "-m", "SMB3", "-c", cmd],
                           capture_output=True, text=True, timeout=60)
        return r.returncode, r.stdout + r.stderr

    def monitor(self, cmd):
        with socket.socket(socket.AF_UNIX) as s:
            for i in range(50):  # a QEMU that just started may not have opened this port yet
                try: s.connect(self.mon); break
                except OSError:
                    if i == 49: raise
                    time.sleep(.1)
            s.sendall(cmd.encode() + b"\n"); time.sleep(.3)
    def wait_off(self, limit=40):
        self.p.wait(limit)
    def kill(self):
        if self.p and self.p.poll() is None: self.p.kill(); self.p.wait()
