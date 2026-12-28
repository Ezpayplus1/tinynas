# TinyNAS Implementation Plan

**Goal:** A USB image that boots into a NAS managed on a web page, as light as possible

**Architecture:** A kernel with a built-in initramfs. `/init` is one Go program (PID 1)
that mounts the system, gets an IP, opens the Btrfs pool, controls ksmbd and serves the web page.
Settings are in `config.json` on the USB drive's FAT partition

**Tech Stack:** Linux 6.18 LTS, Go (stdlib only), btrfs-progs, ksmbd-tools, syslinux

**Spec:** 2026-12-24-tinynas-design.md

## Global Constraints
- Image <= 40 MB, idle memory <= 100 MB, x86-64
- Formatting needs the matching disk name as confirmation and never touches the boot disk or a disk in use (checked on the server)
- No external dependencies in Go

## Review Focus
1. One of two disks is missing: it boots, files can be read, and the web page warns
2. The power fails while writing the config: the spare file is used
3. Odd share or user names (`../`, line breaks, `[`): refused
4. Deleting a share's last user: the share must not open to everyone
5. The boot USB drive fails or the password is forgotten: the pool can be used again without formatting

## Tasks
- [x] 1. Kernel: `build/kernel.fragment`, and `build/build.sh` checks that every requested option is really on
- [x] 2. Static tools: `btrfs.box`, `ksmbd.tools`
- [x] 3. `nasd/config.go`: `Load(dir)`, `Save(dir)`, name checks, password hashes (Review Focus 2, 3)
- [x] 4. `nasd/smb.go`: `smbConf(Config) string`, `ntHash(string) [16]byte` (Review Focus 4)
- [x] 5. `nasd/disk.go`, `nasd/pool.go`: disk list, superblock, creating/importing/replacing disks (Review Focus 1, 5)
- [x] 6. `nasd/dhcp.go`, `nasd/net.go`: DHCP with renewal
- [x] 7. `nasd/web.go`, `nasd/web/index.html`: API, sessions, web page in Thai
- [x] 8. `nasd/main.go`: boot order, power button, safe shutdown
- [x] 9. An image that boots with UEFI and BIOS, and `test/e2e.py` that tests in QEMU and measures memory
