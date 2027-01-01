# TinyNAS user guide

This guide is for the version that boots from USB. If you installed it with the ISO, "the USB drive" here means your system drive. Most of it also applies to an existing Linux, and [LINUX.md](LINUX.md) lists the differences.

To install for the first time, see the [README](../README.md).

## Language
TinyNAS starts in English. Thai is included.
- To change it for the whole NAS, go to the admin page → "This NAS" → Language. This also sets the language of notifications and what new visitors see. You can also choose it on the first page, before setting the admin password
- To change it only for yourself, choose it at the bottom of the file page's sign-in page, or in the account menu. It only applies to that browser

Names of files, folders and shares never change with the language.

## Name and look
**Name.** The admin sets it for everyone, on the admin page under "This NAS". Use any language, up to 30 characters. It shows on the web pages, in the app and at the start of notifications. If it has up to 15 characters and only a-z, 0-9, spaces and -, the router sees it too: `My NAS` becomes `my-nas`. Opening `http://my-nas` or `\\my-nas` works only if your router gives out names for the devices at home. If it doesn't, keep using the IP. The names in VPN and on public links don't change. On an existing Linux, the name of the machine doesn't change either.

An app that is already installed may keep the old name on the phone until you install it again.

**Look.** Everyone chooses their own. In the app or on the file page, tap the account button → "Look". On the admin page it is under "This NAS" → "Customize". Changes show at once and stay on that device, so nobody else sees them. If you use two devices, or both the home address and the VPN address, set it on each. People who share one browser share its look. You can choose:
- One of seven colors, and a light or dark background, or the same as the device
- Themes, each with its own on and off switch
- On the admin page: two columns on a big screen, which sections to show, and in what order. A hidden section comes back while it has a warning. "This NAS" can't be hidden
- Files as a grid with bigger pictures, with the button next to the sort menu

The terminal, the installer, plugin pages and share links stay as they are.

### Themes
A theme is a CSS file of up to 200 KB. Open one with "Add a theme", or tap "Write a theme" to start from an example. Several can be on together, and the lower one in the list wins. Adding a file with the same name replaces the old theme. The name comes from `@name` in the file, or else from the file name.

This example changes the colors for light and dark, and makes the corners almost square:

```css
/* @name Square */
:root { --bg: #fdf6e3; --card: #fffbf0; --ink: #3b3a36; --dim: #6b6759; --line: #e4dcc4; --go: #8a5a00 }
@media (prefers-color-scheme: dark) {
  :root { --bg: #17191f; --card: #20232b; --ink: #e8e6df; --dim: #a5a29a; --line: #353945; --go: #e0b050 }
}
section, dialog, button, ul.grid li { border-radius: 2px }
h1 { font-family: Georgia, serif }
```

| Name | Used for |
|---|---|
| `--bg` | The page background and input fields |
| `--card` | Boxes, and the text on colored buttons |
| `--ink`, `--dim` | Text, and less important text |
| `--line` | Borders |
| `--go` | Main buttons, links and marks |
| `--bad`, `--badbg` | Warnings: text and background |

Pictures must be inside the CSS as `data:` URLs. Fonts and files from other websites are blocked. A theme can hide or cover anything on the page, so only use one you wrote or trust.

Themes made for Discord or other apps won't work, because their pages are built differently. Only CSS works. Scripts would be able to read your files, so they aren't supported.

When you turn on a theme, the browser asks whether to keep it. Choose Cancel if something is missing, and the theme turns off. If you were editing one, its old version comes back and your text stays in the editor. If a theme causes trouble later, turn all of them off:
- Android and computers: press and hold (or right-click) the app icon → "Turn off all themes"
- In a browser: open the NAS address followed by `/?plain`
- iPhone: delete the app and add it again

Your themes stay in the list, except when you delete the app. They aren't in the settings backup, so keep the files.

## Install as a phone app and get notifications
Phones only allow installed apps and notifications for pages with a real certificate, so the app uses the name `tinynas.<network name>.ts.net`, which only opens over Tailscale.

The admin does this once:
1. Admin page → turn on VPN, then press "Turn on VPN" for each user who will use the app
2. Open the [Tailscale DNS page](https://login.tailscale.com/admin/dns) → turn on MagicDNS → HTTPS Certificates → Enable HTTPS
3. Admin page → "Phone app" → turn on, and wait 1-2 minutes for the QR code

On each phone:
1. Open the Tailscale app with the same account, then scan the QR code (on iPhone it must open in Safari, iOS 16.4 or later)
2. Android: sign in and tap "Install". iPhone: tap Share → Add to Home Screen
3. Open TinyNAS from the new icon, tap the bell and turn on notifications on this device. A confirmation appears right away

- Notifications arrive even when the app is closed or Tailscale is off, but opening the app needs Tailscale
- Messages are encrypted from the NAS to the phone. Google and Apple, who deliver them, can't read them
- You stay signed in for 90 days, renewed while you use it, even when the NAS reboots. Changing a password signs that person out on every device and stops their notifications
- The name `tinynas.<network name>.ts.net` stays in the public certificate log for good. Others can see the name but can't open the NAS
- If you lose a phone, go to the admin page → "Phone app" and stop sending to it, change that user's password, and remove the phone on the Tailscale Machines page

## Use a phone browser without installing
1. Connect to your home Wi-Fi and open `http://<IP>`. Sign in with **the user name and password made on the admin page**, not the admin password
2. View pictures, videos, music and PDFs, upload several files at once, download, make folders, rename, [move](#work-with-files-on-the-web-page) and delete
3. Away from home, open the Tailscale app and go to `http://<100.x IP>`. That user must have VPN turned on

- Uploading a name that is taken makes a new file with a number. Nothing is overwritten
- Don't lock the screen or switch apps while uploading. This page doesn't back up photos by itself (use the [WebDAV](#webdav-connect-as-a-drive-and-back-up-phone-photos) plugin for that) and doesn't work offline
- Some kinds of video don't play in a browser. Download them instead
- If you are trying it in VMware, set the VM's Network Adapter to **Bridged**. With NAT, phones can't reach it over Wi-Fi (over Tailscale they can)

## Work with files on the web page
![Dragging a file onto a folder](images/move.png)

**Move**
- On a computer, drag a file or folder onto the destination folder, or onto a name in the bar at the top to move it up
- Hold it over a folder for about a second and the folder opens. Hold it over "All shares" to move to another share
- On a phone, press and hold a file, then drag. Or press, hold and let go to select several, then tap "Move"
- To select several files on a computer, hold Ctrl (Mac: Cmd) and click, then drag any one of them
- If the name is taken, a number is added and nothing is overwritten. If you moved something by mistake, press "Undo" right away

**Details:** press ⋯ or right-click a file and choose "Details". For folders it shows the total size and the number of files. The ⓘ icon at the top is for the open folder or the whole share.

**Previews:** the list shows small pictures of JPEG, PNG, GIF and WebP files. The first time you open a folder they appear one by one, and after that right away. HEIC files from iPhones and videos still show as icons.

## Temporary share links
Send a file or folder to someone who has no account on the NAS.
1. File page → ⋯ next to a file or folder → "Create share link" → choose 1 to 90 days → copy or share it
2. The person opens the link to see the list and download. Folders can be downloaded as a zip. They can't change or delete anything

**Anyone with the link can open it until it expires**, so only send it to the people you mean. You can cancel it earlier under "My share links" in the account menu. The admin sees the list of all links and can cancel them, but can't see the links themselves.
- Only people who "Can edit" a share can make links to it. If that person is deleted or loses access, their links stop working right away
- By default links open only at home and over VPN
- To let people outside open them, go to the admin page → "Share links" → turn on. VPN must be on first. It uses Tailscale Funnel like the [public website](#let-people-outside-see-it), with the same steps and limits. Outsiders only reach links that exist. The sign-in page and other files stay closed

## Choose a RAID type
Choose it under "Create storage", or change it later under "Add disks or change RAID". The page shows the space you will get before you confirm.

| Type | Disks needed | Disks that can fail | Space you get |
|---|---|---|---|
| Combined space (JBOD) | 1 | 0 (files on the failed disk are lost) | All |
| RAID 0 | 2 | 0 (almost all files are lost) | All |
| RAID 1 (two copies) | 2 | 1 | Half |
| RAID 10 | 4 | 1 | Half |
| RAID 1 (three copies) | 3 | 2 | A third |

- Disks of different sizes work together, and so does an odd number of disks
- When you change the type or add disks, your files stay and you can keep working while the data is rearranged, which can take hours. If the machine is turned off halfway, it continues after starting
- Add disks before the storage is completely full, because the old disks need some room to move data. If there isn't enough, the page asks you to delete some files or restore points first, and then you can try again
- **There is no RAID 5 or 6**, because the Btrfs version can lose data if the power fails during a write. If you have three or more disks and want the most space while keeping copies, use RAID 1 with two copies
- If you go back to 0.10 or older, files still open normally, but those versions don't know the new RAID types. Don't change or add disks from them

## Access to shares
Admin page → "Shares" → press "Access" and choose one:
- **Everyone can edit**, including users added later
- **Set for each person**: "Can edit", "View only" or "No access". Users added later have no access until you give it

This applies the same way to SMB, the file page and the WebDAV plugin, and takes effect right away.
- Access is set for a whole share, not for folders inside it. If a folder needs different access, make it a separate share
- Other plugins and the terminal don't follow access per person. A plugin sees the shares the admin chose for it, and the terminal sees every share
- If you go back to 0.9 or older, people with "View only" can't open that share, because those versions don't have it. If you change any setting there, set view-only access again when you return

### Limit the space of a share
Admin page → "Shares" → "Access" → fill in "Space limit (GB)". Empty means no limit. It works on shares that already have files. The first time, all shares disconnect for a moment.
- Only files in the share count, not restore points. When it is full, all writing stops: SMB, the web page and plugins. After you delete files, the space comes back within half a minute
- **Windows still shows the free space of the whole NAS**, not of the share. The web page shows the share's real free space
- Counting makes writing slightly slower, so only set limits where you need them
- If you go back to 0.12 or older, all files still open, but restore points made there leave out shares that had a limit

## Access from anywhere with VPN
1. Admin page → "Access from anywhere (VPN)" → turn on VPN → scan the QR code and sign in with a Tailscale account
2. Under "Users" press "Turn on VPN" for the people who need it (by default files only open at home)
3. Install the Tailscale app on your phone or computer with the same account, then open `\\<the 100.x IP on the page>\share-name`
4. On the Tailscale Machines page choose **Disable key expiry** for the `tinynas` machine. Otherwise the NAS leaves the VPN when the key expires, and you have to sign in again from home

Every device in the same Tailscale account can open the NAS sign-in page, so turn on two-factor authentication for that account.

## Plugins
1. Admin page → "Plugins" → Install plugins → choose from the list. The NAS downloads it and checks the signature
2. Read what the plugin asks for, choose shares and settings, then press "Turn on"

When there is a new version, an update button shows next to the name. Your settings are kept.
If the NAS can't reach the internet, or someone else made the plugin, download the `.tnp` file (this project's are on the [Releases](../../../releases) page) and press "Install from a .tnp file instead".

Plugins live on the data disks, not the USB drive. If you move the disks to a new machine, plugins and their settings go with them.
Only install files from sources you trust. A plugin is kept in a sandbox but can read the files in the shares you give it.

### Docker
Runs apps from Docker images, such as Jellyfin, Home Assistant or Uptime Kuma. 2 GB of memory or more is recommended.

1. Install `docker-*.tnp`, choose the shares apps can use (optional), enter the admin password and turn it on
2. Press "Open the Docker page" → add an app, from an example or by filling in the form. If you have a compose file, press "Paste it here"
3. When it says "Running", press the port number to open the app

Unlike the other plugins, **whoever controls Docker has full rights over the machine**, so turning it on asks for the admin password. Only use images from sources you trust.

- In a compose file, use `./name` to keep data with the app, and `${SHARES}/share-name` to use a share you chose
- **Data kept with an app isn't in restore points**, and it is gone for good when you delete the app or remove the plugin. Let apps keep important files in a share
- An app's ports open only at home and over VPN, and close when the app stops. Ports 80, 443 and 445 belong to the NAS, so use other numbers. Apps see everyone as coming from the NAS's own IP, not their real IP
- Apps that use the host network get the ports their image declares. If one is missing, add it in the form or put `labels: {tinynas.ports: "8123 5353/udp"}` in the compose file
- If you can't edit an app's files over SMB, check whether the image supports `PUID`/`PGID`. If it does, they are already set. If not, turn on "Run as the owner of the files in shares" under more options. For files that already exist, press "Fix file ownership in shares"
- To update an app, go to Manage → update to the new version. Its data is kept
- All apps together can use about three quarters of the memory. Above that an app is stopped, and file sharing isn't affected

### Web hosting
1. Make a separate share for the website, such as `web`, and choose it when turning the plugin on
2. Put `index.html` and other files in the share, then open `http://<IP>:8080`

It serves static websites only (HTML, CSS, JavaScript), without PHP or a database. Everyone on the local network can open it without signing in.
From outside it opens only over VPN, unless you make it public.

#### Let people outside see it
Available since 0.12 with web hosting 1.1.0 or later. It uses Tailscale Funnel, so there is no router to set up, no domain to buy and no app for visitors.
1. Turn on VPN with a Tailscale account first
2. Plugins → Web hosting → Settings → tick "Let people outside view it over the internet" → Save
3. If it says "One step left", press the link and allow it on the Tailscale page. You only do this once
4. Wait for "Outsiders can open it at" and share that link, such as `https://tinynas.<network name>.ts.net:8443`. The first time can take up to 10 minutes

- **Anyone with the link can open every file in that share.** Use a share made only for the website, never one with private files. Files whose name starts with a dot aren't sent
- Outsiders only reach this plugin, and only to read. The admin page, other shares and SMB stay closed
- The link is permanent. It stays the same after restarting the NAS or the plugin, and changes only if you rename the machine or the network in Tailscale
- The link ends with a port number, because on port 443 your own files sent over VPN would also have to go around through Funnel and slow down. If port 8443 is taken, 10000 is used
- Data passes through Tailscale's servers but is encrypted from the browser to the NAS. Tailscale limits the speed and doesn't say by how much. It suits web pages and pictures, not videos or large files
- The machine and network names stay in the public certificate log for good, even after you turn this off
- To stop, clear the checkbox and save. Outsiders lose access right away, and the website still works at home
- It doesn't work with your own VPN server (Headscale), which has no Funnel

### WebDAV: connect as a drive and back up phone photos
The address is `http://<IP>:8081/`, with the same user name and password as SMB. Each person only sees their own shares.
Shares set to "View only" need plugin version 1.1.0 or later. Version 1.0.0 doesn't show them.
- To back up photos automatically, use an app that can send photos to WebDAV, such as PhotoSync (iPhone, Android) or FolderSync (Android)
- Away from home, connect Tailscale and use `http://<100.x IP>:8081/`. If "Phone app" is on, `https://tinynas.<network name>.ts.net:8081/` works too
- On the local network, `http://` sends passwords unencrypted. If you don't trust every device at home, use `https://` over Tailscale
- Windows Explorer doesn't accept passwords over `http://`. Use the `https://` address, or SMB as usual

### Offsite backup
Sends an encrypted backup every day, only the parts that changed. It uses restic inside. There are two kinds of destination:
- **S3-style cloud**, such as Backblaze B2, Cloudflare R2 or Wasabi: create a bucket and a key that can only reach that bucket, then enter an address like `https://s3.us-west-004.backblazeb2.com/bucket-name`
- **Another machine** running [restic REST server](https://github.com/restic/rest-server), such as a computer at a relative's home over Tailscale

**Write the encryption password down somewhere outside the NAS.** If it is lost, the backup can never be opened again.
The first backup starts as soon as you turn it on. If one fails it tries again every hour and notifies you after three failures in a row. It also checks the data at the destination from time to time.
Restore with the "Restore files" button on the plugin's page. Files go into a new folder and overwrite nothing.
If the whole NAS is gone, install restic on any computer and restore with the same address and password.

### Media on TV (DLNA)
Choose shares and turn it on. TVs at home will show the NAS in their list of sources or in their media app. On a computer use VLC → Local Network → Universal Plug'n'Play.
Files aren't converted, so the TV must support them. DLNA has no password and every device on the local network can watch, so only choose media shares. It doesn't work over VPN.

### File sync (Syncthing)
Keeps folders on your computer, phone and the NAS the same.
1. Install Syncthing on your computer or phone
2. Admin page → the file sync plugin → open Syncthing → add the other device by its Device ID, then accept on the other side
3. Add a folder in Syncthing. Its path must start with `/shares/<share name>/` (filled in for you), or the files won't be in the share

Deleting a file on one side deletes it on the other, so you still need a separate backup. Files deleted on the NAS can be restored from restore points.

### Time Machine (Mac backup)
Available since 0.13, both on USB and on Linux.
1. Install the "Mac backup (Time Machine)" plugin, set a password and a maximum size (at least 50 GB), ideally twice the data on the Mac, then turn it on
2. On a Mac on the same network: System Settings → General → Time Machine → Add Backup Disk → choose the `TimeMachine` disk, user name `nas` and the password you set. Choose Encrypt Backup too

- **Not yet tried with a real Mac.** It was only tested with Samba's own test programs and Bonjour discovery. The plugin uses port 10445, because 445 belongs to normal SMB. If the Mac doesn't see the disk or can't connect, please open an issue with your macOS version. The first time, make sure a backup finishes and its files open before you rely on it
- **Backups are inside the plugin. Removing the plugin deletes them all.** They aren't in a share and have no restore points
- All Macs share the `nas` account and one space. The encryption in step 2 keeps them from opening each other's backups

## Restore deleted or changed files
- The NAS makes a restore point every hour when something changed. It keeps the latest 24, one per hour for 24 hours and one per day for 30 days (counting only hours and days with changes)
- Admin page → "Restore deleted or changed files" → choose files. Deleted files go back to where they were. If the file still exists, you get a copy next to it
- Deleting files doesn't free space until the restore points that hold them expire. To get the space right away, delete the restore points
- Below 10% free space, the oldest restore points are deleted automatically, down to the latest 3

## Alert when the NAS is down
A NAS that is off can't warn you, so an outside service has to listen. The NAS opens that service's link every 5 minutes, and if it goes quiet, the service alerts you. This covers a machine that is off, a power cut and a home internet outage.
1. Sign up at [healthchecks.io](https://healthchecks.io) (there is a free plan), create a check with a period of 5 minutes and a grace time of 10 minutes, and choose how it alerts you
2. Admin page → "Notifications" → Alert me when the NAS is down → Set up → paste the link

Uptime Kuma with the Push type works too, but run it somewhere else, not on this NAS. The link is a secret, so the admin page only shows the server's name.

## UPS
With the USB version, plug the UPS's USB cable into the NAS. There is nothing to set up. Admin page → "This NAS" shows the battery and the time left. When the power goes out you get a notification, and the NAS shuts down before the battery is empty.
- By default it shuts down at 30% battery, with less than 5 minutes left, or when the UPS says the battery is low. Change this under "Settings". If the UPS doesn't report a percentage, it shuts down after 5 minutes without power
- If the USB cable comes loose or the UPS is silent for more than a minute during a power cut, it shuts down to be safe
- It supports UPSes that follow the HID standard (such as many APC, CyberPower and Eaton models) and Megatec types with the `0665:5161` chip, found in many brands. **Tested only with a simulated UPS.** After connecting yours, pull its plug once and check that the admin page says the power is out
- To start again when the power returns, set "Restore on AC Power Loss" to Power On in the BIOS. This works when the UPS runs empty and the NAS really loses power. If the power returns before that, press the power button yourself
- On an existing Linux, use a Linux program such as [NUT](https://networkupstools.org), because TinyNAS doesn't shut that machine down

## Notifications through ntfy
The main way is the TinyNAS app above. Use ntfy when you can't install the app:
1. Admin page → "Notifications" → Through ntfy → turn on
2. Install the ntfy app on your phone, tap + and enter the topic name shown on the page, then press "Test"

You are told when a disk is missing or in bad health, data is damaged, space is running out, the VPN is about to expire, or a disk replacement has finished.
If the NAS is off or your home internet is down, nothing comes this way, so also set up the [alert when the NAS is down](#alert-when-the-nas-is-down).

## Two-step sign-in for the admin page
Admin page → "This NAS" → Two-step sign-in for this page → turn on → scan the QR code with an authenticator app (Google Authenticator, Microsoft Authenticator, Aegis) → enter the 6-digit code → **write down the 8 recovery codes and keep them outside the NAS**.

- It is only for the admin page. People who open files sign in as before
- A recovery code works in place of the 6 digits, once each
- If you lost your phone and have no recovery codes, turn the NAS off, plug the USB drive into a computer, make an empty file named `reset-2fa.txt` at the top level and boot again. The second step is then off and the password is the same (on Linux: `sudo touch /var/lib/tinynas/reset-2fa`, then `sudo systemctl restart tinynas`)
- If the code is always wrong although the app is right, the clock on the phone or the NAS is off by more than half a minute. Set the phone's time to automatic

## Back up and restore settings
The backup has the users, shares, access, links, VPN identity and all settings. **It doesn't have the files in shares.** It is encrypted with the admin password on the day it was made.

The NAS keeps the latest copy on the data disks by itself. If the USB drive fails:
1. Write a new USB drive and boot with the same disks
2. On the first page, where you set the password → "Restore settings" → choose the copy found on the disks → enter the old admin password
3. The NAS restarts with everything back, including VPN and two-step sign-in

In case the disks are lost too, press "Download" under "This NAS" → Back up settings, and keep the `.tnb` file somewhere else.
- **Without the admin password this file can't be opened.** There is no other way. Anyone who has both the file and the password has all the keys of the NAS
- Don't restore to a second machine while the first is still running, because both would use the same VPN identity
- You can move between USB and Linux. IP and Wi-Fi settings don't come along
- Plugins and their data are already on the data disks

## Terminal
Admin page → "This NAS" → Terminal → enter the admin password again

- Commands have full rights and don't ask for confirmation. **A typing mistake can erase everything.** Files deleted by mistake in shares can be restored from restore points
- The files of each share are in `/data/<share name>`. Files you create here can be opened and edited over SMB
- You can close the page while a command runs, such as copying a large file. When you open it again you are back where you were. Without a running command, it closes after 15 minutes without typing
- On phones there is a bar with Esc, Tab, Ctrl and arrow keys. If your phone keyboard types the wrong thing, use the "Type or paste" button
- To copy, select text and press Ctrl+C. With nothing selected, Ctrl+C stops the command
- The system runs from memory. Changes outside `/data` are gone after a reboot, and programs downloaded to `/data` can't run (scripts can, with `sh file`)

| To | Command |
|---|---|
| See which folder is large | `du -sh /data/*` |
| Find files over 1 GB | `find /data -xdev -type f -size +1000000k` |
| See space and disk health | `btrfs filesystem usage /data` and `smartctl -a /dev/sda` |
| See what is using the machine | `top` (press `q` to quit) |
| Read kernel messages | `dmesg \| tail -50` |
| Test the internet | `ping -c 4 1.1.1.1` |
| Edit a text file | `vi file` (press `i` to type, `Esc` then `:wq` to save, `:q!` to quit without saving) |

This `vi` counts Thai letters wrong, so the cursor is off and deleting can leave broken letters. Edit files with Thai text from a computer over SMB.

## Wi-Fi
Available since 0.11. A cable is much faster and steadier, so use Wi-Fi only where you can't run one.

1. Start with a cable connected. Admin page → "Network" → Wi-Fi → choose a network → enter the password
2. The NAS really connects before saving. If the password is wrong or it can't connect, it goes back to the old settings
3. Once connected, unplug the cable and open the web page at the new IP it shows

**If the machine has no network port**, plug the USB drive into a computer and make a file named `wifi.txt` at the top level, with the Wi-Fi name on the first line and the password on the second. Then boot. The NAS reads the file and deletes it.

- It supports common Intel, Realtek, MediaTek and Qualcomm Atheros cards with WPA2, WPA3 and networks without a password. Company Wi-Fi with a user name, and WEP, aren't supported
- It remembers one network. When a cable to the same network is plugged in, the cable is used first, and it switches back to Wi-Fi when the cable is unplugged
- **Not yet tried with real cards**, only simulated ones. If yours doesn't work, please open an issue with the message on the page

## IPv6
You don't have to set anything. If your router gives out IPv6, the NAS takes an address and shows it under "Network". The web page, SMB, plugins and Docker apps then open over IPv6 at home.

IPv6 addresses are usually public, so the firewall only accepts devices on the same network and VPN. People on the internet can't get in, and when your provider changes the address range, the rules follow.
Static addresses can only be set for IPv4, and networks with only IPv6 aren't supported yet.

## Set a static IP
1. Admin page → "Network" → IP settings → set by hand. Choose a number outside the range your router gives out
2. Open the new address and sign in within 2 minutes to confirm. If you don't, the NAS goes back to the old settings

It doesn't accept an IP another device is using, or a router that doesn't answer.
**If you can't get in later, for example after changing routers**, turn the NAS off, plug the USB drive into a computer, make an empty file named `reset-network.txt` at the top level and boot again. The NAS gets its IP from the router again, and other settings are kept.

## Updating (from 0.4.0)
1. Admin page → "System version" → if there is a new version, press "Download version X" and reboot into it (since 0.13). Or press "Update from file" and choose `tinynas-X.update` yourself
2. The new version has 5 minutes to prove that the network, disks, SMB and VPN that worked before are all back. If not, the NAS reboots into the old version and says why. This also happens if your internet is down at that moment while VPN is on, and you can try again
3. If the machine hangs, turn it off and on. It starts the old version
4. The previous version stays on the USB drive. Press "Switch to this version" to go back

On Linux you can update and go back from the web page the same way since 0.11. See [LINUX.md](LINUX.md#updating).

**New versions and signatures (since 0.13)**
- The NAS checks the Releases page on GitHub once a day. It sends nothing about your NAS and never installs by itself. Clear the checkbox if you don't want this
- Versions downloaded with the button must have the publisher's signature and matching hashes, or they aren't installed
- Unsigned files you choose yourself, such as your own builds or 0.12 and older, still work, but show a warning and need the admin password. Files with a wrong signature are refused

## Upgrading from 0.1-0.3
You need to write the USB drive again once, because its layout changed.
1. Turn the NAS off and copy `config.json` and `tailscale.state` (if there is one) from the USB drive to a computer
2. Write the new version to the USB drive and copy the two files back to the same place. The data disks aren't touched
3. Delete the copies on the computer, because they hold keys and password hashes

## Troubleshooting
- **The page is in English after updating to 0.14:** choose Thai under [Language](#language)
- **One disk failed in storage with copies:** turn the machine off, replace the disk, boot and press "Replace disk". After booting without a copy, the storage is read-only until then
- **`no space left on device` when updating from 0.10 or older:** the power failed during an earlier update. Turn the NAS off, plug the USB drive into Windows and check the drive for errors, then update again. Since 0.11 the NAS fixes this itself
- **Forgot the admin password, or the USB drive failed:** if you remember the admin password, [restore the settings](#back-up-and-restore-settings). If not, delete `config.json*` on the USB drive or write it again, set a new password and press "Use existing data". Then add the users, and add shares with the same names as before
