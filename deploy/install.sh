#!/bin/sh
# Installs or upgrades MEDIA-TOR on Ubuntu or Debian.
#
#   sudo sh install.sh [hub] [network] [files]
#
# With no parts named, the parts already installed are upgraded; on a new
# computer the files part is installed.
#
#   hub      the server every device registers with (on a VPS)
#   network  connects this device to your private network
#   files    the web app and file drive
#
# Put this script, mediator-linux-amd64 and the .service files in one folder.
# Accounts, files and network identities are kept. If a service does not start,
# the previous setup is restored.
set -eu

# ROOT is empty in real use; tests point it at a scratch folder.
ROOT=${ROOT:-}
here=$(cd "$(dirname "$0")" && pwd)
program=$here/mediator-linux-amd64
units=$ROOT/etc/systemd/system
installed=$ROOT/usr/local/bin/mediator
backup=$ROOT/root/mediator-backup/$(date +%Y%m%d-%H%M%S)
pause=${PAUSE:-8}

die() { echo "error: $*" >&2; exit 1; }

# Each part: its service, and the service it replaces.
service_of() { case $1 in hub) echo mediator-hub ;; network) echo mediator-agent ;; files) echo mediator ;; esac; }
replaced_by() { case $1 in hub) echo mtnet-coordinator ;; network) echo mtnet-agent ;; files) echo "" ;; esac; }

[ "$(id -u)" = 0 ] || die "run with sudo"
if [ $# -eq 0 ]; then
  found=""
  [ -f "$units/mediator-hub.service" ] && found="$found hub"
  if [ -f "$units/mediator-agent.service" ] || [ -f "$units/mtnet-agent.service" ]; then found="$found network"; fi
  { [ -f "$units/mediator.service" ] || [ -z "$found" ]; } && found="$found files"
  set -- $found
  echo "installing:$found"
fi
for part in "$@"; do
  case $part in
    hub | network | files) ;;
    *) die "unknown part: $part" ;;
  esac
done
# Always in this order: the hub must be up before agents connect to it.
parts=""
for part in hub network files; do
  case " $* " in *" $part "*) parts="$parts $part" ;; esac
done

[ "$(uname -m)" = x86_64 ] || die "this program is built for x86_64 computers"
[ -f "$program" ] || die "$program is missing"
for part in $parts; do
  [ -f "$here/$(service_of "$part").service" ] || die "$here/$(service_of "$part").service is missing"
done
chmod +x "$program"
"$program" help >/dev/null || die "the program does not run on this computer"

# --- Back up ---

mkdir -p "$backup"
chmod 700 "$backup"
: >"$backup/enabled"
: >"$backup/created"
for part in $parts; do
  for name in $(service_of "$part") $(replaced_by "$part"); do
    if [ -f "$units/$name.service" ]; then cp -p "$units/$name.service" "$backup/"; fi
    if systemctl is-enabled --quiet "$name" 2>/dev/null; then echo "$name" >>"$backup/enabled"; fi
  done
done
if [ -f "$installed" ]; then cp -p "$installed" "$backup/mediator"; fi
# Network identities and the hub's data are small; files stay where they are.
for data in mtnet mtnet-coordinator; do
  if [ -d "$ROOT/var/lib/$data" ]; then
    (umask 077; tar -C "$ROOT/var/lib" -czf "$backup/$data.tar.gz" "$data")
  fi
done
echo "backup: $backup"

restore() {
  status=$?
  trap - EXIT
  [ "$status" -ne 0 ] || exit 0
  set +e
  echo "!!! installation failed, restoring the previous setup" >&2
  for part in $parts; do
    name=$(service_of "$part")
    systemctl disable --now "$name" >/dev/null 2>&1
    if [ -f "$backup/$name.service" ]; then
      cp -p "$backup/$name.service" "$units/"
    else
      rm -f "$units/$name.service"
    fi
  done
  for file in $(cat "$backup/created"); do rm -f "$file"; done
  if [ -f "$backup/mediator" ]; then cp -p "$backup/mediator" "$installed"; fi
  systemctl daemon-reload
  for name in $(cat "$backup/enabled"); do
    systemctl enable "$name" >/dev/null 2>&1
    systemctl restart "$name"
    echo "$name: $(systemctl is-active "$name")" >&2
  done
  exit "$status"
}
trap restore EXIT

# --- Install ---

getent group mediator >/dev/null || groupadd --system mediator
for part in $parts; do
  case $part in
    files)
      id mediator >/dev/null 2>&1 ||
        useradd --system --gid mediator --no-create-home --shell /usr/sbin/nologin mediator
      ;;
    hub)
      id mtnet >/dev/null 2>&1 ||
        useradd --system --user-group --no-create-home --shell /usr/sbin/nologin mtnet
      ;;
  esac
done

# Options set for the earlier services carry over.
carry_over() { # old file, new file, old variable, new variable
  if [ -f "$ROOT/etc/default/$1" ] && [ ! -e "$ROOT/etc/default/$2" ]; then
    echo "$ROOT/etc/default/$2" >>"$backup/created"
    sed "s/^$3=/$4=/" "$ROOT/etc/default/$1" >"$ROOT/etc/default/$2"
  fi
}

for part in $parts; do
  old=$(replaced_by "$part")
  if [ -n "$old" ] && [ -f "$units/$old.service" ]; then
    echo "stopping $old (replaced)"
    systemctl disable --now "$old" >/dev/null 2>&1
  fi
  case $part in
    hub) carry_over mtnet-coordinator mediator-hub MTNET_COORDINATOR_ARGS MEDIATOR_HUB_ARGS ;;
    network) carry_over mtnet mediator-agent MTNET_ARGS MEDIATOR_AGENT_ARGS ;;
  esac
done

# Moved into place in one step, which works even while the old one is running.
install -m 755 "$program" "$installed.new"
mv -f "$installed.new" "$installed"
for part in $parts; do
  install -m 644 "$here/$(service_of "$part").service" "$units/"
done
systemctl daemon-reload
for part in $parts; do
  name=$(service_of "$part")
  systemctl enable "$name" >/dev/null 2>&1
  systemctl restart "$name"
done

# --- Check ---

sleep "$pause"
failed=0
for part in $parts; do
  name=$(service_of "$part")
  state=$(systemctl is-active "$name" || true)
  restarts=$(systemctl show "$name" -p NRestarts --value)
  echo "$name: $state"
  if [ "$state" != active ] || [ "${restarts:-0}" != 0 ]; then
    failed=1
    journalctl -u "$name" -n 15 --no-pager -o cat >&2 || true
  fi
done
[ "$failed" = 0 ] || die "a service did not start"

trap - EXIT

# --- Make a files server easy to use ---

# yes_to QUESTION DEFAULT: asks at a terminal, otherwise takes the default.
yes_to() {
  answer=""
  if [ -n "${ANSWER_ALL:-}" ]; then
    answer=$ANSWER_ALL
  elif [ -t 0 ]; then
    printf '%s [%s] ' "$1" "$([ "$2" = y ] && echo 'Y/n' || echo 'y/N')"
    read -r answer || answer=""
  fi
  case ${answer:-$2} in y | Y | yes) return 0 ;; *) return 1 ;; esac
}

# This computer's addresses on home networks.
home_networks() {
  ip -4 -o addr show scope global 2>/dev/null |
    awk '$2 !~ /^(docker|br-|veth|virbr|mtnet|wg|tun|tap|tailscale)/ { print $4 }' |
    grep -E '^(10\.|192\.168\.|172\.(1[6-9]|2[0-9]|3[01])\.)' || true
}

case " $parts " in
  *" files "*)
    if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q '^Status: active'; then
      if yes_to "Let devices on your home network reach MEDIA-TOR through the firewall?" y; then
        for address in $(home_networks); do
          # The rule names the network, such as 192.168.1.0/24.
          network=$(echo "$address" | awk -F'[./]' '{
            n = $1 * 16777216 + $2 * 65536 + $3 * 256 + $4; size = 2 ^ (32 - $5); n = n - n % size
            printf "%d.%d.%d.%d/%d", int(n / 16777216), int(n / 65536) % 256, int(n / 256) % 256, n % 256, $5 }')
          ufw allow from "$network" to any port 8080,8444 proto tcp >/dev/null && echo "firewall: allowed $network"
        done
        # Also from your own private network, if this computer is on one.
        if [ -f "$units/mediator-agent.service" ]; then
          ufw allow in on mtnet0 to any port 8080,8444 proto tcp >/dev/null || true
        fi
      fi
    fi
    if [ ! -e "$ROOT/etc/systemd/logind.conf.d/mediator-awake.conf" ] &&
      yes_to "Keep this computer awake, even with the lid closed? Choose y for a server." n; then
      if systemctl mask sleep.target suspend.target hibernate.target hybrid-sleep.target >/dev/null 2>&1 &&
        mkdir -p "$ROOT/etc/systemd/logind.conf.d" &&
        printf '[Login]\nHandleLidSwitch=ignore\nHandleLidSwitchExternalPower=ignore\nHandleLidSwitchDocked=ignore\n' \
          >"$ROOT/etc/systemd/logind.conf.d/mediator-awake.conf"; then
        echo "this computer will stay awake (the lid setting applies after a restart)"
      else
        echo "warning: could not set this computer to stay awake" >&2
      fi
    fi
    ;;
esac

echo
echo "MEDIA-TOR is installed."
case " $parts " in
  *" files "*)
    echo
    echo "Open it from any device on your home network:"
    for address in $(home_networks); do echo "    https://${address%/*}:8444"; done
    echo "    https://mediator.local:8444"
    echo "Your browser warns once about the certificate: it is this server's own."
    if [ -s "$ROOT/var/lib/mediator/setup-code" ]; then
      echo
      echo "To create your account, enter this setup code on that page:"
      echo "    $(cat "$ROOT/var/lib/mediator/setup-code")"
    fi
    ;;
esac
case " $parts " in
  *" network "*) echo "Network status: sudo mediator status" ;;
esac
case " $parts " in
  *" hub "*) echo "Dashboard password: sudo runuser -u mtnet -- mediator hub passwd" ;;
esac
