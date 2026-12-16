#!/bin/sh
# Adds the loopback aliases network-namespace takes on macOS, one for each namespace that runs at
# once: 127.0.0.2 to 127.0.0.(COUNT+1). macOS forgets them when it restarts, so --install also
# installs a launch daemon that adds them at each boot, and --uninstall removes it.
#
# Usage: sudo scripts/macos-loopback-aliases.sh [--install | --uninstall] [COUNT]
#
# COUNT is 8 by default.
set -eu

label=ai.orianna.network-namespace.loopback-aliases
plist=/Library/LaunchDaemons/$label.plist
action=add
count=8

for arg in "$@"; do
	case $arg in
	--install) action=install ;;
	--uninstall) action=uninstall ;;
	[0-9]*) count=$arg ;;
	*)
		echo "usage: sudo $0 [--install | --uninstall] [COUNT]" >&2
		exit 2
		;;
	esac
done

if [ "$(uname)" != Darwin ]; then
	echo "$0: this is for macOS" >&2
	exit 1
fi

if [ "$(id -u)" != 0 ]; then
	echo "$0: run it with sudo, as ifconfig needs root" >&2
	exit 1
fi

if [ "$count" -lt 1 ] || [ "$count" -gt 253 ]; then
	echo "$0: COUNT is from 1 to 253" >&2
	exit 2
fi

add() {
	i=2
	while [ "$i" -le $((count + 1)) ]; do
		ifconfig lo0 alias "127.0.0.$i" up
		i=$((i + 1))
	done

	echo "lo0 has aliases 127.0.0.2 to 127.0.0.$((count + 1))"
}

install() {
	commands=""
	i=2
	while [ "$i" -le $((count + 1)) ]; do
		commands="$commands /sbin/ifconfig lo0 alias 127.0.0.$i up;"
		i=$((i + 1))
	done

	cat >"$plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>$label</string>
	<key>ProgramArguments</key>
	<array>
		<string>/bin/sh</string>
		<string>-c</string>
		<string>$commands</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
</dict>
</plist>
PLIST
	chmod 644 "$plist"
	launchctl bootout system "$plist" 2>/dev/null || true
	launchctl bootstrap system "$plist"
	echo "installed $plist, which adds the aliases at each boot"
}

uninstall() {
	launchctl bootout system "$plist" 2>/dev/null || true
	rm -f "$plist"
	echo "removed $plist; the aliases stay until macOS restarts"
}

case $action in
add) add ;;
install)
	add
	install
	;;
uninstall) uninstall ;;
esac
