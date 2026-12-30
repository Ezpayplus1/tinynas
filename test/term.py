"""Suite for the terminal on the admin page: a small WebSocket client that acts like the web page"""
import base64, http.client, json, os, re, select, socket, struct, subprocess, time
from vm import ROOT, OUT

class Term:
    def __init__(self, v, pw, cols=300, ack=True, origin=None, ticket=None):
        self.v, self.ack, self.text, self.why, self.raw = v, ack, "", None, b""
        self.ticket = ticket or v.post("terminal", password=pw)["ticket"]
        self.s = socket.create_connection((v.addr, v.web), 20)
        self.s.sendall((f"GET /api/terminal HTTP/1.1\r\nHost: {v.addr}:{v.web}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\n"
                        f"Sec-WebSocket-Key: {base64.b64encode(os.urandom(16)).decode()}\r\nCookie: {v.cookie}\r\n" + (f"Origin: {origin}\r\n" if origin else "") + "\r\n").encode())
        h = b""
        while b"\r\n\r\n" not in h:
            b = self.s.recv(1)
            if not b: raise ValueError("closed before answering")
            h += b
        if b" 101 " not in h.split(b"\r\n")[0]: raise ValueError(h.decode())
        self.frame(1, json.dumps(dict(ticket=self.ticket, cols=cols, rows=40)).encode())
        if not ticket: self.wait(r"# ")  # the shell is ready for commands

    def frame(self, op, b):
        m = os.urandom(4); n = len(b)
        h = bytes([0x80 | op]) + (bytes([0x80 | n]) if n < 126 else b"\xfe" + struct.pack(">H", n) if n < 65536 else b"\xff" + struct.pack(">Q", n))
        self.s.sendall(h + m + bytes(x ^ m[i & 3] for i, x in enumerate(b)))

    def need(self, n, end):
        while len(self.raw) < n:
            if not select.select([self.s], [], [], max(0, end - time.time()))[0]: return None
            d = self.s.recv(65536)
            if not d: self.why = self.why or "dropped"; return None
            self.raw += d
        return True

    def pull(self, end):
        """Receives one frame. Returns False on timeout or when closed"""
        if self.why or not self.need(2, end): return False
        op, n, skip = self.raw[0] & 15, self.raw[1] & 127, 2
        if n > 125:
            skip = 4 if n == 126 else 10
            if not self.need(skip, end): return False
            n = int.from_bytes(self.raw[2:skip], "big")
        if not self.need(skip + n, end): return False
        b, self.raw = self.raw[skip:skip + n], self.raw[skip + n:]
        if op == 9: self.frame(10, b)
        elif op == 8: self.why = b[2:].decode() or "closed"; self.frame(8, b[:2]); return False
        elif op in (0, 1, 2):
            self.text += b.decode("utf-8", "replace")
            if self.ack: self.frame(1, json.dumps(dict(shown=n)).encode())
        return True

    def type(self, s): self.frame(2, s.encode())

    def wait(self, pat, limit=30):
        end = time.time() + limit
        while not (m := re.search(pat, self.text, re.S)):
            if not self.pull(end): raise AssertionError(f"not found: {pat!r} ({self.why}) in …{self.text[-600:]!r}")
        return m

    def run(self, cmd, limit=30):
        """Runs a command and returns its output"""
        self.text = ""; self.n = getattr(self, "n", 0) + 1; k = f"{id(self) % 9999}x{self.n}"
        self.type(f"{cmd}; echo \"<$?>\"'{k}'\r")
        m = self.wait(r"\r\n(.*?)<(\d+)>" + k, limit); self.code = int(m[2])
        out = m[1].split(f"'{k}'\r\n")[-1]  # Typed before the shell shows its prompt, a command is echoed twice, so keep only what follows the last one
        return re.sub(r"\x1b\[[0-9;?]*[a-zA-Z]", "", out).replace("\r\n", "\n").strip()

    def closed(self, limit=15):
        end = time.time() + limit
        while self.pull(end): pass
        return self.why

    def close(self): self.s.close()

def loud(v, pw):
    """Makes the kernel print every message to the serial port. Messages from nasd normally go only to the screen, where the test can't see them"""
    t = Term(v, pw); t.run("dmesg -n 8"); assert t.code == 0
    return t

def unmounts(v): return open(v.log, errors="replace").read().count("last unmount of filesystem")

def suites(ok, refuses, make, put, fetch, blob, until, PW, U):
    def term(v):
        a = v.disk("a"); make(v, [a], ["sda"]); f, h = blob(v.work, 5); put(v, "docs", f'put {f} "วันหยุด.bin"'); time.sleep(3)
        good, v.cookie = v.cookie, ""
        refuses("not signed in, can't open the terminal", v.post, "terminal", password=PW)
        refuses("not signed in, can't connect", Term, v, PW, ticket="x"); v.cookie = good
        refuses("wrong admin password, can't open it", v.post, "terminal", password="wrong-pass-1")
        refuses("another website can't connect", Term, v, PW, origin="http://evil.example")
        base = v.get("status")["mem_used"]; t = Term(v, PW); born = time.time()
        ok(t.run("id -u; id -g; pwd") == "1000\n1000\n/data", "opens in /data as the NAS user")
        ok("ffffffff" in t.run("grep CapEff /proc/self/status"), "has full rights to manage the system"); time.sleep(1)
        print(f"  memory {base >> 20} MB -> {v.get('status')['mem_used'] >> 20} MB with the terminal open", flush=True)
        ok("วันหยุด.bin" in t.run("ls docs") and h in t.run("sha256sum docs/วันหยุด.bin"), "a file with a Thai name shows up and reads back the same")
        got = t.run("echo จากเชลล์ > docs/a.txt; mkdir docs/d; cp docs/a.txt docs/d/; stat -c '%u %g %a' docs/a.txt docs/d")
        ok(got == "1000 1000 660\n1000 1000 770", f"new files belong to the SMB user: {got!r}")
        g = os.path.join(v.work, "n"); open(g, "w").write("แก้จากคอม")
        code, out = v.smbc("docs", "ann", U, f"put {g} a.txt; put {g} d/a.txt; del d/a.txt; rmdir d; ls")
        ok(not code and "NT_STATUS" not in out and "แก้จากคอม" == t.run("cat docs/a.txt") and "d" not in t.run("ls docs").split(), "that file can be edited and deleted over SMB")
        v.post("snapshot/create"); bad = []
        for c, want in {"btrfs filesystem usage /data": "Data,single", "btrfs subvolume list /data": "snapshots", "smartctl -a /dev/sda": "Serial Number", "dmesg | tail -50": "BTRFS", "du -sh /data/*": r"M\s+/data/docs", "find /data -xdev -type f -size +4000k": "docs/วันหยุด.bin", "ping -c 1 10.0.2.2": " 0% packet loss", "df -h /data": "/data",
                        "ps": "ksmbd.mountd", "ip addr": "10.0.2", "lspci": "8086", "top -b -n1": "nasd|init", "blkid": "btrfs", "free -m": "Mem", "busybox": "Currently defined functions", "netstat -tln": ":445"}.items():
            out = t.run(c)
            if t.code or not re.search(want, out): bad.append(f"{c}: got {t.code} {out[:500]!r}")
        ok(not bad, "all the maintenance commands work" + "".join("\n    " + b for b in bad))
        out = t.run("cp /bin/busybox docs/prog; docs/prog; echo 'echo สคริปต์ทำงาน' > docs/x.sh; sh docs/x.sh; rm docs/prog docs/x.sh"); ok("Permission denied" in out and "สคริปต์ทำงาน" in out, "programs in /data can't run, but scripts run with sh")
        t.text = ""; t.type("sleep 100\r"); time.sleep(1); t.type("\x03"); n = time.time(); t.run("true"); ok(time.time() - n < 5, "Ctrl+C stops a command")
        t.text = ""; t.type("seq 1 99999999\r"); t.wait("50000\r"); t.type("\x03"); n = time.time(); t.wait(r"\^C", 20); t.run("true"); ok(time.time() - n < 10, f"a command that keeps printing stops in {time.time() - n:.1f} seconds")
        out = t.run("tail /dev/zero", 90); ok(t.code != 0 and v.get("status")["pool"]["state"] == "ok" and t.run("echo ยังอยู่") == "ยังอยู่", "a command that eats memory is stopped by itself, the NAS and the shell are still there")
        t.run("(sleep 1 &) ; (sleep 1 &)"); time.sleep(2.5); ok(not re.search(r"\s[ZX]\s", t.run("ps")), "no zombie processes left")

        while time.time() < born + 45 and not t.why: t.pull(born + 45)  # answers the NAS's check every 20 seconds, as a browser does
        ok(t.run("echo ยังต่ออยู่") == "ยังต่ออยู่", f"the same connection outlives the web server's time limit ({time.time() - born:.0f} seconds)")
        t.type("sleep 8; echo เสร็จ > docs/done; echo ทำงานจนจบ\r"); time.sleep(1); t.close(); time.sleep(10)
        t = Term(v, PW); t.wait("\nทำงานจนจบ"); ok(t.run("cat docs/done") == "เสร็จ", "after the page is closed the command goes on, and the result shows when it is opened again")
        t2 = Term(v, PW); ok(t.closed() == "moved" and t2.run("echo ต่อ") == "ต่อ", "opened from another window, the old page is cut off")
        refuses("an old ticket no longer works", old, v, t.ticket)
        t2.type("exit\r"); ok(t2.closed() == "ended", "exit closes it")
        t = Term(v, PW); t.type("sleep 500 &\r"); time.sleep(1); v.post("terminal/close"); ok(t.closed() == "ended", "the close button stops every command")
        t = Term(v, PW); ok("sleep 500" not in t.run("ps"), "no old commands left running")
        v.post("logout"); ok(t.closed() == "login", "signing out cuts the terminal right away"); v.post("login", password=PW)

        t = loud(v, PW); t.run("cp docs/วันหยุด.bin docs/ก่อนรีบูต.bin"); t.type("(while :; do date >> docs/loop; done) &\r"); time.sleep(1); t.type("reboot\r"); time.sleep(5)
        until(lambda: quiet(lambda: v.get("state")["fatal"] == "" and v.post("login", password=PW)), "reboot", 90)
        ok(unmounts(v) == 1, f"the reboot command unmounts every disk first, even with disk writes in progress ({unmounts(v)})")
        until(lambda: quiet(lambda: v.get("status")["pool"]["state"] == "ok"), "pool"); t = loud(v, PW); ok(h in t.run("sha256sum docs/ก่อนรีบูต.bin"), "the data is intact after the reboot")
        t.type("poweroff\r"); v.wait_off(); ok(unmounts(v) == 2, "the poweroff command unmounts every disk and shuts down")

    def old(v, ticket):
        t = Term(v, PW, ticket=ticket)
        if t.closed() == "ended": raise ValueError

    def quiet(f):
        try: return f()
        except (OSError, ValueError, http.client.HTTPException): return None

    def termui(v):
        a = v.disk("a"); make(v, [a], ["sda"]); shots = os.environ.get("SHOTS") or os.path.join(OUT, "shots"); os.makedirs(shots, exist_ok=True)
        r = subprocess.run(["node", os.path.join(ROOT, "test/term_ui.js"), f"http://127.0.0.1:{v.web}", PW, shots], timeout=200, capture_output=True, text=True)
        print(r.stdout, flush=True); ok(r.returncode == 0, "the terminal works in a browser on a computer and on a phone " + r.stderr[-1500:])

    return dict(term=term, termui=termui)
