#!/bin/sh
# The logic analyzer bench demo: a Cypress FX2 board on USB, or a simulated one,
# and ktestd serving the rack on https://localhost:8446/. Ctrl-C stops it.
#
#   ./demo.sh       the board if one is plugged in, else the simulator
#   ./demo.sh sim   the simulator, board or no board
#
# FIRMWARE names sigrok's fx2lafw image, if it is not where packages put it.
set -e
cd "$(dirname "$0")"

if ! ip link show vcan0 >/dev/null 2>&1; then
    echo "vcan0 is missing; create it with:" >&2
    echo "  sudo modprobe vcan && sudo ip link add dev vcan0 type vcan && sudo ip link set up vcan0" >&2
    exit 1
fi
(cd ../.. && GO111MODULE=on go build -o examples/la-bench/bin/ ./cmd/ktestd ./cmd/lacap)

firmware=${FIRMWARE:-/usr/share/sigrok-firmware/fx2lafw-cypress-fx2.fw}
source=sim:uart:115200:hello+square:1000+square:50000
names=uart+1kHz+50kHz
if [ "${1:-}" != sim ] && [ -n "$(bin/lacap -list)" ]; then
    if [ ! -r "$firmware" ] && bin/lacap -list | grep -q 'no firmware'; then
        echo "la-bench: the board needs sigrok's firmware: install sigrok-firmware-fx2lafw, or set FIRMWARE" >&2
        exit 1
    fi
    source=usb
    names=
    echo "la-bench: the board on USB" >&2
else
    echo "la-bench: the simulator: a UART saying hello, 1 kHz and 50 kHz" >&2
fi

if [ ! -f tokens ] || [ ! -s token ]; then
    (umask 077 && bin/ktestd -new-token demo:operate 2>&1 >tokens | tail -n 1 > token)
fi
[ -f rack.json ] || cp panel.json rack.json

(sleep 1; printf '\n  Open https://localhost:8446/ in Chrome and log in with this token:\n\n    %s\n\n' "$(cat token)") &
bin/ktestd -https :8446 -tokens tokens -panel rack.json -la-firmware "$firmware" \
    -la la1="$source",rate=1M,length=100ms${names:+,names=$names} \
    -sock /tmp/ktest-la-demo.sock -o demo.logb vcan0
