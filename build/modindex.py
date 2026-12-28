#!/usr/bin/env python3
"""modindex.py module-folder firmware-folder WHENCE result.json: an index of modules and firmware, used by nasd to choose what to unpack.
Ends with an error if a Wi-Fi driver has no firmware file at all"""
import json, os, subprocess, sys
kernel, fwdir, whence, out = sys.argv[1:]
mods, paths = {}, {}
for d, _, files in os.walk(kernel):
    for f in files:
        if f.endswith(".ko"): paths[f[:-3].replace("-", "_")] = os.path.join(d, f)
fw = {n: n for n in sorted(os.path.relpath(os.path.join(d, f), fwdir) for d, _, files in os.walk(fwdir) for f in files)}
for l in open(whence, encoding="utf-8"): # some drivers ask for old names. linux-firmware says which file an old name points to
    if l.startswith("Link: "):
        name, to = l[6:].strip().split(" -> ")
        to = os.path.normpath(os.path.join(os.path.dirname(name), to))
        if to in fw: fw[name.replace("\\ ", " ")] = to
info = {}
for n, p in paths.items():
    raw = subprocess.run(["objcopy", "-O", "binary", "--only-section=.modinfo", p, "/dev/stdout"], stdout=subprocess.PIPE, check=True).stdout
    i = info[n] = {}
    for e in raw.decode().split("\0"):
        k, eq, v = e.partition("=")
        if eq: i.setdefault(k, []).append(v)
def deps(n, seen):
    for d in filter(None, info[n].get("depends", [""])[0].split(",")):
        d = d.replace("-", "_")
        if d not in seen: deps(d, seen); seen.append(d)
    return seen
# iwlwifi picks one of these after reading the firmware, then calls modprobe, which doesn't exist here
after = {"iwlwifi": ["iwldvm", "iwlmvm", "iwlmld"]}
bad = []
for n in sorted(info):
    m = mods[n] = {}
    if x := deps(n, []): m["deps"] = x
    if x := [a for a in info[n].get("alias", []) if a.startswith(("pci:", "usb:"))]: m["alias"] = x
    if n in after: m["after"] = after[n]
    need = info[n].get("firmware", [])
    if need and not any(f in fw for f in need): bad.append(f"{n}: {need}")
json.dump({"modules": mods, "firmware": fw}, open(out, "w"), separators=(",", ":"))
for b in bad: print("no firmware for", b, file=sys.stderr)
sys.exit(bool(bad))
