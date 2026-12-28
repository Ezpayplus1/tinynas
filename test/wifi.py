"""Wi-Fi suite: an image with two fake cards (build.sh testwifi). One is a router connected to the VM's second network card
The NAS code, modules, wpa_supplicant and reading the file from USB are the same as the real ones"""
import json, os, shutil, subprocess, time
from term import Term
from vm import OUT, ROOT, free_port

IMG = os.path.join(OUT, "test-wifi.img"); HOME, KEY = "บ้าน Test", 'correct "horse"'

def suites(ok, refuses, make, put, fetch, blob, until, smb_ready, PW, U):
    def prepare(v, same):
        """same = Wi-Fi and the cable are on the same network. Otherwise Wi-Fi is on 10.0.3.x"""
        shutil.copy(IMG, v.usb); v.air = free_port(), free_port(); f = lambda ip: f"hostfwd=tcp:127.0.0.1:{v.air[0]}-{ip}:80,hostfwd=tcp:127.0.0.1:{v.air[1]}-{ip}:445"
        v.nic = ",ipv6=off"  # QEMU's built-in network hands out IPv6, most homes don't have it
        if same: v.hub = f("10.0.2.16")
        else: v.extra = ["-netdev", "user,id=air,net=10.0.3.0/24," + f("10.0.3.15"), "-device", "e1000e,netdev=air"]
    wifi = lambda v: v.get("status")["net"]["wifi"]
    port = lambda v: next(p for p in v.get("status")["net"]["ports"] if p.get("wifi"))
    def quiet(f, *a):
        try: return f(*a)
        except (OSError, ValueError): return None
    def by_air(v): v.web, v.smb = v.air

    def wifi_(v):
        prepare(v, False); a = v.disk("a"); make(v, [a], ["sda"]); f, h = blob(v.work, 5)
        until(lambda: (wifi(v) or {}).get("state") == "off", "found the Wi-Fi card", 30); log = lambda: Term(v, PW).run("cat /run/wifitest.log")
        ok("hostapd: <nil>" in log(), "the fake router works"); ok(not port(v).get("ip"), "not set up yet, no address over Wi-Fi")
        nets = {n["ssid"]: n for n in v.post("wifi/scan")["nets"]}; print(nets)
        ok(set(nets) == {HOME, "cafe open", "new wpa3"} and nets["cafe open"]["open"] and not nets[HOME]["open"] and all(n["usable"] for n in nets.values()), "the scan shows them all: a Thai name, an open one and WPA3")
        t = time.time(); refuses("a wrong password is reported as wrong", v.post, "wifi", name=HOME, password="wrong password"); ok(time.time() - t < 25 and wifi(v)["ssid"] == "", f"and isn't remembered ({time.time() - t:.0f} seconds)")
        refuses("password too short", v.post, "wifi", name=HOME, password="1234"); refuses("a name that doesn't exist", v.post, "wifi", name="nowhere", password="12345678")
        t = time.time(); v.post("wifi", name=HOME, password=KEY); ok(wifi(v)["state"] == "on" and wifi(v)["signal"] < 0, f"joined WPA2 in {time.time() - t:.0f} seconds, signal {wifi(v)['signal']} dBm")
        until(lambda: port(v).get("ip", "").startswith("10.0.3.15/"), "got an IP over Wi-Fi", 30); ok("horse" not in json.dumps(v.get("status")), "the Wi-Fi password isn't sent out to the web page")
        lan = v.web, v.smb; by_air(v); until(lambda: quiet(v.get, "state"), "open it over Wi-Fi", 20); smb_ready(v); put(v, "docs", f"put {f} big.bin"); ok(fetch(v, "docs", "big.bin") == h, "SMB over Wi-Fi sends files correctly"); v.web, v.smb = lan
        until(lambda: "loaded modules:" in log(), "all modules loaded", 60); l = next(l for l in log().splitlines() if "loaded modules:" in l); ok("failed: 0" in l, l.strip())
        v.post("wifi", name="new wpa3", password="only wpa3 here"); ok(wifi(v)["state"] == "on", "joined WPA3"); v.post("wifi", name="cafe open", password=""); ok(wifi(v)["state"] == "on", "joined an open network")
        refuses("switching to a network with a wrong password", v.post, "wifi", name=HOME, password="wrong password"); until(lambda: wifi(v)["state"] == "on" and wifi(v)["ssid"] == "cafe open", "then going back to the previous network", 30)
        v.post("wifi", name=HOME, password=KEY); v.post("power", action="off"); v.wait_off(); v.start([a]); v.post("login", password=PW)
        until(lambda: wifi(v) and wifi(v)["state"] == "on" and port(v).get("ip"), "joins by itself after a reboot", 40); ok(True, "joins Wi-Fi by itself after a reboot")
        v.monitor("set_link n off"); by_air(v); until(lambda: quiet(v.get, "state"), "unplug the cable", 20); v.post("login", password=PW); ok(fetch(v, "docs", "big.bin") == h, "still works over Wi-Fi after the cable is unplugged")
        v.post("wifi", name=""); time.sleep(3); ok(not quiet(v.get, "state"), "after Wi-Fi is turned off, that way in is closed"); v.kill()
        v.usb_cmd("mcopy", "-", "::/WiFi.txt.txt", input=f"\ufeff{HOME}\r\n{KEY}\r\n".encode()); v.start([a], wait=False); v.monitor("set_link n off"); by_air(v)
        until(lambda: quiet(v.get, "state") and not v.get("state")["fatal"], "boot without a cable", 90); v.post("login", password=PW); ok(wifi(v)["ssid"] == HOME, "a machine with no cable at all can set up Wi-Fi with a wifi.txt file on the USB drive")
        v.post("power", action="off"); v.wait_off(); ok(b"ifi" not in v.usb_cmd("mdir", "-b", "::/").lower(), "the wifi.txt file was deleted")

    def wifisame(v):
        prepare(v, True); a = v.disk("a"); make(v, [a], ["sda"]); lan = v.web, v.smb
        until(lambda: (wifi(v) or {}).get("state") == "off", "found the Wi-Fi card", 30); ok(v.get("status")["ips6"] == [], "a network without IPv6 gives an empty list, not null"); shots = os.path.join(OUT, "shots"); os.makedirs(shots, exist_ok=True)
        r = subprocess.run(["node", os.path.join(ROOT, "test/wifi_ui.js"), f"http://127.0.0.1:{v.web}", PW, KEY, shots], capture_output=True, text=True); print(r.stdout + r.stderr); ok(r.returncode == 0, "choose Wi-Fi in a real browser")
        until(lambda: port(v).get("standby") == "eth0", "Wi-Fi steps aside for the cable", 30); ok(not port(v).get("ip"), "the cable is on the same network, Wi-Fi stays joined but holds no address")
        v.monitor("set_link eth off"); t = time.time(); by_air(v); until(lambda: quiet(v.get, "state"), "cable out", 30); ok(True, f"cable out, Wi-Fi takes over by itself in {time.time() - t:.0f} seconds")
        v.post("login", password=PW); ok(port(v)["ip"].startswith("10.0.2.16/") and not port(v).get("standby"), "Wi-Fi now holds its own address")
        v.monitor("set_link eth on"); v.web, v.smb = lan; until(lambda: quiet(v.get, "state"), "plug the cable back in", 30); v.post("login", password=PW)
        until(lambda: port(v).get("standby") == "eth0" and not port(v).get("ip"), "back on the cable", 20); smb_ready(v); ok(True, "cable back in, Wi-Fi steps aside by itself")
    return {"wifi": wifi_, "wifisame": wifisame}
