"""Fakes for the app suite: a Web Push service that decrypts and checks signatures with another library, and an ACME CA (Pebble)"""
import base64, http.server, json, os, subprocess, threading, time, urllib.request, ssl
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec
from cryptography.hazmat.primitives.asymmetric.utils import encode_dss_signature
from cryptography.hazmat.primitives.ciphers.aead import AESGCM
from cryptography.hazmat.primitives.kdf.hkdf import HKDF
from vm import ROOT

b64 = lambda b: base64.urlsafe_b64encode(b).rstrip(b"=").decode()
unb64 = lambda s: base64.urlsafe_b64decode(s + "=" * (-len(s) % 4))
raw = lambda k: k.public_bytes(serialization.Encoding.X962, serialization.PublicFormat.UncompressedPoint)
hkdf = lambda ikm, salt, info, n: HKDF(hashes.SHA256(), n, salt, info).derive(ikm)

class Phone:
    def __init__(self, name):
        self.name, self.key, self.auth, self.got = name, ec.generate_private_key(ec.SECP256R1()), os.urandom(16), []
        self.url = "http://10.0.2.2:14444/" + name; self.status = 201
    def sub(self): return dict(endpoint=self.url, keys=dict(p256dh=b64(raw(self.key.public_key())), auth=b64(self.auth)))
    def receive(self, body, headers):
        salt, pub, ct = body[:16], body[21:86], body[86:]; mine = raw(self.key.public_key())
        ikm = hkdf(self.key.exchange(ec.ECDH(), ec.EllipticCurvePublicKey.from_encoded_point(ec.SECP256R1(), pub)), self.auth, b"WebPush: info\0" + mine + pub, 32)
        pt = AESGCM(hkdf(ikm, salt, b"Content-Encoding: aes128gcm\0", 16)).decrypt(hkdf(ikm, salt, b"Content-Encoding: nonce\0", 12), ct, None)
        t, k = headers["Authorization"].removeprefix("vapid t=").split(", k="); head, claims, sig = t.split("."); s = unb64(sig)
        ec.EllipticCurvePublicKey.from_encoded_point(ec.SECP256R1(), unb64(k)).verify(
            encode_dss_signature(int.from_bytes(s[:32]), int.from_bytes(s[32:])), f"{head}.{claims}".encode(), ec.ECDSA(hashes.SHA256()))
        c = json.loads(unb64(claims)); assert c["aud"] == "http://10.0.2.2:14444" and c["sub"].startswith("https://") and 0 < c["exp"] - time.time() < 86400, c
        self.got.append(dict(json.loads(pt.rstrip(b"\2")), urgency=headers["Urgency"], raw=pt.rstrip(b"\2").decode()))

class PushService:
    def __init__(self):
        phones = self.phones = {}; self.errors = errors = []
        class H(http.server.BaseHTTPRequestHandler):
            def do_POST(h):
                p = phones.get(h.path[1:]); b = h.rfile.read(int(h.headers["Content-Length"])); code = p.status if p else 410
                if code == 201:
                    try: p.receive(b, h.headers)
                    except Exception as e: errors.append(repr(e)); code = 400
                h.send_response(code); h.send_header("Content-Length", "0"); h.end_headers()
            def log_message(*a): pass
        self.s = http.server.ThreadingHTTPServer(("127.0.0.1", 14444), H); threading.Thread(target=self.s.serve_forever, daemon=True).start()
    def phone(self, name): self.phones[name] = Phone(name); return self.phones[name]
    def close(self): self.s.shutdown(); self.s.server_close()

class Pebble:
    """The ACME server of Let's Encrypt for testing. Skips only the real DNS lookup"""
    def __init__(self, work):
        os.makedirs(work); self.logf = work + "/pebble.log"
        subprocess.run(["openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:P-256", "-nodes", "-days", "2", "-subj", "/CN=10.0.2.2", "-addext", "subjectAltName=IP:10.0.2.2,DNS:localhost",
                        "-keyout", work + "/k.pem", "-out", work + "/c.pem"], check=True, capture_output=True)
        with open(work + "/p.json", "w") as f:
            json.dump(dict(pebble=dict(listenAddress="127.0.0.1:14000", managementListenAddress="127.0.0.1:15000", certificate=work + "/c.pem", privateKey=work + "/k.pem", httpPort=5002, tlsPort=5001,
                keyAlgorithm="ecdsa", profiles=dict(default=dict(description="d", validityPeriod=7776000)))), f)
        self.p = subprocess.Popen([ROOT + "/.cache/hs/pebble", "-config", work + "/p.json"], stdout=open(self.logf, "w"), stderr=subprocess.STDOUT,
                                  env={**os.environ, "PEBBLE_VA_ALWAYS_VALID": "1", "PEBBLE_VA_NOSLEEP": "1"})
        c = ssl.create_default_context(cafile=work + "/c.pem"); self.root = work + "/root.pem"
        for _ in range(50):
            try:
                with urllib.request.urlopen("https://localhost:15000/roots/0", context=c, timeout=5) as r: open(self.root, "wb").write(r.read()); break
            except OSError: time.sleep(.2)
    def issued(self): return open(self.logf).read().count("Issued certificate")
    def close(self): self.p.kill(); self.p.wait()
