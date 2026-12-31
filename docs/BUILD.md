# Build, test and translate

## Build

Use Ubuntu 24.04, Go 1.27.4 or later and about 12 GB of free space. Only installing the packages needs root.

```bash
sudo apt-get install -y $(cat build/packages.txt)
```
```bash
bash build/build.sh all
```

The files to publish are in `dist/v<version>/`. Set the version with the `VERSION` variable. Its default and the versions of the downloaded sources are at the top of `build/build.sh`.

You can build one part at a time, for example after changing only `nasd`:

```bash
bash build/build.sh nasd && bash build/build.sh image
```

| Command | Makes |
|---|---|
| `tools`, `tailscale`, `nasd` | The programs in the image |
| `image` | The `.img` and `.update` files, from the results of the row above plus `kernel` and `extras` |
| `iso` | The ISO installer |
| `linux` | The installer for an existing Linux (`.run`), from the results of `tools`, `tailscale`, `nasd` and `notices` |
| `plugins` | All `.tnp` files |
| `kernel`, `extras` | The kernel, and the drivers and Wi-Fi parts that are unpacked when needed |
| `notices`, `sources` | Licence texts, and the sources of the GPL parts |
| `samba` | smbd for the Time Machine plugin (`plugins` calls it, 5-10 minutes the first time) |
| `dist` | Collects the files to publish |

## Signatures

With the update button, a NAS only trusts versions signed with the key that matches `build/release.pub`, which is built into the program. To sign while building, say where the private key is:

```bash
SIGN_KEY=~/tinynas-sign.key bash build/build.sh all
```

This adds `tinynas.json` (the list of versions and the hash of every file) and `tinynas.json.sig` to `dist/v<version>/`. Building without `SIGN_KEY` works, but a NAS treats the files as unsigned and the update button has no list to read.

- **Never put the private key in the repository.** Anyone who has it can publish fake versions to every NAS
- **If the key is lost, you can't sign the next version.** You then need a new pair, and users must update from a file once to get the new key. Keep copies in two places
- For a fork: make a new pair, replace `build/release.pub` and change `releaseBase` in `nasd/release.go`

```bash
go run build/sign.go key ~/tinynas-sign.key > build/release.pub
```

## Publish a version on GitHub

1. Actions tab → Build release → Run workflow → enter the version. To let GitHub sign it, first save the content of the private key as a secret named `SIGN_KEY`. Anyone who can change workflows in the repository could extract this key, so build and sign on your own machine if that worries you
2. When it finishes there is a draft release. Try the files on a test machine, then press Publish
3. After publishing, two workflows do the rest: "Attach GPL sources" adds the sources of the GPL parts, and "Update installer branch" puts this version in the `installer` branch that `git clone` uses

If you build yourself and attach files by hand, attach every file in `dist/v<version>/`, including `ubuntu-sources.txt`, which the workflow uses to find the matching sources.
**`tinynas.json` and `tinynas.json.sig` must always be in the release marked Latest.** Each NAS reads `releases/latest/download/` and says it can't check for new versions if they are missing. Don't change files after signing, or the hashes won't match.
If attaching the sources fails, open Actions → Attach GPL sources → Run workflow and enter the same tag, such as `v0.9.0`. Other files in the release aren't touched.
The `installer` branch is overwritten completely each time and always has one commit, so don't keep anything else in it. To go back to an older version, run "Update installer branch" yourself with that version's tag.
If the Ubuntu archive no longer has the source version used in the build, the script looks in the archive's history, up to half a year back.

## Translations

English is written in the code. Other languages are in one file each, `nasd/lang/<code>.json`. To add one, copy `th.json`, translate the values and build. The language menu shows it by itself.

- `name` is how the language calls itself, and `locale` sets the format of dates and numbers
- `server` has messages from the NAS, `pages` has the text of each web page
- The keys are the English text and must not change. Keep `{0}` and `{1}`, in any order
- Plugins keep their translations in `i18n` in their own `plugin.json` ([how](PLUGINS.md#translations))
- The Linux installer has its messages in `build/linux/install.sh` and `uninstall.sh`, in English and Thai only

Text without a translation shows in English. `go test ./...` in `nasd` and `plugins` checks that nothing is missing or left over.

When you add text to a page, use `T('Text')`, `` T`Text ${value}` `` or `{{t:Text}}` in plain HTML. In Go, write the message in English where it is made. Write plurals as `file(s)`.

## Tests

```bash
(cd nasd && go test ./...) && (cd plugins && go test ./...)
```

The full tests boot the real image in QEMU. Without suite names, all of them run.

```bash
sudo apt-get install -y qemu-system-x86 ovmf smbclient
```
```bash
python3 test/e2e.py access update plug
```

Some suites need more:

| Suites | Need |
|---|---|
| `docker`, `dockernet`, `dockerui`, `dockerlinux` | `bash build/build.sh plugins` first. They download busybox from Docker Hub the first time. `dockernet` and `dockerui` need root and `dnsmasq-base`, and `dockerlinux` uses `bash test/ubuntu.sh docker` |
| `wifi`, `wifisame` | `bash build/build.sh testwifi` first, and Node + Playwright |
| `ipv6`, `ipv6linux` | `bash test/ubuntu.sh noble` and `bash build/build.sh plugins` first |
| `app`, `funnel`, `linuxfunnel`, `update`, `updatebad`, `usbio`, `raidui`, `linuxui`, `linuxupdate*` | `bash build/build.sh testupdates` first |
| `isocd`, `isousb`, their `efi` versions, `isosata`, `isonvme`, `isovirtio` | `bash build/build.sh iso` first |
| `vpn`, `app`, `funnel`, `linuxfunnel` | root, `.cache/hs/headscale`, and `.cache/tsbin/{tailscale,tailscaled,derper}` built from the Tailscale source |
| `app`, `funnel`, `linuxfunnel` | `.cache/hs/pebble` from `bash test/pebble.sh .cache/hs/pebble`, Node + Playwright, `libnss3-tools`, `python3-cryptography` |
| `lang`, `langth`, `langsetup`, `linuxlang` | `bash build/build.sh plugins` first, and Node + Playwright. `linuxlang` also needs `bash test/ubuntu.sh noble` |
| `settings`, `quota`, `links`, `ups` | `ups` uses the simulated UPS in `test/upsim.py` |
| `release`, `linuxextra*` | `bash build/build.sh testupdates` first, and Node + Playwright. `linuxextra*` uses the Ubuntu prepared by `bash test/ubuntu.sh` |
| `timemachine`, `linuxtime` | `bash build/build.sh plugins` first |
| `plug` | `litmus` (that part is skipped without it) |
| `plugbackup`, `plugui` | `.cache/hs/rest-server` from restic/rest-server |
| `pluglan`, `plugui` | root, `iproute2`, `dnsmasq-base`, and Node + Playwright for `plugui` |
| `termui`, `raidui` | Node + Playwright |
| `upgrade`, `shipped`, `shipped5`-`shipped16`, `linuxupdate11` | The published files of 0.3.0 and 0.4.0-0.13.0 in `dist/` |
| `linux*` | `bash test/ubuntu.sh` first (downloads Ubuntu 24.04 and 26.04 and prepares the machines, uses `xorriso`, `openssh-client` and 5 GB of space). `linuxvpn*` need the same as `vpn`, and `linuxui` needs Node + Playwright |

## Code map

| Files | What they do |
|---|---|
| `nasd/main.go` | init, power button |
| `nasd/disk.go`, `pool.go`, `raid.go` | Disks, Btrfs and RAID |
| `nasd/smb.go` | Controls ksmbd |
| `nasd/dhcp.go`, `net.go`, `netcfg.go`, `net6.go` | Network, static IP, IPv6 |
| `nasd/wifi.go`, `extras.go`, `build/modindex.py` | Wi-Fi and loading drivers when needed |
| `nasd/update.go`, `fatfix.go`, `build/grub.cfg` | Two-slot updates and going back, recovering USB space after a power cut |
| `nasd/hostupdate.go`, `build/linux/guard.sh` | Updating and going back on Linux |
| `nasd/vpn.go`, `firewall.go`, `ntp.go` | Tailscale, firewall, clock |
| `nasd/plugin.go` | Plugin packages, rights, turning on and off |
| `nasd/plugin_run.go` | The plugin sandbox (namespaces, cgroups) |
| `nasd/docker.go`, `plugins/docker/` | Docker rights: the dockerd sandbox, container networks, passing on the machine's socket |
| `nasd/plugin_web.go` | Checks access and passes requests to plugin pages |
| `nasd/funnel.go` | Public website: the entry from Tailscale Funnel, serve settings in tailscaled, trying it from the internet |
| `nasd/release.go`, `build/sign.go` | Signatures, checking for new versions, downloading and installing them and plugins |
| `nasd/i18n.go`, `nasd/lang/`, `plugins/host/lang.go` | Languages |
| `nasd/backup.go`, `totp.go` | Encrypted settings backup, two-step sign-in |
| `nasd/links.go`, `web/link.html`, `thumbs.go` | Temporary share links, previews decoded in a separate process |
| `nasd/quota.go` | Space limits per share with qgroups, turning shares into subvolumes |
| `nasd/heartbeat.go`, `ups.go` | Alert when the NAS is down, UPS over USB |
| `plugins/timemachine/` | Time Machine: smbd settings and Bonjour announcements |
| `nasd/snapshot.go`, `health.go`, `notify.go`, `care.go` | Restore points, SMART/scrub, notifications, regular care |
| `nasd/terminal.go`, `web/terminal.html`, `build/busybox.fragment` | The terminal and its commands |
| `nasd/host.go`, `hostdisk.go`, `hostnet.go` | Running on an existing Linux: namespaces, disks in use, a firewall for NAS ports only |
| `build/linux/` | The installer, uninstaller and systemd service |
| `nasd/config.go` | Settings on the USB drive |
| `nasd/files.go`, `web/files.html` | The file app for users |
| `nasd/https.go`, `webapp.go`, `push.go`, `web/sw.js` | The phone app: certificates, long sessions, Web Push |
| `nasd/install.go`, `web/install.html`, `build/grub-iso.cfg` | The ISO installer |
| `nasd/web.go`, `web/index.html` | The API and admin page |
| `plugins/` | The project's own plugins |
| `build/patches/` | Patches so that ksmbd decides access by VPN address and reports a full disk when a share reaches its limit, Samba runs without root, and BusyBox keeps a half-typed line when the screen changes size |
| `build/xterm.sh` | Makes `nasd/web/xterm.js.gz` again for a new xterm.js version |
| `test/` | Tests in QEMU |
