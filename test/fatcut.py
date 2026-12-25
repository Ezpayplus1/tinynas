"""ตรวจว่าไฟดับได้ทุกจังหวะระหว่างเขียน USB บูต: เล่นบันทึกการเขียนของ QEMU (blklogwrites) ทีละครั้ง แล้วตรวจ FAT16 หลังทุกครั้ง"""
import struct, hashlib, json
START = 1 << 20  # พาร์ทิชันเริ่มที่ 1 MB

def writes(log):
    """(ตำแหน่ง, ข้อมูล, flush) ตามลำดับที่ลงสื่อ"""
    b = open(log, "rb").read(); assert struct.unpack_from("<Q", b)[0] == 0x6a736677736872, "ไม่ใช่บันทึกการเขียน"
    size = struct.unpack_from("<I", b, 24)[0]; p = size
    while p + 32 <= len(b):
        sec, n, flags, _ = struct.unpack_from("<4Q", b, p); p += size
        if not n and not flags: break
        d = b"" if flags & 4 else b[p:p + n * size]; p += len(d); yield sec * size, d, bool(flags & 3)

class Fat:
    def __init__(self, img):
        self.b = img; g = lambda f, o: struct.unpack_from(f, img, START + o)[0]
        bps, self.spc, res, nf, root, spf = g("<H", 11), g("B", 13), g("<H", 14), g("B", 16), g("<H", 17), g("<H", 22)
        self.fat = START + res * bps; self.copy = self.fat + spf * bps; self.root = self.fat + nf * spf * bps; self.nroot = root * 32
        self.data = self.root + self.nroot; self.cl = self.spc * bps; self.n = spf * bps // 2
    def chain(self, c, why):
        out = []
        while c < 0xfff8:
            if not 2 <= c < self.n: raise AssertionError(f"{why}: ชี้ไปที่ว่างหรือนอกตาราง (คลัสเตอร์ {c} ลำดับ {len(out)})")
            if c in self.used: raise AssertionError(f"{why}: ใช้ที่เดียวกับ {self.used[c]}")
            self.used[c] = why; out.append(c); c = struct.unpack_from("<H", self.b, self.fat + 2 * c)[0]
        return out
    def files(self):
        """{ชื่อ: ข้อมูล} ล้มเหลวถ้าตาราง FAT กับรายชื่อไฟล์ขัดกัน"""
        self.used = {}; out = {}
        def walk(raw, where):
            long = ""
            for i in range(0, len(raw), 32):
                e = raw[i:i + 32]
                if e[0] == 0: break
                if e[0] == 0xe5: long = ""; continue
                if e[11] == 15: long = (e[1:11] + e[14:26] + e[28:32]).decode("utf-16-le", "replace").split("\0")[0] + long; continue
                name = long or (e[:8].decode("latin1").strip() + "." + e[8:11].decode("latin1").strip()).strip(".").lower(); long = ""
                if e[11] & 8 or e[0] == 0x2e: continue
                c, size = struct.unpack_from("<HI", e, 26); p = where + name; ch = self.chain(c, p) if c else []
                if e[11] & 16: walk(b"".join(self.b[self.data + (x - 2) * self.cl:][:self.cl] for x in ch), p + "/"); continue
                if len(ch) * self.cl < size: raise AssertionError(f"{p}: ยาว {size} แต่มีที่แค่ {len(ch) * self.cl}")
                out[p] = (ch, size)
        walk(bytes(self.b[self.root:self.root + self.nroot]), ""); return out
    def read(self, f): return b"".join(self.b[self.data + (c - 2) * self.cl:][:self.cl] for c in f[0])[:f[1]]

def check(before, log, old, new):
    """เล่นทีละการเขียน old, new คือชื่อโฟลเดอร์ช่องที่ใช้อยู่และช่องที่กำลังเขียน คืน (จำนวนครั้ง, ครั้งที่พัง, คลัสเตอร์ที่ไม่มีเจ้าของตอนจบ)"""
    img = bytearray(open(before, "rb").read()); mv = memoryview(img); f = Fat(mv); keep = {n: bytes(f.read(x)) for n, x in f.files().items() if n.startswith((old + "/", "grub/grub.cfg", "efi/", "EFI/"))}
    assert old + "/kernel" in keep and "grub/grub.cfg" in keep, sorted(keep)
    bad = []; n = 0; held = None
    for off, d, _ in writes(log):
        if not d: continue
        img[off:off + len(d)] = d; n += 1
        meta = off < f.data or len(d) <= 4096
        if not meta and n % 16: continue  # ข้อมูลก้อนใหญ่ไม่แตะตาราง ตรวจเป็นระยะก็พอ
        try:
            now = f.files()
            at = {k: now.get(k) for k in keep}
            if at != held:
                for k, v in keep.items(): assert at[k] and bytes(f.read(at[k])) == v, f"{k} ของรุ่นที่ใช้อยู่เปลี่ยน"
                held = at
            if new + "/info.json" in now and now[new + "/info.json"][1]:  # มีป้ายแล้ว ของข้างในต้องครบ
                try: want = json.loads(f.read(now[new + "/info.json"]))["files"]
                except ValueError: want = {}  # ป้ายยังเขียนไม่จบ ระบบถือว่าช่องนี้ว่าง
                for k, h in want.items(): assert new + "/" + k in now and hashlib.sha256(f.read(now[new + "/" + k])).hexdigest() == h, f"มี info.json แต่ {k} ไม่ครบ"
        except AssertionError as e: bad.append((n, str(e)))
    f.files(); return n, bad, sum(1 for c in range(2, f.n) if struct.unpack_from("<H", img, f.fat + 2 * c)[0] and c not in f.used)
