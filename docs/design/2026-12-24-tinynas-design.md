# TinyNAS: the approved design

## Goal
A NAS OS that uses as few resources as possible, for x86-64 PCs and mini PCs at home
(home use is the designer's reading, which the user didn't correct).

- Image of at most 40 MB
- At most 100 MB of memory when idle (measured in a VM)
- Write it to a USB drive, boot, then manage it on a web page from another machine

## Approaches considered
1. **Kernel + one Go program as PID 1 + Btrfs + ksmbd (chosen)**: the lightest,
   in exchange for fewer SMB features and less real-world use than Samba
2. Alpine + Samba: easier to make and more compatible, but larger

## Must have
- Runs entirely from memory, with only the disk tools it needs
- Btrfs on one disk, or two copies on 2 disks
- SMB shares through ksmbd
- Web page: disk state, space, memory, adding shares, users, shutting down
- Set the password on first use
- Type the disk's name to confirm before every format

## Not in the first version
Docker, add-on apps, RAID 5/6, access from outside the home, Raspberry Pi

## The builder's decisions
- UEFI boot with the kernel's EFI stub, without a separate boot loader
- Settings must survive a reboot even though the system runs from memory
- The web password is stored as a salted hash
