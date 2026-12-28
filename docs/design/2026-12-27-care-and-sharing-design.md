# TinyNAS 0.13.0: easier recovery, one-button updates and more sharing

## Goal

Nine things the owner asked for together, in three groups

- **Never start over after a failure**: settings backup, an alert when the NAS is down, shutting down when the power is out and the UPS is running low
- **Easier and safer to look after**: signatures and an update button, two-step sign-in for the admin page
- **Does more**: temporary share links, previews, space limits per share, Time Machine

The old limits still hold: the system stays light, works both from USB and on Linux, and can go back to 0.12.0

## Decisions

### 1. Settings backup
One `.tnb` file, encrypted with AES-256-GCM and a key from the admin password (PBKDF2, 600,000 rounds). It holds config.json, the app's notification settings and the VPN identity

- *A separate password for the backup*: slightly safer, but people forget it by the day they need it. So it uses the admin password of the day it was made
- *Only letting users download it*: the person who never did is the one whose USB drive fails. So **a copy is also written to the data disks every time a setting changes**. A new USB drive with the old disks brings everything back with only the admin password

### 2. Signatures and new versions
Ed25519. The public key is built into the program and only the owner has the private key. The signature is in info.json (`.update` files) and in the header of `.run` files. Older versions don't know it and skip it

- Unsigned files can still be installed by hand, with the admin password and a warning, because people who build their own need this. Files with a **wrong** signature are always refused
- It checks the Releases page on GitHub once a day, sends nothing about the machine, and can be turned off. It **never installs by itself**. Someone has to press the button
- The list for a new version (`tinynas.json`) is signed as a whole and has the hash of every file, plugins included. So plugins can also be installed and updated from the web page

### 3. Alert when the NAS is down
A machine that is off can't warn anyone, so it opens the URL of a monitoring service (Healthchecks, Uptime Kuma) every 5 minutes, and that service alerts when it goes quiet. It isn't tied to one provider

### 4. UPS
Talks to USB directly through usbfs from Go, without NUT (several MB, and needs setting up). It supports two kinds that cover most homes: the HID Power Device standard (APC, CyberPower, Eaton) and Megatec Q1 (0665:5161, used by many brands). Only in the USB version. On Linux, shutting down is that machine's own business

### 5. Temporary share links
`/_s/<128-bit random code>`, read-only, always with an expiry date. Rights follow the person who made it: when they are deleted or lose access, the link dies right away. Links for outsiders go through the existing Funnel entry, which the admin must turn on first. Behind it there are still only links and the public website, and no other NAS page

### 6. Previews
Pictures are decoded in a separate process without rights and with a memory limit, one at a time. Results are kept on disk outside restore points. A camera picture's own thumbnail is used first. Supports JPEG, PNG, GIF and WebP, but not HEIC or video, which need large decoders

### 7. Space limits per share
| Way | Good | Bad |
|---|---|---|
| Count sizes ourselves from time to time and stop writing | Existing data isn't touched | Can go far over before it notices, and you can't delete files to get space back |
| Btrfs simple quota | Light | Doesn't count existing data |
| **Btrfs qgroup** | The kernel enforces it everywhere (SMB, web, plugins) | Shares must be subvolumes, and writing is slightly slower |

It uses qgroups, turned on only when some share has a limit. Existing shares are converted by taking a snapshot of the whole pool and moving the share up to be its root. This takes under a second however many files there are, and keeps all file properties. Restore points keep these shares as nested snapshots, so browsing and restoring work the same way

### 8. Time Machine
ksmbd doesn't answer the Apple extensions that Time Machine needs, so this is a **plugin** with Samba in its own sandbox that announces itself on the local network. People without a Mac don't carry it

### 9. Two-step sign-in
Standard TOTP (Google Authenticator and others), asked for when signing in to the admin page, with 8 single-use recovery codes. If the phone and the codes are lost: put an empty file named `reset-2fa` on the USB drive (or in the settings folder on Linux) and restart. Whoever can do that already holds the machine

## Not in this version

- RAID 5/6 and large apps in the system itself
- Updating without someone pressing the button
- Telling the UPS to cut power after shutdown: every brand differs, and there is no real one to try
- Links that let outsiders send files in
