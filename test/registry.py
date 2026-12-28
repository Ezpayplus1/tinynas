"""Fake image server: the NAS in the VM has no internet, so the Docker plugin downloads through the “Mirror server” field from here instead
Uses the one layer of the real busybox on Docker Hub, with different start commands to make several images"""
import hashlib, http.server, json, os, threading, urllib.request
from vm import OUT

OCI = "application/vnd.oci.image."
def busybox():
    """Returns (layer file tar.gz, config). Downloaded once and kept"""
    d = os.path.join(os.path.dirname(OUT), "busybox"); L, C = d + "/layer", d + "/config"
    if not os.path.exists(C):
        os.makedirs(d, exist_ok=True)
        def get(url, **h): return urllib.request.urlopen(urllib.request.Request(url, headers=h), timeout=60).read()
        tok = json.loads(get("https://auth.docker.io/token?service=registry.docker.io&scope=repository:library/busybox:pull"))["token"]
        class Bare(urllib.request.HTTPRedirectHandler):  # The real file store doesn't accept a second Authorization header
            def redirect_request(self, *a):
                r = super().redirect_request(*a); r.headers.pop("Authorization", None); return r
        op = urllib.request.build_opener(Bare)
        def reg(p, a="*/*"): return op.open(urllib.request.Request("https://registry-1.docker.io/v2/library/busybox/" + p, headers={"Authorization": "Bearer " + tok, "Accept": a}), timeout=60).read()
        ix = json.loads(reg("manifests/1.37", OCI + "index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json"))
        man = json.loads(reg("manifests/" + next(m["digest"] for m in ix["manifests"] if m["platform"]["architecture"] == "amd64"), OCI + "manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"))
        for p, dg in ((L, man["layers"][0]["digest"]), (C, man["config"]["digest"])):
            b = reg("blobs/" + dg); assert "sha256:" + hashlib.sha256(b).hexdigest() == dg; open(p, "wb").write(b)
    return open(L, "rb").read(), json.load(open(C))

class Registry:
    def __init__(self, addr="127.0.0.1", port=0):
        self.blobs, self.tags, self.asked = {}, {}, []
        self.layer, self.base = busybox(); outer = self
        class H(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"
            def log_message(self, *a): pass
            def do_HEAD(self): self.do_GET()
            def do_GET(self):
                p = self.path.split("?")[0].split("/"); outer.asked.append(self.path); b, kind = None, "application/octet-stream"
                if self.path.rstrip("/") == "/v2": b, kind = b"{}", "application/json"
                elif self.path == "/ping": b = self.client_address[0].encode()
                elif len(p) == 6 and p[4] == "manifests": b, kind = outer.tags.get(p[3] + ":" + p[5]) or outer.blobs.get(p[5]), OCI + "manifest.v1+json"
                elif len(p) == 6 and p[4] == "blobs": b = outer.blobs.get(p[5])
                self.send_response(200 if b else 404); b = b or b"{}"; self.send_header("Content-Type", kind); self.send_header("Content-Length", str(len(b)))
                if kind.startswith(OCI): self.send_header("Docker-Content-Digest", "sha256:" + hashlib.sha256(b).hexdigest())
                self.end_headers()
                if self.command == "GET": self.wfile.write(b)
        self.srv = http.server.ThreadingHTTPServer((addr, port), H); self.port = self.srv.server_address[1]
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()

    def blob(self, b):
        d = "sha256:" + hashlib.sha256(b).hexdigest(); self.blobs[d] = b; return d

    def image(self, name, cmd, ports=(), **conf):
        """name such as web:1 is called web:1 in the VM (docker.io/library/web:1)"""
        c = json.loads(json.dumps(self.base)); c["config"].update(Cmd=["sh", "-c", cmd], ExposedPorts={p: {} for p in ports}, **conf); c = json.dumps(c).encode()
        m = json.dumps(dict(schemaVersion=2, mediaType=OCI + "manifest.v1+json", config=dict(mediaType=OCI + "config.v1+json", digest=self.blob(c), size=len(c)),
                            layers=[dict(mediaType=OCI + "layer.v1.tar+gzip", digest=self.blob(self.layer), size=len(self.layer))])).encode()
        self.tags[name] = m; self.blob(m)
