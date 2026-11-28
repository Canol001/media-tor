#!/bin/sh
# Makes the one-file installer, dist/mediator-setup.run, from the built program.
#   sh deploy/package.sh
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
program=$root/dist/mediator-linux-amd64
[ -f "$program" ] || { echo "build $program first" >&2; exit 1; }
staging=$(mktemp -d)
trap 'rm -rf "$staging"' EXIT
cp "$program" "$root/deploy/install.sh" "$root/deploy/mediator.service" \
  "$root/deploy/mediator-agent.service" "$root/deploy/mediator-hub.service" "$staging/"
out=$root/dist/mediator-setup.run
cat >"$out" <<'EOF'
#!/bin/sh
# MEDIA-TOR installer and upgrader.   sudo sh mediator-setup.run [hub] [network] [files]
set -eu
[ "$(id -u)" = 0 ] || { echo "run it with: sudo sh $0" >&2; exit 1; }
work=$(mktemp -d /tmp/mediator-setup.XXXXXX)
trap 'rm -rf "$work"' EXIT
start=$(awk '/^__PROGRAM_FOLLOWS__$/ { print NR + 1; exit }' "$0")
tail -n +"$start" "$0" | tar -xz -C "$work" || { echo "the installer file is incomplete" >&2; exit 1; }
sh "$work/install.sh" "$@"
exit 0
__PROGRAM_FOLLOWS__
EOF
tar -C "$staging" -czf - . >>"$out"
chmod +x "$out"
ls -l "$out"
