"""The name of the NAS on the home network and in a real browser, and a look that only one person sees"""
import os, subprocess, urllib.error, urllib.request
import plugins
from vm import ROOT

def suites(ok, refuses, make, put, until, smb_ready, Ntfy, PW, U):
    def page(v, path="/admin", host=None):
        r = urllib.request.Request(f"http://{v.addr}:{v.web}{path}", headers={"Host": host} if host else {})
        try: return urllib.request.urlopen(r, timeout=30).read().decode()
        except urllib.error.HTTPError as e: return str(e.code)
    def look(v):
        with plugins.lan(v, 76):
            make(v, [v.disk("a")], ["sda"]); smb_ready(v); lease = lambda: open(v.work + "/leases").read(); ok(" tinynas " in lease() and page(v, host="my-nas.local") == "403", "starts as tinynas")
            pics = os.path.join(v.work, "p.png"); subprocess.run(["node", "-e", f"require('playwright').chromium.launch().then(async b=>{{const p=await b.newPage();await p.setContent('<body style=\"background:linear-gradient(red,blue)\">');await p.screenshot({{path:'{pics}'}});await b.close()}})"], check=True)
            put(v, "docs", f"put {pics} holiday.png"); put(v, "docs", f"put {pics} notes.txt"); v.smbc("docs", "ann", U, "mkdir trips")
            # --- the name
            for bad in ("x" * 31, "a\nb"): refuses("a bad name is refused", v.post, "name", name=bad)
            v.post("name", name="My NAS"); until(lambda: " my-nas " in lease(), "the router sees the new name", 30); ok(v.smbc("docs", "ann", U, "ls")[0] == 0, "the router sees the new name at once, and shares stay open")
            ok("<title>My NAS</title>" in page(v, host="my-nas.local") and "<title>My NAS</title>" in page(v, "/") and '"name":"My NAS","short_name":"My NAS"' in page(v, "/app.webmanifest") and page(v, host="my-nas.evil.example") == "403", "the page opens by the new name and shows it, other names are still refused")
            n = Ntfy(); v.post("notify", enabled=True, server=n.url.replace("10.0.2.2", "192.168.76.1")); v.post("notify/test"); ok(until(lambda: n.got, "notification", 30)[-1]["title"] == "My NAS", "notifications carry the name")
            # --- the look
            shots = os.environ.get("SHOTS") or v.work; r = subprocess.run(["node", os.path.join(ROOT, "test/look_ui.js"), f"http://{v.addr}:{v.web}", PW, U, shots], capture_output=True, text=True); print(r.stdout, flush=True); ok(r.returncode == 0, "in a real browser " + r.stderr[-1500:])
            v.post("power", action="reboot"); v.wait_up(); v.post("login", password=PW); v.wait_pool("ok"); smb_ready(v); ok(" tinynas " in lease() and "<title>บ้านเรา</title>" in page(v), "after a reboot the name is the same. A Thai name leaves the network name as tinynas")
    return dict(look=look)
