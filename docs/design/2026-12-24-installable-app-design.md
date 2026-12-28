# An installable app with its own notifications (0.6.0)

**Why:** the user wants an app that really installs, not a shortcut, and notifications in that app without installing ntfy.

**What phones require:** installing a PWA and Web Push need HTTPS with a trusted certificate. Self-signed ones don't work unless a CA is installed on every device.

**Options:** (1) Let's Encrypt certificates through Tailscale. Chosen, because it needs no domain and no open port, and Tailscale is already there. (2) The user's own domain, which has to be bought and needs DNS set up. (3) Real Android/iOS apps, which need developer accounts, store reviews and two systems to maintain.

**Decisions**
- The admin must turn it on, because the machine's name goes into a public log. Port 443 opens on the VPN side only
- The certificate, its key and the ACME account are kept on the USB drive, because reissuing is limited. After a failure it waits from 10 minutes up to 6 hours
- HTTP is sent to HTTPS only for the VPN name and only with a valid certificate. HSTS isn't used, so going back to HTTP always works
- `webapp.json` on the USB drive is separate from `config.json`. Cookies are stored as hashes. Sessions and devices that get notifications are tied to the password
- Web Push uses Go's standard library and only sends to Google, Apple, Mozilla and Microsoft, so the NAS can't be used to send requests elsewhere
- Each device is sent to separately. Failures are retried every minute for up to 3 days, and devices that removed the app (404/410) are dropped
- The service worker keeps no files on the phone, only a page that says to turn on Tailscale when the NAS can't be reached
- The image only has Mozilla's CAs (0.2.0-0.5.0 copied them from the build machine and so included 3 internal CAs)

**Tests:** the `app` suite uses Let's Encrypt's test CA (Pebble) and a simulated push service that decrypts with a different library. Its tailscaled is changed in three places because Headscale can't issue certificates. See `test/testca.sh`.
