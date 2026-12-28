# The file web app (0.5.0)

**Why:** the user wants to open files on a phone without installing an app or setting up SMB, and was confused about which password goes with which page.

**Options:** (1) A page in `nasd` itself. Chosen, because it adds no process and uses the same users. (2) Embedding File Browser or Nextcloud, which uses memory and has its own users. (3) A phone app, which means two systems to maintain and store reviews.

**Decisions**
- `/` is for users and `/admin` for the admin. Cookies and sessions are separate and don't work on the other
- Access is checked against the current settings on every request. Changing a password, deleting a user or taking away a share or VPN applies right away
- Files are only reached through `os.Root`, so paths and symlinks can't leave the share, and nothing works until the pool is open
- Uploads go to a temporary name → fsync → `link` to the real name, so there are no half files and nothing is overwritten
- Only types that can't run scripts open in the page. HTML and SVG are always downloaded, and there is a CSP
- Transfers in progress are cut before the disks are unmounted at shutdown
- SMB user names ignore case (a ksmbd-tools patch)

**Not in this version:** automatic photo backup, previews, share links for outsiders, offline use, HTTPS on the local network
