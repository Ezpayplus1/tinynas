# Install on an existing Linux

Use this when you already have a Linux machine and don't want to give all of it to a NAS. TinyNAS runs as one service on it. The admin page, phone app, VPN, plugins and restore points work like in the version that boots from USB.

## What you need
- An x86-64 machine with systemd and kernel 5.15 or later
- The `ksmbd` kernel module, if you want network drives (SMB). Ubuntu includes it. Without it the file page and plugins still work, and the installer tells you
- One empty disk, or at least 6 GB of free space on the machine

Tested with Ubuntu 24.04 and 26.04 in VMs. Other distributions that match this list should work but haven't been tried. Docker, LXC and WSL don't work.

## Install
With `git` (if you don't have it: `sudo apt update && sudo apt install git`)

```bash
git clone --depth 1 -b installer https://github.com/Ezpayplus1/tinynas
```
```bash
sudo sh tinynas/tinynas-linux.run
```

The `installer` branch only holds the ready-made installer of the latest version, about 15 MB, so there is nothing to build. If the repository is private, sign in to GitHub on that machine first, for example with `gh auth login`.

Without git: download `tinynas-*-linux.run` from [Releases](../../../releases) and run it in the folder where you saved it.

```bash
sudo sh tinynas-0.16.1-linux.run
```

After installing

1. Open the address the installer prints, such as `http://192.168.1.20/admin`, and **set the admin password right away**. Until you do, the first person on your network to open this page can set it
2. Choose one kind of storage
   - **Use whole empty disks.** **Everything on those disks is erased.** You can't choose disks that Linux is using, but you can choose disks that aren't open, such as the Windows disk of a dual-boot machine. Those show what is on them, including Windows. **If you aren't sure, don't choose it**
   - **Use free space on this machine.** This sets aside space as one file and doesn't touch your existing files. You can add space later but not shrink it, and at least 5 GB is left for the machine
3. Add a user, then add a share

If port 80 is taken, the installer picks 8080. You can also choose the port yourself.

```bash
sudo sh tinynas/tinynas-linux.run --port 8090
```

If the machine has a firewall (ufw or firewalld), the installer prints the commands that open the ports, for you to run. Plugins with their own page need more ports, such as 8080-8084.

The installer speaks English, or Thai if the machine is set to Thai (`LANG=th_TH.UTF-8`).

## Open files on the machine itself
Open `smb://localhost/share-name` in the file manager, or the web page at `http://localhost`.

The files are in `/srv/tinynas` and belong to a system user named `tinynas`. Other users can't read them directly. To copy a lot into the NAS, run these two lines (change `photos` and `docs` to yours).

```bash
sudo cp -r ~/photos /srv/tinynas/docs/
```

```bash
sudo chown -R tinynas:tinynas /srv/tinynas/docs/photos
```

## Updating
**From the web page (since 0.11).** You don't have to be at the machine, because this works over VPN
1. Admin page → "System version" → "Download version X" if there is a new one (since 0.13), or "Update from file" and choose `tinynas-X-linux.run`
2. Enter the admin password and switch. TinyNAS restarts in under a minute. Linux doesn't reboot
3. If the new version doesn't work fully, the old one comes back by itself and you see why
4. The previous version stays on the machine. Press "Switch to this version" to go back

**Good to know:** an update runs as root, so **someone who knows the NAS admin password can replace a program that runs as root on this Linux machine**. If you don't want that, turn it off and update with the command instead (the Docker plugin then stops working for the same reason). Turn it on again with `--web-update`.

```bash
sudo sh tinynas/tinynas-linux.run --no-web-update
```

**With a command.** Run the new version's installer over the old one. Settings and data are kept. If the new version doesn't start, the installer goes back to the old one.
Moving from 0.10 or older to 0.11 needs this the first time.

If you installed with git, run this where you cloned it (`git pull` doesn't work, because the branch only keeps the latest version).

```bash
git -C tinynas fetch --depth 1 && git -C tinynas reset --hard origin/installer
```
```bash
sudo sh tinynas/tinynas-linux.run
```

## Uninstall

```bash
sudo sh /opt/tinynas/app/uninstall.sh
```

Data and settings stay, and work again as soon as you reinstall. To delete them for good, delete `/var/lib/tinynas` yourself (**if you used free space on the machine, the data file is in there too**).

## Control the service

| To | Command |
|---|---|
| See its state | `systemctl status tinynas` |
| Read the log | `journalctl -u tinynas -n 50` |
| Stop / start | `sudo systemctl stop tinynas` / `sudo systemctl start tinynas` |
| Change the port | Run the same installer again with `--port` |

## What changes on the machine, and what doesn't

| Added | For |
|---|---|
| `/opt/tinynas` | The program |
| `/var/lib/tinynas` | Settings, and the storage file if you chose free space |
| `/srv/tinynas` | Where the storage is mounted |
| `tinynas.service` and the system user `tinynas` | Running the program |
| `/etc/udev/rules.d/61-tinynas.rules` | Keeps the Linux desktop from asking about the NAS disks |
| An nftables table named `tinynas` | Lets only home and VPN reach the NAS ports |

**Not touched:** IP, DNS, the clock, the machine's name, your firewall rules, your Samba and web servers, and disks in use. The admin page has no buttons to shut down or reboot the machine.

## The Docker plugin on Linux
The plugin uses the Docker installed on the machine and doesn't bring its own. If there is none, the plugin's page shows the command to install it.

- Containers you already have show on that page too. You can stop or delete them, but TinyNAS doesn't touch them by itself and never overwrites a project with the same name
- Apps you created keep running after you turn off or remove the plugin, because they belong to the machine's Docker. If you no longer need them, delete them on that page before removing the plugin. Their files go away with the plugin
- Container ports depend on the machine's firewall and Docker. TinyNAS only controls its own VPN. If the machine has a public IP, those ports may be open to the internet

Everything else is as in the [guide](GUIDE.md#docker).

## Differences from the version that boots from USB
- **The terminal** on the admin page only sees the NAS and can only write in shares, so knowing the NAS password doesn't make someone an admin of the whole machine this way (but see [updating from the web page](#updating)). For disk-level work use the Linux terminal, for example `sudo btrfs filesystem usage /srv/tinynas`
- **Existing Samba** can't share port 445 with TinyNAS. If Samba is running, TinyNAS network drives wait and open by themselves within half a minute after Samba stops
- **Existing Tailscale** is used as it is, so there is no VPN to turn on in the admin page. If you install it later, TinyNAS restarts itself and switches to it within half a minute. Turn it on and off and sign out with the `tailscale` command as usual. Who can open files over VPN is still set on the TinyNAS admin page
- **SMB over VPN on kernel 6.18 or later** (Ubuntu 26.04): the kernel doesn't say where a connection came from, so access can't be set per person. It opens only when every user has VPN access. The file page still works per person
- **When the machine sleeps, the NAS stops.** On a desktop, turn off automatic suspend
- **Plugins with network access** can reach services on the machine that only listen on `localhost`. Only give it to plugins you trust
- **IP, Wi-Fi and IPv6** follow the Linux settings, so the admin page has no section for them
- **With a UPS**, TinyNAS doesn't shut your machine down. Use a Linux program such as NUT, which also stops TinyNAS cleanly
- **Shares with a space limit** show a general error on network drives when full instead of saying the disk is full, because normal Linux kernels don't tell the two apart. The web page says it correctly
- **If you lost your second code**, run `sudo touch /var/lib/tinynas/reset-2fa`, then `sudo systemctl restart tinynas`
- **RAID** can be chosen the same way with whole disks. Free space on the machine has no copies
- **Disks can move both ways**, because whole disks use the same format as the USB version. Plug them into the other one and press "Use existing data"

## Troubleshooting

| Problem | Try this |
|---|---|
| Other devices can't open the web page, but this machine can | Open the ports in the machine's firewall as the installer said |
| The admin page says SMB shares can't open because of port 445 | Another program uses it. See which with `sudo ss -ltnp 'sport = :445'` |
| The admin page says the `nls_utf8` module is missing | Minimal Ubuntu leaves it out. It is needed for file names that aren't English. Run `sudo apt install linux-modules-extra-$(uname -r)` and wait half a minute |
| A disk doesn't show in the list | It is in use. Unmount it in the Linux file manager first |
| The service doesn't start | `journalctl -u tinynas -n 50` |
