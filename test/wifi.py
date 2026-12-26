"""ชุดทดสอบ Wi-Fi: อิมเมจที่มีการ์ดจำลองสองใบ (build.sh testwifi) ใบหนึ่งเป็นเราเตอร์ที่ต่อออกทางการ์ดแลนใบที่สองของ VM
โค้ดของ NAS โมดูล wpa_supplicant และการรับไฟล์จาก USB เป็นตัวเดียวกับของจริง"""
import json, os, shutil, subprocess, time
from term import Term
from vm import OUT, ROOT, free_port

IMG = os.path.join(OUT, "test-wifi.img"); HOME, KEY = "บ้าน Test", 'correct "horse"'

def suites(ok, refuses, make, put, fetch, blob, until, smb_ready, PW, U):
    def prepare(v, same):
        """same = Wi-Fi กับสายแลนอยู่วงเดียวกัน ไม่อย่างนั้น Wi-Fi อยู่วง 10.0.3.x"""
        shutil.copy(IMG, v.usb); v.air = free_port(), free_port(); f = lambda ip: f"hostfwd=tcp:127.0.0.1:{v.air[0]}-{ip}:80,hostfwd=tcp:127.0.0.1:{v.air[1]}-{ip}:445"
        v.nic = ",ipv6=off"  # เครือข่ายในตัวของ QEMU แจก IPv6 บ้านส่วนใหญ่ไม่มี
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
        until(lambda: (wifi(v) or {}).get("state") == "off", "พบการ์ด Wi-Fi", 30); log = lambda: Term(v, PW).run("cat /run/wifitest.log")
        ok("hostapd: <nil>" in log(), "เราเตอร์จำลองทำงาน"); ok(not port(v).get("ip"), "ยังไม่ได้ตั้ง ไม่มีที่อยู่ทาง Wi-Fi")
        nets = {n["ssid"]: n for n in v.post("wifi/scan")["nets"]}; print(nets)
        ok(set(nets) == {HOME, "cafe open", "new wpa3"} and nets["cafe open"]["open"] and not nets[HOME]["open"] and all(n["usable"] for n in nets.values()), "สแกนเห็นครบทั้งชื่อภาษาไทย แบบเปิด และ WPA3")
        t = time.time(); refuses("รหัสผิด บอกว่ารหัสผิด", v.post, "wifi", name=HOME, password="wrong password"); ok(time.time() - t < 25 and wifi(v)["ssid"] == "", f"และไม่จำไว้ ({time.time() - t:.0f} วินาที)")
        refuses("รหัสสั้นเกินไป", v.post, "wifi", name=HOME, password="1234"); refuses("ชื่อที่ไม่มีอยู่", v.post, "wifi", name="nowhere", password="12345678")
        t = time.time(); v.post("wifi", name=HOME, password=KEY); ok(wifi(v)["state"] == "on" and wifi(v)["signal"] < 0, f"ต่อ WPA2 ได้ใน {time.time() - t:.0f} วินาที สัญญาณ {wifi(v)['signal']} dBm")
        until(lambda: port(v).get("ip", "").startswith("10.0.3.15/"), "ได้ IP ทาง Wi-Fi", 30); ok("horse" not in json.dumps(v.get("status")), "รหัส Wi-Fi ไม่ถูกส่งออกมาที่หน้าเว็บ")
        lan = v.web, v.smb; by_air(v); until(lambda: quiet(v.get, "state"), "เข้าผ่าน Wi-Fi", 20); smb_ready(v); put(v, "docs", f"put {f} big.bin"); ok(fetch(v, "docs", "big.bin") == h, "รับส่งไฟล์ SMB ผ่าน Wi-Fi ถูกต้อง"); v.web, v.smb = lan
        until(lambda: "โหลดโมดูล" in log(), "โหลดโมดูลครบ", 60); l = next(l for l in log().splitlines() if "โหลดโมดูล" in l); ok("ไม่ได้ 0 ตัว" in l, l.strip())
        v.post("wifi", name="new wpa3", password="only wpa3 here"); ok(wifi(v)["state"] == "on", "ต่อ WPA3 ได้"); v.post("wifi", name="cafe open", password=""); ok(wifi(v)["state"] == "on", "ต่อเครือข่ายเปิดได้")
        refuses("เปลี่ยนไปเครือข่ายที่รหัสผิด", v.post, "wifi", name=HOME, password="wrong password"); until(lambda: wifi(v)["state"] == "on" and wifi(v)["ssid"] == "cafe open", "แล้วกลับไปใช้เครือข่ายเดิม", 30)
        v.post("wifi", name=HOME, password=KEY); v.post("power", action="off"); v.wait_off(); v.start([a]); v.post("login", password=PW)
        until(lambda: wifi(v) and wifi(v)["state"] == "on" and port(v).get("ip"), "บูตใหม่แล้วต่อเอง", 40); ok(True, "บูตใหม่แล้วต่อ Wi-Fi เอง")
        v.monitor("set_link n off"); by_air(v); until(lambda: quiet(v.get, "state"), "ถอดสายแลน", 20); v.post("login", password=PW); ok(fetch(v, "docs", "big.bin") == h, "ถอดสายแลนแล้วใช้ผ่าน Wi-Fi ต่อได้")
        v.post("wifi", name=""); time.sleep(3); ok(not quiet(v.get, "state"), "เลิกใช้ Wi-Fi แล้วเข้าทางนั้นไม่ได้"); v.kill()
        v.usb_cmd("mcopy", "-", "::/WiFi.txt.txt", input=f"\ufeff{HOME}\r\n{KEY}\r\n".encode()); v.start([a], wait=False); v.monitor("set_link n off"); by_air(v)
        until(lambda: quiet(v.get, "state") and not v.get("state")["fatal"], "บูตโดยไม่มีสายแลน", 90); v.post("login", password=PW); ok(wifi(v)["ssid"] == HOME, "เครื่องที่ไม่มีสายแลนเลย ตั้ง Wi-Fi ด้วยไฟล์ wifi.txt บน USB ได้")
        v.post("power", action="off"); v.wait_off(); ok(b"ifi" not in v.usb_cmd("mdir", "-b", "::/").lower(), "ไฟล์ wifi.txt ถูกลบแล้ว")

    def wifisame(v):
        prepare(v, True); a = v.disk("a"); make(v, [a], ["sda"]); lan = v.web, v.smb
        until(lambda: (wifi(v) or {}).get("state") == "off", "พบการ์ด Wi-Fi", 30); ok(v.get("status")["ips6"] == [], "เครือข่ายที่ไม่มี IPv6 ได้รายชื่อว่าง ไม่ใช่ null"); shots = os.path.join(OUT, "shots"); os.makedirs(shots, exist_ok=True)
        r = subprocess.run(["node", os.path.join(ROOT, "test/wifi_ui.js"), f"http://127.0.0.1:{v.web}", PW, KEY, shots], capture_output=True, text=True); print(r.stdout + r.stderr); ok(r.returncode == 0, "เลือก Wi-Fi ในเบราว์เซอร์จริง")
        until(lambda: port(v).get("standby") == "eth0", "Wi-Fi พักให้สายแลน", 30); ok(not port(v).get("ip"), "สายแลนอยู่วงเดียวกัน Wi-Fi ต่อไว้แต่ไม่ถือที่อยู่")
        v.monitor("set_link eth off"); t = time.time(); by_air(v); until(lambda: quiet(v.get, "state"), "สายหลุด", 30); ok(True, f"สายหลุด ใช้ Wi-Fi แทนเองใน {time.time() - t:.0f} วินาที")
        v.post("login", password=PW); ok(port(v)["ip"].startswith("10.0.2.16/") and not port(v).get("standby"), "Wi-Fi ถือที่อยู่ของตัวเองแล้ว")
        v.monitor("set_link eth on"); v.web, v.smb = lan; until(lambda: quiet(v.get, "state"), "เสียบสายกลับ", 30); v.post("login", password=PW)
        until(lambda: port(v).get("standby") == "eth0" and not port(v).get("ip"), "กลับไปใช้สาย", 20); smb_ready(v); ok(True, "เสียบสายกลับ Wi-Fi หลีกให้สายเอง")
    return {"wifi": wifi_, "wifisame": wifisame}
