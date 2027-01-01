# TinyNAS

English | [ภาษาไทย](docs/th/README.md)

TinyNAS is a small NAS for x86-64 PCs and mini PCs. You manage everything on a web page and add features with plugins. Boot it from a USB drive to turn a whole machine into a NAS, or install it as one service on a Linux machine you already use.

Inside is a Linux kernel and one Go program running as PID 1, with Btrfs, SMB (ksmbd) and Tailscale. The interface is in English and Thai, and [other languages can be added](docs/BUILD.md#translations).

![The plugins section of the admin page](docs/images/plugins.png)

## What it does

**In the main system**
- Shares files over SMB with Windows, Mac and phones. You decide who can edit, who can only view and who gets no access
- Uses one disk or one of five RAID types (Btrfs). You can change the type later and keep your files. It checks for damaged data and watches disk health by itself
- Makes a restore point every hour, so you can bring back deleted or changed files on the web page
- Works from anywhere through Tailscale without opening ports on your router
- Sends files to others with temporary links that expire by themselves. Each share can have a space limit
- Hosts a website from the NAS and gives you a link anyone can open (off by default)
- Has a file page for computers and phones, with previews, uploads and drag to move. You can install it as an app (PWA) that sends notifications
- Lets you name the NAS. Everyone can choose their own colors and themes in the app, or write a theme
- Has a terminal on the admin page with more than 100 commands for files, disks and the network
- Tells you about new versions and updates with one button, from signed files. If a new version doesn't work fully, the old one comes back by itself
- Keeps an encrypted backup of its settings on the data disks, so you can restore everything if the USB drive fails
- Alerts you when the NAS goes down, shuts down before the UPS battery runs out, and can ask for a second code on the admin page
- Supports IPv6, and Wi-Fi when booted from USB

**As plugins**, so you install only what you use

| File | What it does |
|---|---|
| `docker-*.tnp` | Runs apps from Docker images with a form or a compose file |
| `web-*.tnp` | Hosts a static website from a share |
| `webdav-*.tnp` | Connects the NAS as a drive and lets phone apps back up photos by themselves |
| `backup-*.tnp` | Sends an encrypted backup to the cloud or another machine every day (restic) |
| `media-*.tnp` | Plays movies, music and pictures on TVs (DLNA) |
| `sync-*.tnp` | Keeps folders in sync with computers and phones (Syncthing) |
| `timemachine-*.tnp` | Backs up Macs with Time Machine |

Each plugin runs in a sandbox. It only sees the shares you choose, has a memory limit, and needs permission to use the network. Docker is the exception: it has full rights over the machine, so turning it on asks for the admin password.

## Install

| Way | Good for | File |
|---|---|---|
| [Boot from USB](#boot-from-usb) | A machine that is only a NAS | `tinynas-*.img.gz` |
| [ISO installer](#iso-installer) | A virtual machine, or a system on an internal disk | `tinynas-*.iso` |
| [On an existing Linux](#on-an-existing-linux) | A machine that also does other things | `git clone` or `tinynas-*-linux.run` |

### On an existing Linux

```bash
git clone --depth 1 -b installer https://github.com/Ezpayplus1/tinynas
```
```bash
sudo sh tinynas/tinynas-linux.run
```

You can also download `tinynas-*-linux.run` from [Releases](../../releases) and run it with `sudo sh`.

Then open the address the installer prints and choose storage: whole empty disks, or free space set aside on the machine. The installer doesn't touch your IP settings, firewall, Samba or files, and you can remove everything it added. It is tested with Ubuntu 24.04 and 26.04. See the [Linux guide](docs/LINUX.md).

### Boot from USB

You need an x86-64 PC, a USB drive of 128 MB or more, at least one data disk and a network cable ([no cable? use Wi-Fi](docs/GUIDE.md#wi-fi)).

1. Download `tinynas-*.img.gz` from [Releases](../../releases) and write it to the USB drive with [balenaEtcher](https://etcher.balena.io/) (**everything on the USB drive is erased**)
2. Turn off Secure Boot in BIOS/UEFI, plug in the network cable and boot from the USB drive. Leave the drive plugged in, because the settings live on it
3. Open `http://<IP>/admin` from another device. The IP is on the NAS screen and in your router's list (the name is `tinynas`)
4. Set the admin password right away. Until you do, the first person on your network to open this page can set it
5. Create storage (**everything on the chosen disks is erased**), then add a user, then add a share
6. Open your files: `http://<IP>` in a browser, `\\<IP>\share-name` on Windows, or `smb://<IP>/share-name` on a Mac

To switch to Thai, use the 🌐 menu on the first page.

### ISO installer

Use this for a virtual machine, or to put the system on an internal disk instead of a USB drive. The system takes **a whole drive** (128 MB or more) that can't hold your files, so you need at least one more disk for them. A small one is best.

1. Download `tinynas-*.iso` from [Releases](../../releases). Attach it to the virtual machine as a CD, or write it to a USB drive with balenaEtcher
2. Turn off Secure Boot, give the machine at least 512 MB of memory and boot from the ISO. In a virtual machine, choose a SATA, NVMe or VirtIO disk and a bridged e1000e or VirtIO network card. VMware's own SCSI disks and vmxnet3 card don't work
3. The screen shows an IP. Open `http://<IP>` from another device on your network, choose the drive for the system, type its name to confirm and install (**everything on that drive is erased**)
4. Shut down, remove the ISO and turn the machine on again. If it doesn't start, choose the drive in the boot menu
5. Go on from step 3 of [Boot from USB](#boot-from-usb)

Until you finish, anyone on your network can open the installer page. It refuses to erase a data disk made by TinyNAS when booted from USB or its own drive. It can erase everything else, including an old TinyNAS system drive with its settings and a Linux disk with space set aside for TinyNAS, so read what the page says about the drive before you confirm.

If you move the system to a new drive, unplug the old one before you start the new one. With two system drives, TinyNAS stops and asks you to remove one. Updates later work from the admin page as usual, so you don't need a new ISO.

**To try it in VMware first**, download `tinynas-*-vmware.zip`, unzip it and open `TinyNAS.vmx`.

**If you already run TinyNAS 0.13 or later**, press "Download version" on the admin page. From 0.4 to 0.12, go to the admin page → System version → Update from file and choose `tinynas-*.update`.

## Documentation
- [User guide](docs/GUIDE.md) for the phone app, share links, RAID, Wi-Fi, VPN, each plugin, UPS, two-step sign-in, settings backup, updates and troubleshooting
- [Install on an existing Linux](docs/LINUX.md) for what changes on the machine, updating, removing and troubleshooting
- [Write a plugin](docs/PLUGINS.md)
- [Build, test and translate](docs/BUILD.md)
- [Changelog](CHANGELOG.md) and [design notes](docs/design)

Every document is also in [Thai](docs/th/README.md).

## Limits
- This project is new. It is tested automatically in QEMU but has run on few real machines. **Always keep a copy of important data somewhere else**
- RAID and restore points don't replace a backup. If every disk fails, the machine is stolen or there is a fire, the data is gone. Use the offsite backup plugin too
- Use it only on a network you trust. **Never open its ports to the internet.** On the local network the web page is plain HTTP (over VPN it is encrypted). The firewall only accepts home and VPN addresses, but it can't help if your router rewrites source addresses
- Anyone with the admin password can do anything to the machine through the terminal. On an existing Linux they can also replace a program that runs as root through web updates ([you can turn this off](docs/LINUX.md#updating)). Use a long password you don't use elsewhere, turn on [two-step sign-in](docs/GUIDE.md#two-step-sign-in-for-the-admin-page), and open the admin page over VPN if you don't trust every device on your network
- Keep the USB drive (or `/var/lib/tinynas` on Linux) safe. It holds the VPN key, the certificate key and SMB password hashes in a format that SMB requires and that is easy to guess back. If you lose the drive, remove the `tinynas` machine on the Tailscale Machines page and change everyone's password
- Files installed with the button on the admin page have their signature checked. Unsigned update files and `.tnp` files you choose yourself can still be installed, so only use sources you trust
- Time Machine hasn't been tried with a real Mac, nor the UPS support with a real UPS, only with simulators
- The USB version needs DHCP the first time. Wi-Fi has only been tested with simulated cards
- There is no RAID 5/6, because the Btrfs version can lose data when the power fails. Networks with only IPv6 aren't supported
- Firmware for Realtek and Broadcom network cards is included. If your card isn't supported, the screen shows a code such as `10ec:8125`. Please open an issue with that code

## License
The code of this project is under [MIT](LICENSE). The patches in `build/patches/` are GPL like the programs they change.
Built files also contain other people's programs. See [THIRD_PARTY.md](THIRD_PARTY.md).
