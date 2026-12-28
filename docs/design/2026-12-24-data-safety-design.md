# TinyNAS 0.3: protecting data (approved)

## Behavior
- **Restore points**: made every hour if something changed. The latest 24 are always kept, plus the first of each hour for 24 hours and 30 daily ones
  - Browse them on the web page, see which files were deleted or changed, and press restore
  - A deleted file goes back to where it was. If the file still exists, it is restored as a copy next to it. Current files are never overwritten
  - Below 10% free space the oldest are deleted first, but the latest 3 are always kept
- **SMART**: read every 6 hours without waking sleeping disks
- **Data check (scrub)**: every 30 days or on request, repairing from a copy if there is one
- **Notifications**: sent to phones when a disk is missing or has a problem, data is damaged, space is running out or the VPN key is about to expire

## Approaches considered
- Restore points: Btrfs snapshots of the whole top level (chosen: works with existing pools without moving data),
  or one subvolume per share (needs existing data to move)
- Restoring on the web page (chosen), because ksmbd doesn't support Windows Previous Versions
- SMART: smartctl (chosen: supports many disks and USB boxes), or writing the ATA/NVMe commands ourselves
- Notifications: ntfy (chosen: no account, and you can run your own server), Telegram (needs a bot),
  LINE (LINE Notify has shut down)

## The builder's decisions
- Old restore points are removed by count, not by clock, because a wrong clock must never delete them all
- Files in restore points are opened through os.Root, so nothing outside the share folder can be reached
- The state of the data check is kept on the pool, to avoid writing to the USB drive often
- The same problem is notified again every 7 days

## Not in this version
Custom schedules, email notifications, backup to another machine (0.5), updates from the web page (0.4)
