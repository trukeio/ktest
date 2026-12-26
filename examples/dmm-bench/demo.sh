#!/bin/sh
# The multimeter bench demo: a FNIRSI TMP-610S on USB, or a simulated one, and
# ktestd serving the rack on https://localhost:8445/. Ctrl-C stops it.
#
#   ./demo.sh              the meter on USB if one is plugged in, else the simulator
#   ./demo.sh /dev/ttyACM1 that serial port
#   ./demo.sh sim          the simulator, meter or no meter
set -e
cd "$(dirname "$0")"

if ! ip link show vcan0 >/dev/null 2>&1; then
    echo "vcan0 is missing; create it with:" >&2
    echo "  sudo modprobe vcan && sudo ip link add dev vcan0 type vcan && sudo ip link set up vcan0" >&2
    exit 1
fi
(cd ../.. && GO111MODULE=on go build -o examples/dmm-bench/bin/ ./cmd/ktestd ./cmd/dmmsim)

# The meter's serial port is the AT32's CDC interface, 2E3C:5740. In its USB
# drive mode (USB Sharing, or the upgrade bootloader) it is 2E3C:5720 and has
# no serial port at all.
find_meter() {
    for tty in /sys/class/tty/ttyACM*; do
        [ -e "$tty" ] || continue
        usb=$(readlink -f "$tty/device/..")
        if [ "$(cat "$usb/idVendor" 2>/dev/null)" = 2e3c ] && [ "$(cat "$usb/idProduct" 2>/dev/null)" = 5740 ]; then
            echo "/dev/$(basename "$tty")"
            return
        fi
    done
}

dev=${1:-}
[ -n "$dev" ] || dev=$(find_meter)
if [ -z "$dev" ] || [ "$dev" = sim ]; then
    # dmmsim reads its front-panel buttons from stdin; a fifo keeps them
    # reachable from another terminal: echo screen > examples/dmm-bench/buttons
    rm -f buttons && mkfifo buttons
    (while :; do cat buttons; done) | bin/dmmsim -link ttyDMM -transcript dmm.log &
    sim=$!
    trap 'kill $sim 2>/dev/null; pkill -P $$ 2>/dev/null; rm -f buttons' EXIT
    sleep 0.5
    dev=ttyDMM
    echo "dmm-bench: the simulated meter; press its buttons with: echo screen > $(pwd)/buttons" >&2
else
    if [ ! -r "$dev" ] || [ ! -w "$dev" ]; then
        echo "dmm-bench: $dev is not readable and writable by you; add yourself to its group:" >&2
        echo "  sudo usermod -aG $(stat -c %G "$dev") $USER   (then log in again)" >&2
        exit 1
    fi
    echo "dmm-bench: the meter on $dev; keep it on its multimeter screen" >&2
fi

if [ ! -f tokens ] || [ ! -s token ]; then
    (umask 077 && bin/ktestd -new-token demo:operate 2>&1 >tokens | tail -n 1 > token)
fi
[ -f rack.json ] || cp panel.json rack.json

(sleep 1; printf '\n  Open https://localhost:8445/ in Chrome and log in with this token:\n\n    %s\n\n' "$(cat token)") &
bin/ktestd -https :8445 -tokens tokens -panel rack.json \
    -dmm dmm1="$dev" -sock /tmp/ktest-dmm-demo.sock -o demo.logb vcan0
