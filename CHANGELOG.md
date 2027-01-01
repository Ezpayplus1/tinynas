# Changelog

## 0.16.1
- **Two TinyNAS system drives at once:** the NAS could use the settings on the wrong one, and let you erase the one it started from. Now it stops and asks you to unplug one. A drive that shows up later, such as an old USB drive, gets a warning and can't be erased
- **Themes no longer disappear** when TinyNAS is open in two tabs. The tabs follow each other
- **Choosing Cancel after editing a theme** brings the old version back, and what you typed stays in the editor
- The ISO installer says when a drive is an old TinyNAS system drive. The [install instructions](README.md#iso-installer) now say exactly what it can erase
- Messages say "system drive", because it isn't always a USB drive

If two TinyNAS system drives are plugged in, unplug the one you don't use before you update. The plugins didn't change. Settings, users and files stay as they were, and you can go back to 0.16.0.

## 0.16.0
- **Name your NAS** in any language. It shows on the web pages, in the app and in notifications. A name with only a-z, 0-9, spaces and - is also given to your router. The name in VPN stays, so links and installed apps keep working
- **Everyone chooses their own look** in the app: seven colors, and always light or always dark. It stays on that device and nobody else sees it
- **Themes** you can add from a CSS file or write yourself, and turn on and off one by one. If one breaks the page, press and hold the app icon → "Turn off all themes", or open `/?plain`
- **See files as a grid** with bigger pictures
- On the admin page, each admin device can have two columns on a big screen, and its own order of sections. A hidden section comes back while it has a warning
- **ISO installer** for virtual machines and for putting the system on an internal disk. See [Install](README.md#iso-installer)

[The guide](docs/GUIDE.md#name-and-look) has an example theme. Until you change something, the pages look as before. The plugins didn't change.

Settings, users and files stay as they were, and you can go back to 0.14.3. If you change settings there, the name is lost. Version 0.15.0 was never published. If you tried it, choose the look again, because it was kept on the NAS then.

## 0.14.3
- Clearer wording on the web pages, in notifications, plugins, the Linux installer and the documentation. Most of the changes are in Thai. Nothing works differently
- All seven plugins have new versions in which only the text changed: Web hosting 1.2.1, WebDAV 1.2.2, Offsite backup 1.1.2, Mac backup 1.1.2, Docker 1.1.2, Media for TVs 1.1.1 and File sync 1.1.1

If you are updating from a version before 0.14.2, read the 0.14.2 notes below first: the Mac backup plugin may need a setting. Settings, users and files stay as they were, and you can go back to 0.14.2.

## 0.14.2
Fixes for the plugins. **Update two things: the NAS and these four plugins:** WebDAV 1.2.1, Offsite backup 1.1.1, Mac backup 1.1.1 and Docker 1.1.1.

**Files**
- WebDAV: moving or copying over something that exists could delete it and then fail. Now the old file or folder stays if the new one can't take its place
- Docker: deleting an app could also delete data left by another project with the same name on the same Linux machine. Such a name can't be used for a new app any more, and containers of other projects are left alone

**Backups**
- If the weekly check finds damage at the destination, your phone is told at once and the warning stays until a check is good. Before, it was gone after an hour. Old backups aren't deleted in the meantime
- The weekly check now also runs at destinations that don't allow deleting
- The plugin shows a warning when some files could not be read. Before, only the history told you
- Mac backup: the space limit must be from 50 to 100000 GB. An empty one meant no limit, so the Mac could fill the NAS. **If yours is empty or below 50, the plugin stops after the update until you set it**

**Plugins in general**
- A plugin never runs with rights you haven't approved, even if the power goes out during an update
- On an existing Linux, plugins and the terminal can no longer create new namespaces, which closes one more way to reach kernel vulnerabilities
- The admin page and the public website no longer hang while a plugin stops. With Docker that took up to half a minute
- Settings that a new plugin version adds start with their default value

Settings, users and files stay as they were, and you can go back to 0.14.1.

## 0.14.1
- When Funnel can't be set up, the message now shows the settings Tailscale actually kept. Before, it always said Tailscale was too old, even in the USB version, which comes with a recent one
- The update button always fetches the newest list first. Before, it could fail for up to a day after a new version came out
- A full disk can no longer damage the list of share links or the settings backup. The old file stays if the new one can't be written
- On the file page in English, the sign-in form no longer clears what you just typed
- Share links show how much time is left instead of a date, because the date was wrong outside Thailand

Settings, users and files stay as they were. The plugins didn't change.

## 0.14.0
- English is now the default language everywhere: the web pages, messages, notifications, plugins, the Linux installer, the documentation and the source code
- You can switch to Thai. The language chosen on the admin page applies to the NAS, its notifications and new visitors. On the file page each person can choose their own ([guide](docs/GUIDE.md#language))
- The Linux installer speaks Thai on a machine set to Thai
- More languages can be added with one file ([how](docs/BUILD.md#translations)), and plugins can carry their own translations ([how](docs/PLUGINS.md#translations))
- All plugins have new versions with English text. The old versions still work, but show Thai

**After updating, the pages are in English until you change them.** For Thai: admin page → This NAS → Language → ไทย. Settings, users and files stay as they were, and you can go back to 0.13.

## 0.13.0
**Easier to look after**
- Tells you about new versions, and updates the system and plugins with a button on the admin page. Downloads must be signed by the publisher. It never installs by itself, and you can turn the check off ([guide](docs/GUIDE.md#updating-from-040))
- Encrypted settings backup. The NAS keeps a copy on the data disks, so if the USB drive fails you get users, shares and VPN back with the old admin password ([guide](docs/GUIDE.md#back-up-and-restore-settings))
- Alerts you when the NAS is down, through an outside service such as healthchecks.io ([guide](docs/GUIDE.md#alert-when-the-nas-is-down))
- The USB version works with a UPS connected by USB and shuts down before the battery runs out ([guide](docs/GUIDE.md#ups))
- Two-step sign-in for the admin page, with recovery codes ([guide](docs/GUIDE.md#two-step-sign-in-for-the-admin-page))

**Does more**
- Links to files or folders that expire by themselves. People outside can open them if the admin allows it ([guide](docs/GUIDE.md#temporary-share-links))
- Previews on the file page
- Space limits per share ([guide](docs/GUIDE.md#limit-the-space-of-a-share))
- A new Time Machine plugin for backing up Macs ([guide](docs/GUIDE.md#time-machine-mac-backup)). Not yet tried with a real Mac

Moving to 0.13.0 still needs a file update. After that you can use the button. Your settings are kept.
After updating, sign out and sign in to the admin page once so the NAS starts backing up its settings.
If you go back to an older version, the second code isn't asked for, share links don't open, and new restore points leave out shares that had a space limit. If you change any setting in the older version, set limits, two-step sign-in and the down alert again when you return.

## 0.12.0
- The web hosting plugin can be opened to people outside, with a permanent link through Tailscale Funnel. No domain or router setup is needed. It is off by default, and outsiders only reach the files in the website's share ([guide](docs/GUIDE.md#let-people-outside-see-it))
- On a Linux machine that already has Tailscale, its own `tailscale serve` and `funnel` settings aren't touched, and the TinyNAS port is removed when TinyNAS stops or is uninstalled
- Plugins can ask for `web.public` ([guide](docs/PLUGINS.md#web-page))

You need to update **two things**: the NAS to 0.12.0 and the web hosting plugin to 1.1.0. Your settings are kept.

## 0.11.0
- Docker plugin: run apps from images with a form or a compose file, update them, read their logs and run commands in them from the web page. The USB version brings Docker in the plugin, and on Linux it uses the machine's own Docker ([guide](docs/GUIDE.md#docker))
- On Linux, update and go back a version from the web page like the USB version. Send a `.run` file, and a version that doesn't work fully is undone by itself. Turn this off with `--no-web-update` ([guide](docs/LINUX.md#updating))
- Choose a RAID type: JBOD, RAID 0, RAID 1 with two or three copies, and RAID 10. You can add disks or change the type later and keep your files ([guide](docs/GUIDE.md#choose-a-raid-type))
- IPv6 for the web pages, SMB and plugins, only from home and over VPN
- The USB version supports Wi-Fi. Set it up on the web page, or with a `wifi.txt` file on the USB drive if the machine has no network port ([guide](docs/GUIDE.md#wi-fi))
- Fixed: after a power cut while sending an update file, space on the boot USB drive was lost until the next update said it was full. It is now recovered at startup
- Terminal: `ping`, `netstat` and `nslookup` work with IPv6
- Fixed: if the admin page can't show something, it now says why instead of getting stuck on the sign-in page

The USB version updates from 0.4 or later on the web page with the `.update` file, which is now about 36 MB because it includes Wi-Fi drivers.
On Linux, moving from 0.10 to 0.11 means running the `.run` file over the old version once. After that you can update from the web page.
**On Linux, someone who knows the NAS admin password can replace a program that runs as root**, through web updates and the Docker plugin. If you don't want that, install with `--no-web-update`.
If you go back to an older version, Wi-Fi stops working and you need a cable. Files on the new RAID types still open, but don't change or add disks from the older version.

## 0.10.0
- File page: drag files and folders to move them, with a mouse or a finger. You can move several at once and move between shares. There are "Move" and "Undo" buttons, and a taken name never overwrites a file
- File page: see details of a file, a folder or a whole share. A bar shows which folder you are in, and right-click opens the menu
- Set access to a share per person: can edit, view only or no access. It applies the same way to SMB, the web page and WebDAV ([guide](docs/GUIDE.md#access-to-shares))
- WebDAV plugin 1.1.0 supports view-only shares. Other plugins didn't change
- Install and update on Linux with `git clone`, without building ([guide](docs/LINUX.md#install))
- Fixed: PDF files didn't open on the file page
- Fixed: a long wait after sending an update file. Each update used to write to the boot USB drive about 39,000 times, now about 300, so it is much faster and wears the drive less. A power cut while writing still brings back the old version

Update from 0.4 or later on the web page with the `.update` file. On Linux, run the new `.run` file over the old version. Shares keep the same access.
The update to 0.10.0 itself is still slow, because the old version does the writing. It can take several minutes on some USB drives, so keep the page open.
If you go back to an older version, people with view-only access can't open that share. They don't become able to edit.

## 0.9.0
- Installs on an existing Linux with one file, `tinynas-0.9.0-linux.run`. It runs as one service, doesn't touch the network, firewall or other programs, and can be removed completely ([guide](docs/LINUX.md))
- On Linux, use free space on the machine as storage without an empty disk, and add more later
- A plugin whose port is taken by another program tries again when the port is free
- Creating storage or replacing a disk now always clears the old partition table. On some drives the old one could stay, and other machines would see old partitions on top of the data
- The admin page tells you when a disk belongs to Windows before you choose it
- Terminal: fixed the open button doing nothing, without a message, on a slow connection

The USB version updates from 0.4 or later on the web page with the `.update` file and can go back. It works the same as 0.8.0.

## 0.8.0
- A terminal on the admin page, for computers and phones. It asks for the admin password every time, and running commands go on after you close the page
- The `reboot` and `poweroff` commands in the terminal shut down safely

Update from 0.4 or later on the web page with the `.update` file. You can go back.

## 0.7.0
- Plugins: install `.tnp` files on the admin page. Each one runs in its own sandbox, only sees the shares you choose and has a memory limit
- The first plugins: web hosting, WebDAV, offsite backup, media for TVs (DLNA) and file sync (Syncthing)
- The firewall closes every port that the system or a running plugin hasn't declared

Update from 0.4 or later on the web page with the `.update` file. You can go back. Plugins live on the data disks, where older versions don't see or touch them.

## 0.6.0
- A phone app (PWA) with notifications, over Tailscale's HTTPS
- Images from 0.2 to 0.5 had a certificate from the build machine in their trusted list. This is fixed, so please update

## 0.5.0
- Open files in a browser, so phones need no app

## 0.4.0
- Updates from the web page that undo themselves, static IP, network card firmware

## 0.3.0
- Automatic restore points, disk health checks, notifications through ntfy

## 0.2.0
- Access from anywhere through Tailscale

## 0.1.0
- First version: Btrfs, SMB and the admin page
