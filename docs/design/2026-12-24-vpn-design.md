# TinyNAS 0.2: access over VPN (approved)

## Goal
Reach files and the web page from outside the home through Tailscale, without opening ports to the internet

## Approaches considered
1. **Tailscale (the user's choice)**: works even behind CGNAT, in exchange for depending on an outside account and a larger image
2. Plain WireGuard: the lightest, but needs a public IP
3. WireGuard through a VPS: costs rent and adds a machine to maintain

## Behavior
- Turn on VPN on the web page, then scan a QR code or press a link to sign in
- Firewall: ports 80/445 only accept the local network and VPN, and the VPN side only opens these two ports and ping
- Choose per person who can open files over VPN. The default is no. The SMB server enforces it
- The web page warns about the key's expiry date, because the NAS leaves the VPN when it expires

## The builder's decisions
- tailscaled is kept compressed on the USB drive and unpacked into memory only when VPN is on, so it uses no memory when off
- The SHA-256 of tailscaled is checked before running it
- Sending logs to Tailscale is removed
- The machine key is on the boot USB drive, so there is no new sign-in after a reboot
- Adds DNS from DHCP and sets the clock by NTP, because TLS needs both
- You can enter your own control server (Headscale), which the tests also use

## Not in this version
Exit node, subnet router, Tailscale SSH, HTTPS certificate, snapshot, SMART
