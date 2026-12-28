#!/bin/sh
# systemd runs this before every start of TinyNAS. It does what GRUB does for the USB version: a new version gets one try.
# If the service starts again before the version on trial confirmed itself (it didn't start, hung, or the power failed), the old slot comes back first
#   trial   the slot to try, written by the web page
#   trying  the old slot to go back to, deleted by nasd once it confirms that it works
cd /opt/tinynas || exit 0

use() {
  [ -x "$1/bin/nasd" ] || return 1
  ln -sfn "$1" app.new && mv -fT app.new app && sync
}
slot() {
  s=; read -r s < "$1" 2>/dev/null || true
  case $s in a | b) echo "$s" ;; esac
}

if [ -f trying ]; then
  back=$(slot trying)
  [ -z "$back" ] || use "$back" || true
  rm -f trying; sync
fi
if [ -f trial ]; then
  new=$(slot trial); old=$(readlink app)
  if [ -n "$new" ] && [ "$new" != "$old" ] && [ -x "$new/bin/nasd" ]; then
    echo "$old" > trying.new && mv -f trying.new trying && sync
    rm -f trial
    if command -v restorecon >/dev/null; then restorecon -R "/opt/tinynas/$new" || true; fi
    use "$new" || rm -f trying
    # the new nasd has its own 5-minute limit, this one is for when it hangs completely
    systemctl stop tinynas-trial.timer 2>/dev/null || true
    systemd-run -q --collect --unit=tinynas-trial --on-active=7min /bin/sh -c '[ ! -f /opt/tinynas/trying ] || systemctl restart tinynas' || true
  fi
  rm -f trial; sync
fi
exit 0
