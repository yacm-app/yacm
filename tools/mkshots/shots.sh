#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-or-later
# Copyright (C) 2026 The YACM Authors. Additional terms under GPLv3 section 7: see NOTICE.md.
#
# The demo devices of the screenshots (Linux): each on its own loopback
# address from "mkshots -devices", SSH on 2222 and telnet on 2323, with
# connections from this computer to ports 22 and 23 of those addresses
# forwarded there (iptables), so the sessions show no port.
#   shots.sh start   adds the addresses and rules (sudo), starts the devices
#   shots.sh stop    stops them and removes the addresses and rules
# YACM_DEMO_DEVICE names the demo device program (default: ./yacm-demo-device).
set -eu
dev=${YACM_DEMO_DEVICE:-./yacm-demo-device}
list=${SHOTS_DEVICES:-devices.txt}
state=${XDG_CACHE_HOME:-$HOME/.cache}/yacm-shots
sudo=sudo
[ "$(id -u)" = 0 ] && sudo=
case "${1:-}" in
start)
	mkdir -p "$state"
	while read -r name addr; do
		$sudo ip addr add "$addr/32" dev lo 2>/dev/null || true
		for p in 22:2222 23:2323; do
			$sudo iptables -t nat -C OUTPUT -p tcp -d "$addr" --dport "${p%:*}" -j DNAT --to-destination "$addr:${p#*:}" 2>/dev/null ||
				$sudo iptables -t nat -A OUTPUT -p tcp -d "$addr" --dport "${p%:*}" -j DNAT --to-destination "$addr:${p#*:}"
		done
		mkdir -p "$state/$name"
		"$dev" -hostname "$name" -ssh "$addr:2222" -ssh-legacy "" -telnet "$addr:2323" \
			-hostkey "$state/$name/hostkey" -flash "$state/$name/flash" >"$state/$name/log" 2>&1 &
		echo $! >"$state/$name/pid"
	done <"$list"
	echo "started $(wc -l <"$list") demo devices"
	;;
stop)
	while read -r name addr; do
		[ -f "$state/$name/pid" ] && kill "$(cat "$state/$name/pid")" 2>/dev/null || true
		rm -f "$state/$name/pid"
		for p in 22:2222 23:2323; do
			$sudo iptables -t nat -D OUTPUT -p tcp -d "$addr" --dport "${p%:*}" -j DNAT --to-destination "$addr:${p#*:}" 2>/dev/null || true
		done
		$sudo ip addr del "$addr/32" dev lo 2>/dev/null || true
	done <"$list"
	echo "stopped"
	;;
*)
	echo "usage: $0 start|stop" >&2
	exit 2
	;;
esac
