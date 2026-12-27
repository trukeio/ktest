# Signal generator bench demo

The rack driving an AD9834 signal generator through a Raspberry Pi Pico 2:
frequency, phase, waveform and output.

    ./demo.sh              # the generator on USB if one is plugged in, else the simulator
    ./demo.sh /dev/ttyACM1 # that serial port
    ./demo.sh sim          # the simulator, generator or no generator

It builds ktestd and gensim, makes a login token the first time, and runs until
Ctrl-C, recording to `demo.logb`. Open `https://localhost:8447/`, accept the
self-signed certificate and paste the token it prints. It needs `vcan0`, and
says how to make it if it is missing.

## The generator

The wiring is at the top of `firmware/ad9834/main.py`. To install it, put
MicroPython for the Pico 2 on the board, then:

    uvx mpremote connect /dev/ttyACM0 cp firmware/ad9834/main.py :main.py + reset

`MCLK` in that file must be the frequency of the oscillator on the AD9834
board. The amplitude cannot be set.

## Things to try

- Take control of `gen1`, arm it, switch the output on and change the frequency.
  The chip takes steps of about 0.28 Hz: ask for 10 Hz and 10.058 Hz is sent.
- Ask for 2 MHz. `limits.json` allows 1 MHz, so it is refused.
- Press **STOP**. The output goes off.
- With the simulator, `echo hang > faults` makes it stop answering, and again
  makes it answer. When ktestd is back in touch the output is off.

## A procedure

`procedures/steps.robot` steps through 1, 10 and 100 kHz, 8 seconds each, with
the square output on, and switches the output off at the end. With the demo
running and nobody holding the lease of `gen1`:

    K="curl -s --unix-socket /tmp/ktest-gen-demo.sock"
    $K -d '{"file":"steps.robot","test":"Steps"}' http://ktest/procedures/run
    $K -X DELETE http://ktest/procedures/run     # stop it

`Over The Limit` asks for 2 MHz and fails as refused.

## What the rack does not know

What the rack shows as applied is what the Pico sent to the chip, which cannot
be read back. Measure the output to know what is on it.
