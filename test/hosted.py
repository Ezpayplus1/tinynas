"""Suites for TinyNAS installed on a real Ubuntu: the NAS must work fully, and what was on the machine must not change"""
import hashlib, http.client, json, os, re, subprocess, time, urllib.parse, urllib.request
from vm import VM, OUT, ROOT, free_port
from linux import Linux, RUN
from term import Term
import perms, plugins

HOST = "ip -4 -o addr | grep -v tailscale | sed 's/ *valid_lft.*//'; ip route; readlink -f /etc/resolv.conf; cat /etc/resolv.conf; hostname; swapon --noheadings; findmnt -rno TARGET,SOURCE / /boot; systemctl is-active ssh systemd-resolved systemd-timesyncd systemd-networkd"
ETC = "cd /etc && find . -type f ! -name '*-' ! -path './ssl/*' ! -name ld.so.cache ! -name .pwd.lock -print0 | sort -z | xargs -0 sha256sum"

def suites(ok, refuses, make, put, fetch, blob, until, PW, U, admin_ui=None):
    def sha(p): return hashlib.sha256(open(p, "rb").read()).hexdigest()

    def setup(v, disks, pool="sda"):
        v.start(disks); v.install(); v.post("setup", password=PW)
        if pool: v.post("pool", disks=v.pick(pool), confirm=pool)
        for u in ("ann", "bob"): v.post("user", name=u, password=U)
        if pool: v.post("share", name="docs", users=[])

    def smb(v, cmd, user="ann", share="docs", limit=20):
        t = time.time()
        while (r := v.smbc(share, user, U, cmd))[0] and time.time() - t < limit: time.sleep(1)
        ok(r[0] == 0, f"SMB: {cmd.split()[0]} {'' if r[0] == 0 else r[1]}"); return r[1]

    def same(a, b, what):
        ok(a == b, what + ("" if a == b else ": " + " | ".join(sorted(set(a.splitlines()) ^ set(b.splitlines())))))

    def alive(v, limit=60):
        t = time.time()
        while True:
            try:
                if not v.get("state")["fatal"]: return
            except (OSError, ValueError): pass
            if time.time() - t > limit: raise AssertionError("TinyNAS doesn't answer: " + v.out("journalctl -u tinynas -n 30 --no-pager -o cat", check=False))
            time.sleep(1)

    def reboot(v, disks):
        v.sh("systemctl reboot", check=False); time.sleep(3)
        t = time.time()
        while v.sh("systemctl is-system-running --wait", check=False, limit=120)[0] == 255 and time.time() - t < 240: time.sleep(2)
        alive(v)

    def disk(v):
        """A whole disk: install, use, stop, killed midway, reboot, uninstall"""
        a, b, c = v.windows_disk("a", 700), v.disk("b", 300), v.disk("c", 300)
        v.start([a, b, c]); etc, host = v.out(ETC), v.out(HOST)
        v.sh("mkfs.ext4 -q -L olddata /dev/sdb && mkdir /mnt/old && mount /dev/sdb /mnt/old && echo keep > /mnt/old/x; mkswap -q /dev/sdc && swapon /dev/sdc"); host2 = v.out(HOST)
        v.install(); v.post("setup", password=PW)
        d = {x["name"]: x for x in v.get("status")["disks"]}
        ok(d["vda"]["use"] == d["sdb"]["use"] == d["sdc"]["use"] == "host" and "/mnt/old" in d["sdb"]["holds"] and "swap" in d["sdc"]["holds"] and d["sda"]["use"] == "", "knows which disk Linux uses")
        ok("Windows" in d["sda"]["holds"], "a Windows disk that isn't in use gets a warning before it is chosen: " + d["sda"]["holds"])
        for n in ("vda", "sdb", "sdc"): refuses(f"doesn't format {n}", v.post, "pool", disks=v.pick(n), confirm=n)
        v.sh("umount /mnt/old; exec 9<>/dev/null; python3 -c 'import os,time; os.open(\"/dev/sdb\", os.O_RDONLY|os.O_EXCL); time.sleep(30)' >/dev/null 2>&1 &"); time.sleep(1)
        refuses("doesn't format a disk another program holds, even without knowing which one", v.post, "pool", disks=v.pick("sdb"), confirm="sdb"); v.sh("pkill python3; mount /dev/sdb /mnt/old")
        same(v.out(HOST), host2, "after installing, IP, DNS, host name, swap and other services are unchanged")
        v.post("pool", disks=v.pick("sda"), confirm="sda")
        ok(v.out("lsblk -rno NAME /dev/sda") == "sda" and v.out("blkid -p -s PTTYPE -o value /dev/sda; blkid -t LABEL=tinynas -o device") == "/dev/sda", "old Windows partitions are gone, so Linux can't mount them over the pool")
        for u in ("ann", "bob"): v.post("user", name=u, password=U)
        v.post("share", name="docs", users=["ann"])
        f, h = blob(v.work, 20); smb(v, f"put {f} big.bin; mkdir งาน")
        ok(v.out("sha256sum /srv/tinynas/docs/big.bin").split()[0] == h, "files from SMB appear in /srv/tinynas byte for byte"); ok("งาน" in v.out("ls /srv/tinynas/docs"), "Thai file names aren't ruined")
        nas = v.out("id -u tinynas"); ok(nas != "1000" and v.out("stat -c %u /srv/tinynas/docs/big.bin") == nas, f"the owner of the files is the system user {nas} not a user of the machine")
        ok(v.sh("cat /srv/tinynas/docs/big.bin | wc -c", root=False)[1].find("denied") > 0, "other users of the machine can't read NAS files directly")
        t = v.tunnel(445); until(lambda: v.smbc("docs", "ann", U, "ls", t)[0] == 0, "SMB at localhost", 20); r = v.smbc("docs", "bob", U, "ls", t)[1]; ok("ACCESS_DENIED" in r, "opens from this machine itself at smb://localhost with the same rights" + ("" if "ACCESS_DENIED" in r else ": " + r)); v.unforward()
        ok(v.out("python3 -c \"import urllib.request as u; print(u.urlopen('http://localhost/api/state').status)\"") == "200", "http://localhost opens from this machine")
        v.sh("mkdir -p '/home/somchai/รูป/ย่อย'; echo a > '/home/somchai/รูป/ย่อย/a.txt'; cp -r /home/somchai/รูป /srv/tinynas/docs/ && chown -R tinynas:tinynas /srv/tinynas/docs/รูป")
        r = smb(v, "cd รูป/ย่อย; del a.txt; cd ..; rmdir ย่อย; cd ..; rmdir รูป; ls"); ok("NT_STATUS" not in r and "รูป" not in r, "things copied in with cp and chown can be changed and deleted over SMB" + ("" if "NT_STATUS" not in r else r))
        ok(v.smbc("docs", "bob", U, "ls")[0] != 0 and v.smbc("docs", "ann", "wrong-pass", "ls")[0] != 0, "share rights and passwords work")
        perms.check(v, ok, refuses, until, blob); smb(v, "ls")
        v.post("snapshot/create"); ok(v.get("snapshots"), "restore points can be made")
        smb(v, "del big.bin"); s = v.get("snapshots")[0]["id"]; v.post("snapshot/restore", snap=s, share="docs", path="big.bin", label="2026-12-24 22.00")
        until(lambda: not v.get("status")["snaps"]["restore"].get("running"), "restore"); got = v.out("find /srv/tinynas/docs -name 'big*' -type f -exec sha256sum {} + ; find /srv/tinynas/docs -name 'big*' -type f -exec stat -c %u {} +")
        ok(h in got and got.split()[-1] == nas, "a file can be restored from a restore point, with the right owner")
        refuses("the web page can't shut down someone else's machine", v.post, "power", action="off"); refuses("the IP can't be set from the web page", v.post, "net", net={}); refuses("an update file of the OS isn't accepted", v.upload, b"x")
        ok(v.sh("umount /srv/tinynas", check=False)[0] != 0, "the storage can't be unmounted under a running NAS")
        boot = v.out("cat /proc/sys/kernel/random/boot_id"); pid = v.out("systemctl show -p MainPID --value tinynas"); v.post("power", action="reboot"); time.sleep(4); alive(v)
        ok(v.out("cat /proc/sys/kernel/random/boot_id") == boot and v.out("systemctl show -p MainPID --value tinynas") != pid, "the restart button only restarts TinyNAS, the machine doesn't reboot")
        v.post("login", password=PW); v.wait_pool("ok"); smb(v, "ls")
        v.sh("(cd /srv/tinynas/docs && exec sleep 25) >/dev/null 2>&1 & sleep 1; systemctl stop tinynas; ! mountpoint -q /srv/tinynas"); ok(True, "the service can stop even when someone has a folder open")
        ok(v.sh("ss -Hltn 'sport = :445 or sport = :80 or sport = :443' | grep .", check=False)[0] != 0, "all ports are free after stopping")
        v.sh("systemctl start tinynas"); alive(v); v.wait_pool("ok") if v.post("login", password=PW) else 0; smb(v, "ls")
        v.sh("systemctl kill -s KILL --kill-whom=all tinynas", check=False); time.sleep(5); alive(v); v.post("login", password=PW); v.wait_pool("ok"); smb(v, "ls")
        ok(v.out("grep -c /srv/tinynas /proc/mounts") == "1", "killed midway, systemd starts it again, the pool and SMB come back and nothing is left over")
        v.sh("swapoff /dev/sdc; umount /mnt/old"); reboot(v, 0); v.post("login", password=PW); v.wait_pool("ok"); smb(v, "ls")
        end = v.out("journalctl -b -1 -u srv-tinynas.mount -u tinynas --no-pager -o cat").split("Stopping tinynas.service")[-1]
        ok("Stopped tinynas.service" in end and "ailed" not in end, "after a reboot everything comes back by itself, and the shutdown was in order " + ("" if "Stopped tinynas.service" in end and "ailed" not in end else end))
        v.sh("mount LABEL=olddata /mnt/old && grep -q keep /mnt/old/x && umount /mnt/old && rmdir /mnt/old"); ok(True, "the machine's own disk isn't touched")
        print(v.out("sh /opt/tinynas/app/uninstall.sh"))
        left = v.out("ls -d /opt/tinynas /srv/tinynas /etc/systemd/system/tinynas* /etc/udev/rules.d/*tinynas* /run/systemd/generator/*tinynas* 2>/dev/null; getent passwd tinynas; systemctl list-units --all --no-legend '*tinynas*' | grep -v '[.]device '; grep tinynas /proc/mounts", check=False)
        ok(not left, "after uninstalling nothing of TinyNAS is left " + left); same(v.out(ETC), etc, "every file in /etc is the same as before installing"); same(v.out(HOST), host, "network and services are the same as before installing")
        v.sh("mount $(blkid -t TYPE=btrfs -o device) /mnt"); ok(h in v.out("find /mnt/docs -type f -exec sha256sum {} +") and v.out("stat -c %u /mnt/docs") == "1000", "the data is still there, and on disk it is the same format as TinyNAS OS")
        v.sh("umount /mnt")

    def file(v):
        """A pool in a file: reserve, enlarge, reboot, uninstall and install again, and a new version that doesn't start"""
        def nls(cmd): return v.sh(f"cd /lib/modules/$(uname -r)/kernel/fs/nls && {cmd} && depmod")
        v.start([]); nls("mv nls_utf8.ko.zst /root/ && (rmmod nls_utf8 2>/dev/null; true)"); rc, o = v.install(); ok("linux-modules-extra" in o, "the installer tells what to do when the file name module is missing")
        v.post("setup", password=PW); [v.post("user", name=u, password=U) for u in ("ann", "bob")]; p = v.get("status")["host"]["places"]; ok(p[0]["path"] == "/var/lib/tinynas/pool.img" and 10 < p[0]["max"] < 24, f"suggests a place for the file {p}")
        refuses("doesn't reserve more than what is free", v.post, "pool/file", path=p[0]["path"], size=p[0]["max"] + 1); refuses("doesn't accept another place", v.post, "pool/file", path="/etc/pool.img", size=1)
        v.post("pool/file", path=p[0]["path"], size=2); v.post("share", name="docs", users=[]); s = v.get("status")
        ok(s["pool"]["state"] == "ok" and 1.9e9 < s["pool"]["total"] < 2.1e9 and s["host"]["file"] == p[0]["path"], "storage in a file can be made")
        ok(int(v.out("stat -c '%b' /var/lib/tinynas/pool.img")) * 512 >= 1.99e9, "really reserves the space from the start"); ok("nodiscard" in v.out("grep srv/tinynas /proc/mounts") or "discard" not in v.out("grep srv/tinynas /proc/mounts"), "deleting files doesn't leak the reserved space")
        ok("nls_utf8" in s["host"]["smb"] and v.smbc("docs", "ann", U, "ls")[0] != 0, "without the module SMB stays off instead of ruining file names"); nls("mv /root/nls_utf8.ko.zst ."); f, h = blob(v.work, 60)
        until(lambda: not v.get("status")["host"]["smb"], "SMB opens by itself once the module is there", 60); smb(v, f"put {f} big.bin; mkdir งานไทย"); ok("งานไทย" in v.out("ls /srv/tinynas/docs"), "after installing the module SMB opens by itself, and Thai names on disk are right"); v.post("pool/file", size=4); s = v.get("status")
        ok(3.9e9 < s["pool"]["total"] < 4.1e9 and v.out("sha256sum /srv/tinynas/docs/big.bin").split()[0] == h, "enlarged to 4 GB while in use, the old files are all there"); refuses("can't be made smaller", v.post, "pool/file", size=3)
        top = 4 + next(p["max"] for p in v.get("status")["host"]["places"] if p["path"] == v.get("status")["host"]["file"]); refuses("can't grow beyond the free space", v.post, "pool/file", size=top + 1)
        v.post("pool/file", size=top); ok(v.get("status")["pool"]["total"] > (top - .1) * 1e9 and int(v.out("df --output=avail -B1 / | tail -1")) > 4.9e9, f"grown to the end {top} GB works, and some is left for the machine")
        reboot(v, 0); v.post("login", password=PW); v.wait_pool("ok"); smb(v, "ls"); ok(v.out("sha256sum /srv/tinynas/docs/big.bin").split()[0] == h, "after a reboot all files are there")
        ok(v.out("losetup -n -O BACK-FILE | grep -c pool.img") == "1", "no second loop device")
        # a new version that doesn't start: swaps the program in the installer for one that ends at once
        bad = broken(v.work); rc, o = v.install(run=bad, check=False); alive(v)
        ok(rc != 0 and "the old version is back in use" in o, "the new version doesn't start, the installer goes back to the old one by itself"); v.post("login", password=PW); v.wait_pool("ok"); smb(v, "ls")
        cut = v.work + "/cut.run"; b = open(RUN, "rb").read(); open(cut, "wb").write(b[:-1000]); rc, o = v.install(run=cut, check=False); ok(rc != 0 and "incomplete" in o, "an incomplete download of the installer isn't used")
        o = v.out("sh /opt/tinynas/app/uninstall.sh"); ok("/var/lib/tinynas/pool.img" in o and v.sh("test -f /var/lib/tinynas/pool.img", check=False)[0] == 0, "after uninstalling the storage file is still there " + o)
        until(lambda: v.out("losetup -n -O BACK-FILE | grep -c pool.img || true") == "0", "releases the loop device", 20); ok(True, "no loop device left")
        v.install(); v.post("login", password=PW); v.wait_pool("ok"); smb(v, "ls"); ok(v.out("sha256sum /srv/tinynas/docs/big.bin").split()[0] == h, "after installing again it works at once, with the same users and shares")

    def repack(work, name, edit, version=None):
        """changes the program in the installer and computes a new hash, to simulate a broken version"""
        d = work + "/" + name; os.makedirs(d); b = open(RUN, "rb").read(); i = b.index(b"\n__PAYLOAD__\n") + 13; old = re.search(rb"^# tinynas-linux amd64 (\S+) ([0-9a-f]{64})$", b[:i], re.M)
        open(d + "/p", "wb").write(b[i:]); subprocess.run("mkdir x && tar xzf p -C x && " + edit + " && tar czf q --owner=0 --group=0 -C x .", shell=True, check=True, cwd=d) if not version else \
            subprocess.run(f"mkdir x && tar xzf p -C x && {edit} && sed -i 's/\"version\":\"[^\"]*/\"version\":\"{version}/' x/info.json && tar czf q --owner=0 --group=0 -C x .", shell=True, check=True, cwd=d)
        q = open(d + "/q", "rb").read(); head = b[:i].replace(old[2], hashlib.sha256(q).hexdigest().encode())
        head = re.sub(rb"^# tinynas-sig .*\n", b"", head, flags=re.M)  # people who build it themselves have no key, and the old signature doesn't fit a changed file
        if version: head = head.replace(old[0].split(old[2])[0], b"# tinynas-linux amd64 " + version.encode() + b" ")
        open(d + "/x.run", "wb").write(head + q); return d + "/x.run"

    def broken(work): return repack(work, "bad", "printf '#!/bin/sh\nexit 3\n' > x/bin/nasd")

    def settled(v, want, notice="", limit=90):
        """waits until the wanted version runs and isn't on trial. The old process keeps answering for several seconds after the switch, so look at the notice too"""
        t = time.time(); last = None
        while time.time() - t < limit:
            try:
                v.post("login", password=PW); s = v.get("status"); last = (s["version"], s["update"])
                if s["version"] == want and not s["update"]["trial"] and notice in s["update"]["notice"]: return s["update"]
            except (OSError, ValueError, http.client.HTTPException): pass
            time.sleep(1)
        raise AssertionError(f"didn't come back as version {want}: {last}\n" + v.out("journalctl -u tinynas -n 40 --no-pager -o cat; ls -la /opt/tinynas", check=False))

    def switch(v, want, notice): v.post("update/switch", password=PW); return settled(v, want, notice)

    def ready(v, run=None):
        """a pool with one disk, one user, one share, one file"""
        v.start([v.disk("a", 700)]); v.install(**({"run": run} if run else {})); alive(v); v.post("setup", password=PW); v.post("pool", disks=v.pick("sda"), confirm="sda"); v.post("user", name="ann", password=U); v.post("share", name="docs", users=[]); f, h = blob(v.work, 5); smb(v, f"put {f} big.bin"); return h

    read = lambda p: open(p, "rb").read()

    def update(v):
        """Updating and going back from the web page, starting from a machine with 0.10.0"""
        old = os.path.join(ROOT, "dist/v0.10.0/tinynas-0.10.0-linux.run"); h = ready(v, old)
        ok(v.sh("test ! -L /opt/tinynas/app && test -d /opt/tinynas/app", check=False)[0] == 0, "starts from 0.10.0, installed with a single slot")
        v.install(); alive(v); v.post("login", password=PW); s = v.get("status"); base = s["version"]
        ok(v.out("readlink /opt/tinynas/app; ls /opt/tinynas").split() == ["b", "app", "b", "guard.sh"] and s["update"]["ok"] and not s["update"].get("other"), f"running the file of {base} over it changes to two slots"); v.wait_pool("ok"); smb(v, "ls")
        good = read(os.path.join(OUT, "test-good.run"))
        refuses("an incomplete file is refused", v.upload, good[:9 << 20]); flip = bytearray(good); flip[9 << 20] ^= 1; refuses("a file with one wrong bit is refused", v.upload, bytes(flip))
        refuses("an update file of the USB version is refused", v.upload, read(os.path.join(OUT, "tinynas.update"))); refuses("a version that can't go back by itself is refused", v.upload, read(old)); refuses("without a second version there is nothing to switch to", v.post, "update/switch", password=PW)
        t = time.time(); ok(v.upload(good) == base + "-good", f"the new version is accepted in {time.time() - t:.0f} seconds"); ok(v.out("ls /opt/tinynas").split() == ["a", "app", "b", "guard.sh"], "refused files leave nothing behind")
        refuses("switching versions needs the admin password again", v.post, "update/switch"); refuses("a wrong password can't switch versions", v.post, "update/switch", password="wrong-pass-1")
        boot = v.out("cat /proc/sys/kernel/random/boot_id"); t = time.time(); u = switch(v, base + "-good", "Now on version")
        ok(u["other"] == base, f"switched to the new version from the web page and confirmed by itself in {time.time() - t:.0f} seconds"); ok(v.out("cat /proc/sys/kernel/random/boot_id") == boot, "Linux doesn't reboot")
        v.wait_pool("ok"); smb(v, "ls"); ok(v.out("sha256sum /srv/tinynas/docs/big.bin").split()[0] == h, "files, users and shares are all there")
        reboot(v, 0); ok(settled(v, base + "-good")["other"] == base, "after a reboot it is still the new version"); u = switch(v, base, "Now on version"); ok(u["other"] == base + "-good", "the button goes back to the old version")
        ok(not v.sh("ls /opt/tinynas/tr*", check=False)[1].startswith("/opt"), "no trial mark left")

    def update11(v):
        """0.11.0 was the first that could update from the web page, so it must accept this version's file, and going back must work"""
        h = ready(v, os.path.join(ROOT, "dist/v0.11.0/tinynas-0.11.0-linux.run")); old = v.get("status")["version"]; new = v.upload(read(RUN)); ok(old == "0.11.0" and new != old, f"0.11.0 accepts the file {new} from the web page")
        for want, other in ((new, old), (old, new), (new, old)):
            u = switch(v, want, want); v.wait_pool("ok"); smb(v, "ls"); ok(u["other"] == other and v.out("sha256sum /srv/tinynas/docs/big.bin").split()[0] == h, f"switched to {want} and files, users and shares are all there")

    def updatebad(v):
        """A version that doesn't start, one that hangs, a power cut during the trial, and updates turned off by the machine's owner"""
        h = ready(v); base = v.get("status")["version"]; good = read(os.path.join(OUT, "test-good.run"))
        v.upload(read(repack(v.work, "crash", "printf '#!/bin/sh\nexit 3\n' > x/bin/nasd", base + "-crash"))); u = switch(v, base, base + "-crash"); ok("didn't work, so" in u["notice"] and u["other"] == base + "-crash", "a version that doesn't start, back to the old one by itself: " + u["notice"])
        v.upload(read(repack(v.work, "hang", "printf '#!/bin/sh\nexec sleep infinity\n' > x/bin/nasd", base + "-hang"))); v.sh("sed -i s/on-active=7min/on-active=15s/ /opt/tinynas/guard.sh"); u = switch(v, base, base + "-hang"); ok(True, "a version that hangs, back to the old one by itself: " + u["notice"])
        v.upload(good); v.post("update/switch", password=PW); until(lambda: v.sh("test -f /opt/tinynas/trying && test $(readlink /opt/tinynas/app) != $(cat /opt/tinynas/trying)", check=False)[0] == 0, "the trial starts", 40); v.monitor("system_reset"); time.sleep(5)
        t = time.time()
        while v.sh("systemctl is-system-running --wait", check=False, limit=120)[0] == 255 and time.time() - t < 240: time.sleep(2)
        u = settled(v, base, "before the version was confirmed"); ok(u["other"] == base + "-good", "power cut during the trial, back to the old one: " + u["notice"]); v.wait_pool("ok"); smb(v, "ls")
        ok(switch(v, base + "-good", "Now on version")["other"] == base, "the second try works"); ok(v.out("sha256sum /srv/tinynas/docs/big.bin").split()[0] == h, "the files are all there"); ok(not v.sh("ls /opt/tinynas/tr*", check=False)[1].startswith("/opt"), "no trial mark left")
        web = lambda: (alive(v), v.post("login", password=PW), v.get("status")["update"]["ok"])[2]
        v.install("--no-web-update"); ok(not web(), "the machine's owner can turn off updates from the web page"); refuses("then no file can be sent", v.upload, b"x"); refuses("then versions can't be switched", v.post, "update/switch", password=PW)
        v.install(); ok(not web(), "still off after installing over it"); v.install("--web-update"); ok(web(), "can be turned on again")
        v.sh("sh /opt/tinynas/app/uninstall.sh"); left = v.out("ls -d /opt/tinynas /etc/systemd/system/tinynas* 2>/dev/null; systemctl list-units --all --no-legend '*tinynas*' | grep -v '[.]device '", check=False); ok(not left, "nothing left after uninstalling " + left)

    def box(v):
        """The terminal and plugins must only see the NAS, not the whole machine"""
        v.fwd = [8080, 8081, 9000]; setup(v, [v.disk("a", 900)]); v.post("share", name="เว็บ", users=[]); f = v.work + "/hi.txt"; open(f, "w").write("สวัสดี"); smb(v, f"put {f} hello.txt")
        v.sh("echo secret > /root/secret; echo secret > /home/somchai/secret; chmod 600 /home/somchai/secret"); nas = v.out("id -u tinynas")
        t = Term(v, PW); ok(t.run("id -u; pwd") == nas + "\n/data" and t.run("cat docs/hello.txt") == "สวัสดี", "the terminal opens at /data")
        ok("the rest of this Linux machine" in urllib.request.urlopen(urllib.request.Request(f"http://{v.addr}:{v.web}/admin/terminal", headers={"Cookie": v.cookie})).read().decode(), "the terminal page explains its limits correctly")
        c = t.run("grep -E 'CapEff|Seccomp:' /proc/self/status").split(); ok(c == ["CapEff:", "000000000000203b", "Seccomp:", "2"], f"the terminal has just the rights it needs to manage files {c}")
        t.run("echo from the shell > docs/a.txt; mkdir docs/d; mv docs/a.txt docs/d/"); ok(t.code == 0 and v.out("stat -c '%u %U' /srv/tinynas/docs/d/a.txt") == nas + " tinynas", "files can be made and moved in a share")
        smb(v, "del d/a.txt; rmdir d")
        bad = []
        for c in ("cat /host/proc/1/root/root/secret", "ls /host/proc/1", "cat /proc/1/root/host/proc/1/root/root/secret", "ls /proc/1/root/", "cat /proc/1/environ", "mount -t tmpfs x /tmp", "mount -o remount,rw /", "umount /boot", "mknod /tmp/x b 252 0",
                  "ls /dev/vda", "ls /dev/sda", "ls /dev/loop-control", "ls /dev/mem", "head -c1 /proc/kcore | grep .", "echo x > /proc/sys/kernel/core_pattern", "echo x > /proc/sys/vm/drop_caches", "echo x > /x", "echo x > /etc/x", "echo x > /run/x", "echo x > /bin/x",
                  "ls /boot | grep .", "touch /data/x", "ln -s /etc /data/etc", "mv docs/ docs2", "touch /data/.plugins/x", "ls /sys/fs/cgroup | grep .", "chroot /proc/1/root", "cp /bin/busybox docs/b && docs/b", "kill -9 $(pidof systemd)", "ls /home", "nc -U /run/tailscaled.sock"):
            o = t.run(c)
            if t.code == 0: bad.append((c, o[:200]))
        ok(not bad, f"the NAS admin password doesn't become root on the machine {bad}"); t.run("rm -f docs/b")
        v.sh("rm /etc/resolv.conf; echo nameserver 192.0.2.53 > /etc/resolv.conf"); time.sleep(8); ok("192.0.2.53" in t.run("cat /etc/resolv.conf"), "the NAS follows when the machine's DNS changes"); v.sh("ln -sf ../run/systemd/resolve/stub-resolv.conf /etc/resolv.conf")
        ok(int(t.run("ps | wc -l")) < 25 and "systemd" not in t.run("ps"), "only sees NAS processes")
        t.run("ln -s /etc docs/etc; ln -s /host/proc/1/root/root docs/root"); r = v.smbc("docs", "ann", U, "cd etc; get passwd /dev/null; cd ../root; get secret /dev/null")
        c = http.client.HTTPConnection(v.addr, v.web, timeout=20); c.request("POST", "/api/files/login", json.dumps(dict(name="ann", password=U)), {"Content-Type": "application/json"}); x = c.getresponse(); x.read(); ck = x.headers["Set-Cookie"].split(";")[0]
        got = []
        for p in ("etc/passwd", "root/secret"):
            c.request("GET", "/api/files/get?" + urllib.parse.urlencode(dict(share="docs", path=p)), headers={"Cookie": ck}); x = c.getresponse(); b = x.read(); got += [p] if x.status == 200 and (b"root:" in b or "secret".encode() in b) else []
        ok(not got and "NT_STATUS" in r[1], f"a link in a share doesn't lead to the machine's files {got}"); t.run("rm docs/etc docs/root")
        boot = v.out("cat /proc/sys/kernel/random/boot_id"); o = t.run("poweroff"); ok(t.code == 1 and "from Linux" in o and t.run("busybox poweroff; sleep 2; echo still here").endswith("still here"), "poweroff in the terminal turns off neither the machine nor TinyNAS")
        t.type("reboot\r"); time.sleep(4); alive(v); ok(v.out("cat /proc/sys/kernel/random/boot_id") == boot, "reboot in the terminal only restarts TinyNAS")

        v.post("login", password=PW); v.wait_pool("ok"); base = int(v.out("systemctl show -p MemoryCurrent --value tinynas"))
        def view(id): return next(p for p in v.get("status")["plugins"] if p["id"] == id)
        def enable(id, shares, vpn=True, **st):
            v.post("plugin/save", name=id, enabled=True, vpn=vpn, shares=shares, settings=st); return until(lambda: (p := view(id))["state"] == "running" and p, id + " running", 40)
        def http_(port, path="/", method="GET", body=None, timeout=30, **h):
            c = http.client.HTTPConnection(v.addr, v.ports[port], timeout=timeout); c.request(method, path, body, h); r = c.getresponse(); return r.status, r.read()
        for n in ("web", "webdav"): v.upload(plugins.tnp(n), path="plugin/upload")
        v.sh("nohup python3 -m http.server 8081 >/dev/null 2>&1 & for i in $(seq 100); do ss -Hltn 'sport = :8081' | grep -q . && exit 0; sleep .3; done; exit 1"); enable("web", [], site="เว็บ")
        v.post("plugin/save", name="webdav", enabled=True, vpn=True, shares=["docs"], settings={}); s = until(lambda: (p := view("webdav"))["state"] not in ("off", "starting") and p, "port clash", 40)
        ok(s["state"] != "running" and "8081" in s["detail"] and http_(8081)[1].find(b"Directory listing") > 0, "a plugin port clashes with a program on the machine: it says why, and the other one keeps working: " + s["detail"])
        v.sh("pkill -f http.server"); until(lambda: view("webdav")["state"] == "running", "opens by itself when the port is free", 90); ok(True, "the plugin opens by itself when the port is free")
        import base64; au = "Basic " + base64.b64encode(f"ann:{U}".encode()).decode()
        ok(until(lambda: http_(8081, "/docs/new.txt", "PUT", b"dav", Authorization=au)[0] in (201, 204), "WebDAV", 20) and v.out("stat -c %U /srv/tinynas/docs/new.txt; cat /srv/tinynas/docs/new.txt") == "tinynas\ndav", "files written over WebDAV have the right owner")
        ok("The website is ready" in http_(8080)[1].decode(), "the web plugin works")
        for n, st in (("media", {}), ("sync", {}), ("backup", dict(kind="rest", url="http://10.0.2.2:9/x", user="", secret="", password="vault-password", at="00:00", daily="7", weekly="4", monthly="12", restore="docs"))):
            v.upload(plugins.tnp(n), path="plugin/upload"); enable(n, ["docs"], **st)
        time.sleep(12); st = {n: (view(n)["state"], view(n)["detail"]) for n in ("media", "sync", "backup")}; ok(all(x[0] == "running" for x in st.values()), f"a plugin with a network runs in the box that filters syscalls {st}")
        for n in st: v.post("plugin/remove", name=n)
        v.upload(plugins.probe(), path="plugin/upload"); enable("probe", ["docs"]); until(lambda: http_(9000)[0] == 401, "the evil plugin opens", 20)
        g = json.loads(until(lambda: (r := http_(9000, Cookie=v.cookie))[0] == 200 and r[1], "results of breaking out"))
        ok(g["broke"] is None and g["uid"] == int(nas) and g["ifaces"] == "lo" and "CapBnd:0000000000000000" in g["caps"] and g["doc"] == "สวัสดี" and len(g["pids"]) <= 2, f"the plugin can't break out {g}")
        n = int(http_(9000, "/fork", Cookie=v.cookie, timeout=90)[1]); ok(n < 512, f"the process limit works ({n})")
        try: http_(9000, "/bomb", Cookie=v.cookie)
        except OSError: pass
        s = until(lambda: (p := view("probe"))["state"] == "error" and p, "killed because of memory", 40); ok("64 MB" in s["detail"], "the memory limit only hits that plugin: " + s["detail"])
        v.post("plugin/remove", name="probe"); mem = int(v.out("systemctl show -p MemoryCurrent --value tinynas")); print(f"  memory of the service {base / 1e6:.0f} MB -> {mem / 1e6:.0f} MB with two plugins on", flush=True)
        reboot(v, 0); v.post("login", password=PW); v.wait_pool("ok"); until(lambda: view("web")["state"] == view("webdav")["state"] == "running", "the plugin after a reboot", 60); ok(True, "after a reboot the plugins come back by themselves")

    def busy(v):
        """A machine that already has Samba, nginx, LVM and a firewall"""
        v.http = 8080; v.fwd = [80]; a, b = v.disk("a", 700), v.disk("b", 400); v.start([a, b])
        v.sh("pvcreate -qq /dev/sdb && vgcreate -qq old /dev/sdb && lvcreate -qq -n data -l 100%FREE old && mkfs.ext4 -q /dev/old/data && mkdir /mnt/lv && mount /dev/old/data /mnt/lv && echo keep > /mnt/lv/x")
        v.sh("nft add table inet mine; nft add chain inet mine c '{ type filter hook input priority 5; }'; nft add rule inet mine c tcp dport 9999 drop; ufw allow 22/tcp; ufw allow 80/tcp; ufw allow 445/tcp; ufw --force enable")
        old = lambda: subprocess.run(["smbclient", "//127.0.0.1/old", "-p", str(v.smb), "-U", "somchai%oldpass1", "-c", "get file.txt -"], capture_output=True, text=True).stdout
        def site():
            c = http.client.HTTPConnection(v.addr, v.ports[80], timeout=20); c.request("GET", "/"); return c.getresponse().read()
        same_ = lambda what: ok("original" in old() and b"original-site" in site() and v.out("cat /mnt/lv/x") == "keep" and "dport 9999 drop" in v.out("nft list table inet mine"), what)
        same_("before installing: Samba, nginx, LVM and the firewall rules work"); etc = v.out(ETC); rules = v.out("nft list ruleset | grep -v counter")
        rc, o = v.install(); print(o); ok(":8080/admin" in o and "Samba" in o and "sudo ufw allow 8080" in o, "the installer picks free ports by itself, and mentions Samba and ufw")
        try: v.get("state"); ok(False, "ufw must still block")
        except OSError: ok(True, "doesn't open the machine's firewall silently")
        v.sh(re.search(r"sudo (ufw allow .*)", o)[1]); v.post("setup", password=PW); d = {x["name"]: x for x in v.get("status")["disks"]}; ok(d["sdb"]["use"] == "host" and d["sda"]["use"] == "", f"knows that LVM uses the disk: {d['sdb']['holds']}")
        refuses("doesn't format an LVM disk", v.post, "pool", disks=v.pick("sdb"), confirm="sdb"); v.sh("umount /mnt/lv"); refuses("even when it isn't active", v.post, "pool", disks=v.pick("sdb"), confirm="sdb"); v.sh("mount /dev/old/data /mnt/lv")
        v.post("pool", disks=v.pick("sda"), confirm="sda"); v.post("user", name="ann", password=U); v.post("share", name="docs", users=[]); s = v.get("status")["host"]
        ok("445" in s["smb"], "the admin page says that Samba uses the port: " + s["smb"]); same_("after installing everything works as before")
        v.sh("systemctl stop smbd"); t = time.time(); smb(v, "ls", limit=60); ok(not v.get("status")["host"]["smb"], f"after stopping Samba the NAS SMB opens by itself in {time.time() - t:.0f} seconds")
        v.sh("ip netns add out; ip link add o0 type veth peer name o1 netns out; ip addr add 8.8.4.1/24 dev o0; ip link set o0 up; ip -n out addr add 8.8.4.2/24 dev o1; ip -n out link set o1 up")
        far = lambda p, a="8.8.4.1": v.sh(f"ip netns exec out timeout 4 bash -c 'exec 3<>/dev/tcp/{a}/{p}'", check=False)[0] == 0
        ok(far(80) and not far(8080) and not far(445) and not far(443), "strangers can't open the NAS, but the machine's own website is still open to them")
        v.sh("nft flush ruleset"); time.sleep(8); ok("table ip tinynas" in v.out("nft list tables") and not far(8080), "another program cleared the firewall, the NAS rules come back by themselves")
        v.sh("ufw reload; nft add table inet mine; nft add chain inet mine c '{ type filter hook input priority 5; }'; nft add rule inet mine c tcp dport 9999 drop; ip netns del out")
        print(v.out("sh /opt/tinynas/app/uninstall.sh; systemctl start smbd")); time.sleep(2); same_("after uninstalling, Samba, nginx, LVM and the firewall still work")
        ok("tinynas" not in v.out("nft list tables"), "the NAS firewall rules are all gone"); v.sh("ufw delete allow 8080,8443,445/tcp >/dev/null 2>&1; ufw delete allow 8080,443,445/tcp >/dev/null 2>&1", check=False); same(v.out(ETC), etc, "every file in /etc is the same as before installing")

    def vpn_(v, own):
        """own = the machine already has its own Tailscale"""
        from tailnet import Tailnet, BIN
        net = Tailnet(v.work + "/net"); f, h = blob(v.work, 5); peers = v.release == "noble"
        try:
            v.start([v.disk("a", 700)])
            v.install(); v.post("setup", password=PW); v.post("pool", disks=v.pick("sda"), confirm="sda")
            for u in ("ann", "bob"): v.post("user", name=u, password=U)
            v.post("share", name="docs", users=[]); smb(v, f"put {f} big.bin")
            st = lambda: v.get("status")["vpn"]
            if own:  # installed after TinyNAS. Having it before is checked at the reboot
                ok(st()["state"] == "off", "no Tailscale on the machine yet, VPN is off")
                pid = v.out("systemctl show -p MainPID --value tinynas")
                for n in ("tailscale", "tailscaled"): v.send(BIN + n, "/tmp/" + n)
                k = net.hs("preauthkeys", "create", "-u", str(net.uid))["key"]
                v.sh(f"""install -m 755 /tmp/tailscale /usr/bin/; install -m 755 /tmp/tailscaled /usr/sbin/
printf '[Service]\nExecStart=/usr/sbin/tailscaled --no-logs-no-support --state=/var/lib/tailscale/tailscaled.state --socket=/run/tailscale/tailscaled.sock\nRuntimeDirectory=tailscale\nStateDirectory=tailscale\nType=notify\n[Install]\nWantedBy=multi-user.target\n' > /etc/systemd/system/tailscaled.service
systemctl enable -q --now tailscaled; tailscale up --login-server {net.url} --authkey {k} --hostname mypc""")
                until(lambda: v.out("systemctl show -p MainPID --value tinynas") != pid, "TinyNAS sees that there is a Tailscale and restarts by itself"); alive(v); v.post("login", password=PW); v.wait_pool("ok")
                s = until(lambda: (x := st())["state"] == "on" and x, "sees the machine's Tailscale", 60); ok(s["host"] and s["name"].startswith("mypc"), f"uses the Tailscale that is there {s['ip']}")
                refuses("doesn't turn off the machine's Tailscale", v.post, "vpn", enabled=False); refuses("doesn't sign out of the machine's account", v.post, "vpn/logout"); ok(v.out("pgrep -c tailscaled") == "1", "doesn't start a second tailscaled")
            else:
                ok(st()["state"] == "off", "VPN is off at the start"); v.post("vpn", enabled=True, server=net.url); s = until(lambda: (x := st()).get("url") and x, "sign-in link"); net.approve(s["url"]); s = until(lambda: (x := st())["state"] == "on" and x, "VPN connected")
            ip = s["ip"]; web, sm, ssh = net.forward(ip, 80), net.forward(ip, 445), net.forward(ip, 22)
            def web_ok():
                try:
                    c = http.client.HTTPConnection("127.0.0.1", web, timeout=15); c.request("GET", "/api/state"); return c.getresponse().status == 200
                except (OSError, http.client.HTTPException): return False
            until(web_ok, "the web page over VPN", 90); ok(True, "the web page opens over VPN")
            def banner():
                import socket
                try: s_ = socket.create_connection(("127.0.0.1", ssh), 15); s_.settimeout(15); return s_.recv(20).startswith(b"SSH")
                except OSError: return False
            ok(banner() == own, "the machine's SSH over its VPN still works" if own else "the NAS VPN doesn't open the way to the machine's SSH")
            get = lambda u: (v.smbc("docs", u, U, f"get big.bin {v.work}/got", sm)[0] == 0 and sha(v.work + "/got") == h)
            ok(not get("ann") and not get("bob"), "without permission SMB over VPN doesn't open")
            v.post("user/vpn", name="ann", enabled=True); time.sleep(2)
            if peers: ok(until(lambda: get("ann"), "SMB over VPN", 60) and not get("bob"), "SMB over VPN only lets in people with permission")
            else: ok(not get("ann") and not v.get("status")["host"]["smbvpn"], "this kernel can't tell people apart, so SMB over VPN stays off and the admin page says so")
            v.post("user/vpn", name="bob", enabled=True); time.sleep(2); ok(until(lambda: get("ann"), "SMB over VPN", 60) and get("bob") and v.get("status")["host"]["smbvpn"], "with everyone allowed SMB over VPN works on every kernel")
            v.post("user/vpn", name="bob", enabled=False); time.sleep(3); ok(not get("bob") and get("ann") == peers, "taking the permission away works")
            reboot(v, 0); v.post("login", password=PW); v.wait_pool("ok"); until(web_ok, "VPN after a reboot", 90); ok(True, "after a reboot VPN comes back by itself")
            r, dns = v.out("ip rule; ip route show table 52"), v.out("cat /etc/resolv.conf"); print(v.out("sh /opt/tinynas/app/uninstall.sh"))
            if own: ok(v.out("tailscale ip -4") == ip and banner(), "after uninstalling the machine's Tailscale is still connected")
            else: left = v.out("ip rule | grep 52; ip route show table 52; ip link show tailscale0 2>/dev/null; command -v nft >/dev/null && nft list ruleset", check=False); ok(not left, "after uninstalling no VPN route, device or rule is left " + left)
        finally: net.close()

    def ui(v):
        """The real admin page in the browser, on a machine that uses free space"""
        v.start([v.disk("a", 700)]); v.install("--port", "80"); shots = os.environ.get("SHOTS") or os.path.join(OUT, "shots"); os.makedirs(shots, exist_ok=True)
        r = subprocess.run(["node", os.path.join(ROOT, "test/hosted_ui.js"), f"http://127.0.0.1:{v.web}", PW, shots], timeout=240, capture_output=True, text=True); print(r.stdout, flush=True); ok(r.returncode == 0, "the first setup in the browser " + r.stderr[-1500:])
        admin_ui(f"http://127.0.0.1:{v.web}", "test-good.run")

    def of(rel, f):
        g = lambda v: f(v); g.release = rel; return g
    return {"linuxdisk": of("noble", disk), "linuxdisk26": of("resolute", disk), "linuxfile": of("noble", file), "linuxfile26": of("resolute", file), "linuxbox": of("noble", box), "linuxbox26": of("resolute", box),
            "linuxbusy": of("busy", busy), "linuxvpn": of("noble", lambda v: vpn_(v, False)), "linuxvpn26": of("resolute", lambda v: vpn_(v, False)),
            "linuxvpnhost": of("noble", lambda v: vpn_(v, True)), "linuxui": of("resolute", ui), "linuxupdate": of("noble", update), "linuxupdate11": of("noble", update11), "linuxupdate26": of("resolute", update), "linuxupdatebad": of("noble", updatebad), "linuxupdatebad26": of("resolute", updatebad)}
