#!/bin/sh
# The generator and scope demo: an AD9834 behind a Pico 2 on USB and a Siglent
# SDS1202X-E on the network, in one rack on https://localhost:8448/. Either can
# be simulated. Ctrl-C stops it.
#
#   ./demo.sh                            the scope simulated; the generator on USB if one is plugged in
#   ./demo.sh 192.168.1.30               the scope at that address
#   ./demo.sh 192.168.1.30 /dev/ttyACM1  and the generator on that serial port
#   ./demo.sh sim sim                    both simulated, whatever is plugged in
set -e
cd "$(dirname "$0")"

if ! ip link show vcan0 >/dev/null 2>&1; then
    echo "vcan0 is missing; create it with:" >&2
    echo "  sudo modprobe vcan && sudo ip link add dev vcan0 type vcan && sudo ip link set up vcan0" >&2
    exit 1
fi
(cd ../.. && GO111MODULE=on go build -o examples/gen-scope-bench/bin/ ./cmd/ktestd ./cmd/gensim ./cmd/scopesim)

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

scope=${1:-sim}
gen=${2:-$(find_gen)}
[ -n "$gen" ] || gen=sim

if [ "$gen" != sim ]; then
    if [ ! -r "$gen" ] || [ ! -w "$gen" ]; then
        echo "gen-scope-bench: $gen is not readable and writable by you; add yourself to its group:" >&2
        echo "  sudo usermod -aG $(stat -c %G "$gen") $USER   (then log in again)" >&2
        exit 1
    fi
    # Two daemons on one serial port take each other's answers.
    if command -v fuser >/dev/null && fuser "$gen" >/dev/null 2>&1; then
        echo "gen-scope-bench: $gen is in use, by gen-bench perhaps; stop that first" >&2
        exit 1
    fi
fi

sims=
trap 'kill $sims 2>/dev/null; pkill -P $$ 2>/dev/null; rm -f faults' EXIT
if [ "$gen" = sim ]; then
    # gensim reads its faults from stdin; a fifo keeps them reachable from
    # another terminal: echo hang > examples/gen-scope-bench/faults
    rm -f faults && mkfifo faults
    (while :; do cat faults; done) | bin/gensim -link ttyGEN -transcript gen.log &
    sims="$sims $!"
    gen=ttyGEN
fi
if [ "$scope" = sim ]; then
    # The two simulators are not wired together: this one shows 1 kHz whatever
    # the generator is set to.
    bin/scopesim -addr 127.0.0.1:5028 -transcript scope.log -on 1,2 \
        -channels 'square:amp=1.7,freq=1000;sine:amp=0.29,ofst=0.32,freq=1000,noise=0.005' &
    sims="$sims $!"
    scope=127.0.0.1:5028
fi
case $scope in *:*) ;; *) scope=$scope:5025 ;; esac
sleep 0.5
echo "gen-scope-bench: the generator on $gen, the scope at $scope" >&2

if [ ! -f tokens ] || [ ! -s token ]; then
    (umask 077 && bin/ktestd -new-token demo:operate 2>&1 >tokens | tail -n 1 > token)
fi
[ -f rack.json ] || cp panel.json rack.json

(sleep 1; printf '\n  Open https://localhost:8448/ in Chrome and log in with this token:\n\n    %s\n\n' "$(cat token)") &
bin/ktestd -https :8448 -tokens tokens -panel rack.json -limits limits.json \
    -gen gen1="$gen" -scope scope1="$scope",2 -procedures procedures \
    -sock /tmp/ktest-gen-scope-demo.sock -o demo.logb vcan0
