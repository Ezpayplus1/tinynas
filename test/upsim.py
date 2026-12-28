"""Fake USB UPS: speaks the usbredir protocol to QEMU's usb-redir device. Values can change during a test"""
import socket, struct, threading

HID = bytes([0x05, 0x84, 0x09, 0x04, 0xa1, 0x01, 0x09, 0x24, 0xa1, 0x02, 0x05, 0x85, 0x15, 0x00,
    0x85, 0x0c, 0x75, 0x08, 0x95, 0x01, 0x26, 0xff, 0x00, 0x09, 0x66, 0xb1, 0x02, 0x75, 0x10, 0x27, 0xff, 0xff, 0x00, 0x00, 0x09, 0x68, 0xb1, 0x02,
    0x85, 0x16, 0x75, 0x01, 0x25, 0x01, 0x95, 0x04, 0x09, 0xd0, 0x09, 0x44, 0x09, 0x45, 0x09, 0x42, 0xb1, 0x02,
    0x05, 0x84, 0x95, 0x01, 0x09, 0x69, 0xb1, 0x02, 0x95, 0x03, 0xb1, 0x03, 0xc0, 0xc0])

class UPS:
    """megatec=False: HID Power Device  True: a 0665:5161 chip that takes the Q1 command"""
    def __init__(self, megatec=False):
        self.megatec, self.vid, self.pid = megatec, *((0x0665, 0x5161) if megatec else (0x051d, 0x0002))
        self.percent, self.seconds, self.ac, self.low, self.dead, self.asked = 100, 3600, True, False, False, 0
        self.report = bytes([0x06, 0, 0xff, 0x09, 1, 0xa1, 1, 0x75, 8, 0x95, 8, 0x09, 2, 0x81, 2, 0x09, 3, 0x91, 2, 0xc0]) if megatec else HID
        self.queue, self.cmd = b"", b""
        self.l = socket.create_server(("127.0.0.1", 0)); self.port = self.l.getsockname()[1]
        threading.Thread(target=self._loop, daemon=True).start()

    def args(self): return ["-chardev", f"socket,id=ups,host=127.0.0.1,port={self.port}", "-device", "usb-redir,chardev=ups,id=ups"]
    def close(self): self.l.close()

    def _loop(self):
        while True:
            try: c, _ = self.l.accept()
            except OSError: return
            try: self._serve(c)
            except (OSError, EOFError): pass

    def _serve(self, c):
        lock = threading.Lock()
        def send(t, body=b"", id=0):
            with lock: c.sendall(struct.pack("<III" if t == 0 else "<IIQ", t, len(body), id) + body)
        def need(n):
            b = b""
            while len(b) < n:
                d = c.recv(n - len(b))
                if not d: raise EOFError
                b += d
            return b
        send(0, b"upsim".ljust(64, b"\0") + struct.pack("<I", 1 << 4 | 1 << 5 | 1 << 6))  # xHCI needs packet sizes and 64-bit ids
        pad = lambda b, fill=0: bytes(b).ljust(32, bytes([fill]))
        send(4, struct.pack("<I", 1) + pad([0]) + pad([3]) + pad([0]) + pad([0]))  # One HID interface
        kinds = bytearray(b"\xff" * 32); kinds[0] = kinds[16] = 0; kinds[17] = 3  # ep0 in/out and 0x81 interrupt
        every = bytearray(32); every[17] = 10
        send(5, bytes(kinds) + bytes(every) + bytes(32) + struct.pack("<32H", *(8 for _ in range(32))))
        send(1, struct.pack("<BBBBHH", 1, 0, 0, 0, self.vid, self.pid))
        greeted = False
        while True:
            t, n = struct.unpack("<II", need(8)); id = struct.unpack("<Q", need(8))[0] if greeted else struct.unpack("<I", need(4))[0]; greeted = True; b = need(n)
            if t == 6: send(8, bytes([0, b[0]]), id)
            elif t == 7: send(8, bytes([0, 1]), id)
            elif t in (9, 10): send(11, bytes([0, b[0], 0]), id)
            elif t == 15:
                send(17, bytes([0, b[0]]), id); self.listening = True
                threading.Thread(target=self._pump, args=(send,), daemon=True).start()
            elif t == 16: send(17, bytes([0, b[0]]), id); self.listening = False
            elif t == 100:
                ep, req, kind, _, val, idx, length = struct.unpack("<BBBBHHH", b[:10]); data = b[10:]
                if self.dead: out = None
                elif kind & 0x80: out = self._in(kind, req, val, length)
                else: self._out(kind, req, val, data); out = b""
                bad = out is None; out = out or b""
                send(100, struct.pack("<BBBBHHH", ep, req, kind, 4 if bad else 0, val, idx, len(out) if kind & 0x80 else length) + (out if kind & 0x80 else b""), id)

    def _pump(self, send):
        import time
        n = 1
        while self.listening:
            if self.queue and not self.dead:
                d, self.queue = self.queue[:8], self.queue[8:]
                send(103, struct.pack("<BBH", 0x81, 0, len(d)) + d, n); n += 1
            time.sleep(.02)

    def _out(self, kind, req, val, data):
        if self.megatec and kind == 0x21 and req == 9:
            self.cmd += data.rstrip(b"\0")
            if self.cmd.endswith(b"\r"):
                self.asked += 1
                if self.cmd.startswith(b"Q1"):
                    self.queue = f"({'226.0' if self.ac else '000.0'} 195.0 226.0 014 49.0 24.5 30.0 {int(not self.ac)}{int(self.low)}001000\r".encode()
                self.cmd = b""

    def _in(self, kind, req, val, n):
        if kind == 0x80 and req == 6:
            text = lambda s: bytes([2 + 2 * len(s), 3]) + s.encode("utf-16le")
            iface = bytes([9, 4, 0, 0, 1, 3, 0, 0, 0, 9, 0x21, 0x10, 1, 0, 1, 0x22]) + struct.pack("<H", len(self.report)) + bytes([7, 5, 0x81, 3, 8, 0, 10])
            d = {0x100: struct.pack("<BBHBBBBHHHBBBB", 18, 1, 0x110, 0, 0, 0, 8, self.vid, self.pid, 0x100, 1, 2, 0, 1),
                 0x200: struct.pack("<BBHBBBBB", 9, 2, 9 + len(iface), 1, 1, 0, 0xa0, 50) + iface,
                 0x300: bytes([4, 3, 9, 4]), 0x301: text("Test Power"), 0x302: text("Back-UPS 650")}.get(val)
            return d and d[:n]
        if kind == 0x81 and req == 6 and val == 0x2200: return self.report[:n]
        if kind == 0xa1 and req == 1 and not self.megatec:
            self.asked += 1
            if val == 0x30c: return (bytes([0x0c, self.percent]) + struct.pack("<H", self.seconds))[:n]
            if val == 0x316: return bytes([0x16, self.ac | (not self.ac) << 2 | self.low << 3])[:n]
        if kind == 0x80 and req == 0: return b"\0\0"[:n]
        return None
