"""Language suites: everything is in English until someone chooses another language. lang and langth run on TinyNAS OS, linuxlang on Ubuntu"""
import http.client, json, os, re, subprocess, urllib.parse
from vm import OUT, ROOT
from plugins import tnp
THAI = re.compile("[\u0e00-\u0e7f]")

def suites(ok, make, put, until, smb_ready, Ntfy, PW, U):
    def call(v, path, body=None, cookie="", port=None):
        c = http.client.HTTPConnection(v.addr, port or v.web, timeout=60)
        try: c.request("POST" if body is not None else "GET", path, None if body is None else json.dumps(body), {"Content-Type": "application/json", "Cookie": cookie}); r = c.getresponse(); return r.status, r.read().decode(), r.headers
        finally: c.close()
    def lang(v, th): v.cookie = "; ".join([x for x in v.cookie.split("; ") if x and not x.startswith("lang=")] + (["lang=" + th] if th else []))
    def error(v, path, **b):
        try: v.post(path, **b)
        except ValueError as e: return json.loads(str(e))["error"]
        raise AssertionError(path + " was accepted")
    def server(v, n):
        """messages from the server and notifications"""
        bad = dict(name="a/b", password="x"); en = error(v, "user", **bad); lang(v, "th"); th = error(v, "user", **bad); s = json.dumps(v.get("status"), ensure_ascii=False); lang(v, "xx"); xx = error(v, "user", **bad); lang(v, None)
        ok(not THAI.search(en) and THAI.search(th) and xx == en, f"server messages follow the person's language: {en} | {th}"); ok(not THAI.search(json.dumps(v.get("status"), ensure_ascii=False)) and THAI.search(s), "so does the status of the NAS")
        ck = call(v, "/api/files/login", dict(name="ann", password=U))[2]["Set-Cookie"].split(";")[0]; e = [call(v, "/api/files/list?share=no", cookie=ck + x)[1] for x in ("", "; lang=th")]; ok(not THAI.search(e[0]) and THAI.search(e[1]), "and the file page's messages")
        v.post("notify", enabled=True, server=n.url); v.post("notify/test"); m = n.wait("Notifications work", 20); ok(not THAI.search(m["title"] + m["message"]), f"notifications are in English: {m['title']}")
        ok(call(v, "/api/lang", dict(lang="xx"), v.cookie)[0] == 400, "a language that isn't there is refused"); v.post("lang", lang="th"); n.got.clear(); v.post("notify/test"); m = n.wait("แจ้งเตือน", 20); ok(THAI.search(m["message"]), f"notifications follow the language of the NAS: {m['message']}")
        ok(THAI.search(error(v, "user", **bad)), "so does everyone who hasn't chosen"); lang(v, "en"); ok(error(v, "user", **bad) == en, "someone who chose English keeps it"); lang(v, None); v.post("lang", lang="en"); ok(error(v, "user", **bad) == en, "and back to English")
    def ready(v, a, plugins):
        make(v, [a], ["sda"]); smb_ready(v); f = os.path.join(v.work, "t.txt"); open(f, "w").write("hello"); put(v, "docs", f"mkdir pics; put {f} big.txt")
        for id, st in plugins.items(): v.upload(tnp(id), path="plugin/upload"); v.post("plugin/save", name=id, enabled=True, vpn=True, shares=[] if id == "web" else ["docs"], settings=st, password=PW); until(lambda: next(p for p in v.get("status")["plugins"] if p["id"] == id)["state"] == "running", id, 90)
    def browser(v, l, plugins, dialogs):
        ck = call(v, "/api/files/login", dict(name="ann", password=U))[2]["Set-Cookie"].split(";")[0]; link = json.loads(call(v, "/api/files/link", dict(share="docs", path="pics", days=7), ck)[1])["link"]["path_url"]; base = f"http://{v.addr}:{v.web}"
        d = json.load(open(os.path.join(ROOT, "nasd/lang/th.json")))["pages"]["index"]; skip = [d.get(x, x) for x in ("Sign out", "Terminal", "Download", "Make one now", "Check now", "Check all data", "Check disks", "Send")]; shots = os.environ.get("SHOTS", v.work); os.makedirs(shots, exist_ok=True)
        r = subprocess.run(["node", os.path.join(ROOT, "test/lang_ui.js")], input=json.dumps(dict(url=base, pw=PW, user="ann", upw=U, link=base + link, lang=l, shots=shots, plugins=[f"http://{v.addr}:{v.ports[p]}/" for p in plugins], skip=skip, dialogs=dialogs, data=["QEMU", "big.txt", "pics", "Pebble"])), capture_output=True, text=True, timeout=480)
        for x in r.stdout.splitlines(): print("  [browser]", x, flush=True)
        ok(r.returncode == 0, "every page and dialog in the browser " + r.stderr[-1500:])
    B = {"backup": dict(kind="rest", url="http://127.0.0.1:9/", password="vault-pass-1", at="03:30"), "webdav": {}, "web": dict(site="docs"), "media": dict(name="TinyNAS")}
    def english(v):
        v.fwd = [8082]; ready(v, v.disk("a", 1500), B); server(v, Ntfy()); browser(v, "en", [8082], 20)
    def thai(v):
        v.mem = 2048; v.fwd = [8082, 8200]; ready(v, v.disk("a", 3000), dict(B, docker={})); browser(v, "th", [8082, 8200], 20)
    def setup(v):
        """the language chosen while setting the first password becomes the language of the NAS"""
        v.start([v.disk("a")]); p = call(v, "/admin")[1]; ok('<html lang="en"' in p and '<html lang="th"' in call(v, "/admin", cookie="lang=th")[1], "the first page is in English and can be switched")
        v.cookie = "lang=th"; v.post("setup", password=PW); ok('<html lang="th"' in call(v, "/")[1] and v.get("status")["lang"] == "th" and THAI.search(json.loads(call(v, "/app.webmanifest")[1])["description"] + call(v, "/sw.js")[1]), "the language chosen during setup is the language of the NAS")
        v.post("power", action="reboot"); v.wait_up(); ok('<html lang="th"' in call(v, "/")[1], "it is remembered after a reboot")
    def linux(v):
        v.start([v.disk("a", 900)]); o = v.install("--port", "80")[1]; ok(not THAI.search(o), "the installer speaks English"); o = v.sh("LANG=th_TH.UTF-8 sh /tmp/tinynas.run --port 80", check=False)[1]; ok(THAI.search(o), "and Thai on a Thai system")
        v.post("setup", password=PW); v.post("pool", disks=v.pick("sda"), confirm="sda"); v.post("user", name="ann", password=U); v.post("share", name="docs", users=[]); smb_ready(v); f = os.path.join(v.work, "t.txt"); open(f, "w").write("hello"); put(v, "docs", f"mkdir pics; put {f} big.txt")
        browser(v, "en", [], 14); browser(v, "th", [], 14)
    linux.release = "noble"
    return {"lang": english, "langth": thai, "langsetup": setup, "linuxlang": linux}
