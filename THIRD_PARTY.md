# Third-party software

The code in this repository is under the MIT licence (see `LICENSE`), except the patches in
`build/patches/`, which modify GPL programs and are under the same licence as the program they patch (GPL-2.0, and GPL-3.0-or-later for Samba).

The built files (`.img.gz`, `.update`, `.vmware.zip`, `.iso`, `.run`, `.tnp`) also contain these programs.
`build/build.sh` downloads their source at the versions named there.

## In the system image

| Program | Licence | Source |
|---|---|---|
| Linux (with `linux-ksmbd-peer-addr.patch` and `linux-ksmbd-quota.patch`) | GPL-2.0 with syscall note | https://github.com/gregkh/linux |
| ksmbd-tools (with two patches) | GPL-2.0 | https://github.com/cifsd-team/ksmbd-tools |
| btrfs-progs | GPL-2.0 | https://github.com/kdave/btrfs-progs |
| smartmontools | GPL-2.0-or-later | https://github.com/smartmontools/smartmontools |
| BusyBox (with `busybox-keep-line-on-resize.patch`) | GPL-2.0 | https://github.com/mirror/busybox |
| xterm.js and its fit add-on (`nasd/web/xterm.js.gz`, made by `build/xterm.sh`) | MIT, notice inside the file | https://github.com/xtermjs/xterm.js |
| wpa_supplicant | BSD-3-Clause | http://archive.ubuntu.com/ubuntu/pool/main/w/wpa/ |
| wireless-regdb (`build/regdb`) | ISC | https://git.kernel.org/pub/scm/linux/kernel/git/wens/wireless-regdb.git |
| OpenSSL (Ubuntu package, linked into wpa_supplicant) | Apache-2.0 | https://launchpad.net/ubuntu/+source/openssl |
| GRUB (Ubuntu package) | GPL-3.0-or-later | https://launchpad.net/ubuntu/+source/grub2 |
| glibc, GLib, libnl, libblkid, libuuid, zlib (Ubuntu packages, linked statically) | LGPL-2.1, BSD-3-Clause, Zlib | https://launchpad.net/ubuntu |
| tailscaled | BSD-3-Clause | https://github.com/tailscale/tailscale |
| Go standard library and modules in `nasd/go.mod` | BSD-3-Clause, Apache-2.0, MIT, ISC | see `nasd/go.mod` |
| Network card firmware (Realtek, Broadcom) | redistributable, notices inside `build/firmware-20261124.tar.gz` | https://gitlab.com/kernel-firmware/linux-firmware |
| Wi-Fi firmware (Intel, Realtek, MediaTek, Atheros, Ralink), listed in `build/wifi-firmware.sha256` | redistributable, texts in `licenses.txt` | https://gitlab.com/kernel-firmware/linux-firmware |
| Mozilla CA certificates | MPL-2.0 | Ubuntu package `ca-certificates` |

The Linux installer (`.run`) contains the same programs except Linux, GRUB, the Wi-Fi parts and the firmware, and has the licence texts
at `/opt/tinynas/app/licenses.txt` after installation.

## In the plugins

| Plugin | Program | Licence | Source |
|---|---|---|---|
| docker | Docker Engine (moby) | Apache-2.0 | https://github.com/moby/moby |
| docker | containerd | Apache-2.0 | https://github.com/containerd/containerd |
| docker | runc | Apache-2.0 | https://github.com/opencontainers/runc |
| docker | Docker Compose | Apache-2.0 | https://github.com/docker/compose |
| docker | tini (`docker-init`) | MIT | https://github.com/krallin/tini |
| docker | libseccomp (Ubuntu package, linked into runc) | LGPL-2.1 | https://launchpad.net/ubuntu/+source/libseccomp |
| backup | restic | BSD-2-Clause | https://github.com/restic/restic |
| media | dms | BSD-3-Clause | https://github.com/anacrolix/dms |
| sync | Syncthing | MPL-2.0 | https://github.com/syncthing/syncthing |
| timemachine | Samba (with `samba-rpcd.patch`) | GPL-3.0-or-later | https://github.com/samba-team/samba |
| timemachine | GnuTLS, nettle, GMP, libtasn1, libidn2, libunistring, p11-kit, libffi, libxcrypt, zlib, glibc (Ubuntu packages) | LGPL-2.1-or-later, LGPL-3.0-or-later, MIT, BSD-3-Clause, Zlib | https://launchpad.net/ubuntu |

Each `.tnp` file carries the full licence texts of everything linked into it in `licenses.txt`.
For the system image, `licenses.txt` is attached to each release.

## Source code for GPL, LGPL and MPL parts

Every release has `tinynas-<version>-gpl-sources.tar`, added by `.github/workflows/sources.yml`.
It holds the exact upstream source, the Ubuntu source packages and the scripts used to build them.
To make it yourself: `bash build/build.sh sources`.

If you publish built files somewhere else, publish that archive next to them.
