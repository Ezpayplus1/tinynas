# TinyNAS 0.4: easy to maintain

Scope agreed with the user: updates from the web page that can go back, static IP, network card firmware.
Shared principle: a mistake in either of the first two can lock you out, so every change is a "trial" that undoes itself without proof that it works.

## Updates
- The USB drive is FAT16, 80 MiB. `/a` and `/b` each have `info.json`, `kernel` and `tailscaled.gz`. `config.json` and `tailscale.state` are at the top level and shared
- GRUB 2.12 replaces syslinux and the EFI stub, for both BIOS and UEFI. It reads `/grub/grubenv`: `slot` is the confirmed slot and `trial` is the slot to try once.
  GRUB boots the trial slot only after it has erased `trial` on the USB drive. If it can't, it boots the old slot
- `tinynas-X.update` is a tar: `info.json` (name, architecture, version, SHA-256) and then the two files. It is received into memory and fully checked before the USB drive is touched, then written, read back and checked again
- A new version passes when the web page answers, there is an IP, and everything that worked before (pool, SMB, VPN) is back for 10 seconds in a row, within 5 minutes. Otherwise the reason is noted and the NAS reboots
- A kernel panic reboots by itself in 15 seconds. A silent hang needs the power button. Both go back to the old version
- Going back by hand uses the same mechanism, a trial boot of the other slot
- Update files aren't signed. SHA-256 catches damaged files, not fake ones, so the admin must use files from a trusted source (there is no place to publish or keep a key yet)
- From 0.3 the USB drive must be written again once, because its layout changed

## Static IP
- Tied to the port's MAC, not its name. With a different network card the machine goes back to DHCP and stays reachable
- Before using it: check that the router is on the same network, and ask by ARP whether another device uses the IP. Going back to DHCP asks the router for an offer first, to tell the user what the new IP is
- The new settings are used temporarily and saved when a signed-in request arrives after the change. Without one in 2 minutes, the old settings return. A power cut in between also means the old settings
- Last way out: put a file whose name starts with `reset-network` at the top of the USB drive and boot, and the machine goes back to DHCP

## Firmware
- Only the files named in `modules.builtin.modinfo`, from linux-firmware 20261124 (rtl_nic, tigon, bnx2). The build fails if one is missing
- Adds the Aquantia/Marvell AQtion driver. If no supported network card is found, the screen shows its PCI code to report

## Not in this version
Downloading new versions (nowhere to publish), signatures, IPv6, VLAN, port bonding, hardware watchdog
