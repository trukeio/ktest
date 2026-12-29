# Generator and scope bench demo

One rack with an AD9834 signal generator and a Siglent SDS1202X-E on its
outputs: set a frequency in one half and see it in the other.

    ./demo.sh                            # the scope simulated, the generator on USB if one is plugged in
    ./demo.sh 192.168.1.30               # the scope at that address
    ./demo.sh 192.168.1.30 /dev/ttyACM1  # and the generator on that serial port
    ./demo.sh sim sim                    # both simulated

It builds what it needs, makes a login token the first time, and runs until
Ctrl-C, recording to `demo.logb`. Open `https://localhost:8448/`, accept the
self-signed certificate and paste the token it prints. It needs `vcan0`, and
says how to make it if it is missing.

An instrument has one daemon at a time. Stop `gen-bench`, and anything else that
is connected to the scope, first.

## Wiring

- C1: the square output, SIGN BIT OUT
- C2: the sine output

The other way round works too, with the labels and the volts/div exchanged. For
the generator's own wiring and firmware see [gen-bench](../gen-bench/README.md).

ktestd cannot set the trigger. On the scope, set it to C1, rising edge, at a
level inside the square: with a trigger that never comes there are no
acquisitions, and so no traces.

## Things to try

- Take control of both instruments and arm them. Set the frequency to 1 kHz and
  switch on the output and the square output.
- With our board, these settings fit: 0.0002 seconds/div, C1 at 1 V/div and
  offset 0, C2 at 0.1 V/div and offset -0.34. Changing volts/div scales the
  offset too, so set the offset last.
- Set the waveform to triangle, with the square output off. The generator
  gives a square beside a sine only. Without the square on C1 the scope no longer
  triggers and the traces stand still: trigger on C2 to see the triangle.
- Press **STOP**. The generator's output goes off. The scope is left as it is.

With the simulators the traces do not follow the generator: they are not wired
together, and the simulated scope shows 1 kHz always.

## A procedure

`procedures/sweep.robot` steps through 500 Hz, 1, 2 and 5 kHz, waits at each for
the scope to have triggered, and switches the output off at the end. With the
demo running and nobody holding the lease of `gen1`:

    K="curl -s --unix-socket /tmp/ktest-gen-scope-demo.sock"
    $K -d '{"file":"sweep.robot","test":"Sweep"}' http://ktest/procedures/run
    $K -X DELETE http://ktest/procedures/run     # stop it

It does not judge the waveforms. They are in the recording, on one timeline with
the generator's settings.
