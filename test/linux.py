"""Ubuntu in QEMU for testing TinyNAS installed on an existing Linux
Needs $TINYNAS_UBUNTU/{base-<version>.qcow2,id} made with test/ubuntu.sh"""
import fcntl, os, shutil, socket, subprocess, tempfile, time
from vm import VM, OUT, free_port

BASE = os.environ.get("TINYNAS_UBUNTU", os.path.join(os.path.dirname(OUT), "ubuntu"))
RUN = os.path.join(OUT, "tinynas-linux.run")
if os.path.exists(RUN):  # This suite's own copy, so a new build during the test doesn't change the installer halfway
    _copy = tempfile.NamedTemporaryFile(prefix="tinynas-", suffix=".run"); shutil.copyfile(RUN, _copy.name); RUN = _copy.name

class Linux(VM):
    def __init__(self, work, release="noble", mem=1024):
        self.work, self.mem, self.p, self.cookie, self.release = work, mem, None, "", release
        os.makedirs(work, exist_ok=True)
        self.log = os.path.join(work, "console.log"); open(self.log, "w").close()
        self.addr, self.fwd, self.ports, self.http = "127.0.0.1", [], {}, 80
        self.root = os.path.join(work, "root.qcow2")

    def _run(self, extra=()):
        self.web, self.smb, self.sshp = (free_port() for _ in range(3))
        self.ports = {p: free_port() for p in self.fwd}
        fwd = "".join(f",hostfwd=tcp:127.0.0.1:{h}-:{g}" for g, h in {self.http: self.web, 445: self.smb, 22: self.sshp, **self.ports}.items())
        self.mon = os.path.join(self.work, "mon.sock")
        self.p = subprocess.Popen(["qemu-system-x86_64", "-machine", "q35", "-cpu", "max", "-accel", "tcg,thread=multi", "-smp", "2", "-m", str(self.mem),
             "-display", "none", "-serial", "file:" + self.log, "-monitor", f"unix:{self.mon},server,nowait", "-device", "virtio-scsi-pci,id=scsi",
             "-drive", f"if=none,id=root,format=qcow2,file={self.root}", "-device", "virtio-blk,drive=root,bootindex=0", "-netdev", f"user,id=n{fwd}", "-device", "virtio-net,netdev=n", *extra])

    def _up(self, limit=240):
        t = time.time()
        while self.sh("true", check=False)[0]:
            if time.time() - t > limit: raise Exception("Ubuntu didn't start: " + open(self.log, errors="replace").read()[-2000:])
            time.sleep(1)

    def _ask(self, cmd):
        """Sends a QEMU command and waits for the answer"""
        with socket.socket(socket.AF_UNIX) as s:
            s.settimeout(60); s.connect(self.mon); f = s.makefile("rwb", buffering=0); b = b""
            for c in (None, cmd):
                if c: b = b""; f.write(c.encode() + b"\n")
                while not b.endswith(b"(qemu) "): b += f.read(4096)
            return b.decode(errors="replace")

    def _resume(self):
        """The state was saved while the machine was paused, so it must be told to continue"""
        for _ in range(100):
            if os.path.exists(self.mon) and "running" in self._ask("info status"): return
            if os.path.exists(self.mon): self._ask("cont")
            time.sleep(.2)
        raise Exception("the machine with the saved state didn't continue")

    def start(self, disks=()):
        """Continues from an Ubuntu that has already booted (a real boot takes almost two minutes), then plugs in the disks. Reboots after this are real"""
        disk, state = warm(self.release, self.mem)
        subprocess.run(["qemu-img", "create", "-q", "-f", "qcow2", "-b", disk, "-F", "qcow2", self.root], check=True)
        self._run(["-incoming", f"exec:cat {state}"]); self._resume(); self._up(60); self.sh(f"date -s @{time.time():.0f}")
        for i, d in enumerate(disks):
            self._ask(f"drive_add 0 if=none,id=d{i},format=raw,file={d}"); self._ask(f"device_add scsi-hd,drive=d{i},bus=scsi.0,serial=S{os.path.basename(d)}")
            n = "sd" + chr(97 + i); self.sh(f"for i in $(seq 50); do [ -b /dev/{n} ] && exit 0; sleep .2; done; exit 1")
        if disks: self.sh("udevadm settle")

    def _ssh(self, prog, port):
        return [prog, "-i", os.path.join(BASE, "id"), port, str(self.sshp), "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null",
                "-o", "LogLevel=ERROR", "-o", "ConnectTimeout=10"]

    def sh(self, cmd, check=True, limit=300, root=True):
        """Runs a command in Ubuntu over SSH. Returns (code, text)"""
        ssh = self._ssh("ssh", "-p") + ["somchai@127.0.0.1", "sudo bash -s" if root else "bash -s"]
        try: r = subprocess.run(ssh, input=cmd, capture_output=True, text=True, timeout=limit)
        except subprocess.TimeoutExpired as e:  # Say where it got stuck, otherwise the machine is deleted together with the evidence
            print(f"--- stuck for more than {limit} seconds: {cmd[:200]}\n{(e.stdout or b'').decode(errors='replace')[-3000:]}", flush=True)
            for look in ("ps -eo pid,ppid,stat,wchan:30,etimes,args --forest | grep -v ' \\[' | tail -70", "systemctl list-jobs; journalctl -u tinynas -n 30 --no-pager", "dmesg | tail -30; cat /proc/loadavg; free -m; ip -br a; ip route"):
                try: print("$", look, subprocess.run(ssh, input=look, capture_output=True, text=True, timeout=40).stdout, sep="\n", flush=True)
                except subprocess.TimeoutExpired: print("$", look, "\nThe machine didn't answer", flush=True)
            raise
        if check and r.returncode: raise AssertionError(f"command failed ({r.returncode}): {cmd}\n{r.stdout}{r.stderr}")
        return r.returncode, r.stdout + r.stderr

    def out(self, cmd, **k): return self.sh(cmd, **k)[1].strip()

    def send(self, src, dst):
        subprocess.run(self._ssh("scp", "-P") + [src, "somchai@127.0.0.1:" + dst], check=True, capture_output=True)

    def tunnel(self, port):
        """A port on the test machine that shows up as localhost in Ubuntu"""
        p = free_port(); self.fw = subprocess.Popen(self._ssh("ssh", "-p") + ["-N", "-L", f"127.0.0.1:{p}:127.0.0.1:{port}", "somchai@127.0.0.1"])
        for _ in range(40):
            try: socket.create_connection(("127.0.0.1", p), 1).close(); return p
            except OSError: time.sleep(.5)
        raise AssertionError("ssh -L didn't start")

    def unforward(self): self.fw.kill(); self.fw.wait()

    def install(self, *a, run=RUN, check=True):
        self.send(run, "/tmp/tinynas.run")
        return self.sh("sh /tmp/tinynas.run " + " ".join(a), check=check)

def warm(release, mem):
    """Returns (disk, machine state) after booting. Made once per version"""
    disk, state = (os.path.join(BASE, f"warm-{release}.{x}") for x in ("qcow2", "state")); base = os.path.join(BASE, f"base-{release}.qcow2")
    with open(os.path.join(BASE, f"warm-{release}.lock"), "w") as l:
        fcntl.flock(l, fcntl.LOCK_EX)
        if os.path.exists(state) and os.path.getmtime(state) > os.path.getmtime(base): return disk, state
        v = Linux(os.path.join(BASE, "warm-" + release), release, mem); v.root = disk
        subprocess.run(["qemu-img", "create", "-q", "-f", "qcow2", "-b", base, "-F", "qcow2", disk], check=True)
        try:
            v._run(); v._up(); v.sh("systemctl is-system-running --wait; sync; sleep 3", check=False)
            v._ask("stop"); v._ask("migrate_set_parameter max-bandwidth 4G"); v._ask(f"migrate \"exec:cat > {state}.new\"")
            while "completed" not in (s := v._ask("info migrate")):
                if "failed" in s: raise Exception(s)
                time.sleep(.5)
            v.monitor("quit"); v.p.wait(20); os.rename(state + ".new", state)
        finally: v.kill()
    return disk, state
