#!/bin/sh
# The signal generator demo: an AD9834 behind a Pico 2 on USB, or a simulated
# one, and ktestd serving the rack on https://localhost:8447/. Ctrl-C stops it.
#
#   ./demo.sh              the generator on USB if one is plugged in, else the simulator
#   ./demo.sh /dev/ttyACM1 that serial port
#   ./demo.sh sim          the simulator, generator or no generator
set -e
cd "$(dirname "$0")"

if ! ip link show vcan0 >/dev/null 2>&1; then
    echo "vcan0 is missing; create it with:" >&2
    echo "  sudo modprobe vcan && sudo ip link add dev vcan0 type vcan && sudo ip link set up vcan0" >&2
    exit 1
fi
(cd ../.. && GO111MODULE=on go build -o examples/gen-bench/bin/ ./cmd/ktestd ./cmd/gensim)

# MicroPython's USB ids. Any board running it has them: ktestd then finds out
# whether the generator's firmware is on it.
find_gen() {
    for tty in /sys/class/tty/ttyACM*; do
        [ -e "$tty" ] || continue
        usb=$(readlink -f "$tty/device/..")
        if [ "$(cat "$usb/idVendor" 2>/dev/null)" = 2e8a ] && [ "$(cat "$usb/idProduct" 2>/dev/null)" = 0005 ]; then
            echo "/dev/$(basename "$tty")"
            return
        fi
    done
}

dev=${1:-}
[ -n "$dev" ] || dev=$(find_gen)
if [ -z "$dev" ] || [ "$dev" = sim ]; then
    # gensim reads its faults from stdin; a fifo keeps them reachable from
    # another terminal: echo hang > examples/gen-bench/faults
    rm -f faults && mkfifo faults
    (while :; do cat faults; done) | bin/gensim -link ttyGEN -transcript gen.log &
    sim=$!
    trap 'kill $sim 2>/dev/null; pkill -P $$ 2>/dev/null; rm -f faults' EXIT
    sleep 0.5
    dev=ttyGEN
    echo "gen-bench: the simulated generator; give it faults with: echo hang > $(pwd)/faults" >&2
else
    if [ ! -r "$dev" ] || [ ! -w "$dev" ]; then
        echo "gen-bench: $dev is not readable and writable by you; add yourself to its group:" >&2
        echo "  sudo usermod -aG $(stat -c %G "$dev") $USER   (then log in again)" >&2
        exit 1
    fi
    echo "gen-bench: the generator on $dev" >&2
fi

if [ ! -f tokens ] || [ ! -s token ]; then
    (umask 077 && bin/ktestd -new-token demo:operate 2>&1 >tokens | tail -n 1 > token)
fi
[ -f rack.json ] || cp panel.json rack.json

(sleep 1; printf '\n  Open https://localhost:8447/ in Chrome and log in with this token:\n\n    %s\n\n' "$(cat token)") &
bin/ktestd -https :8447 -tokens tokens -panel rack.json -limits limits.json \
    -gen gen1="$dev" -procedures procedures -sock /tmp/ktest-gen-demo.sock -o demo.logb vcan0
