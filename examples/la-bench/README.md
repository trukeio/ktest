# Logic analyzer bench demo

The rack driving a Cypress FX2 board (CY7C68013A, the one sigrok and PulseView
use) as a logic analyzer: its captures drawn a lane an input, with buttons to
take one and to say what it triggers on.

    ./demo.sh       # the board if one is plugged in, else the simulator
    ./demo.sh sim   # the simulator, board or no board

The simulator has a UART, a LIN bus and a CAN bus on its first three inputs, and
they are decoded. For the board, say what is on which input:

    DECODE=uart:d0:115200+lin:d1:19200+can:d2:500k ./demo.sh

It builds ktestd and lacap, makes a login token the first time, and runs until
Ctrl-C, recording to `demo.logb`. Open `https://localhost:8446/`, accept the
self-signed certificate and paste the token it prints. It needs `vcan0`, and
says how to make it if it is missing.

The board needs sigrok's firmware, `fx2lafw-cypress-fx2.fw`, from the package
`sigrok-firmware-fx2lafw`; `FIRMWARE=/path/to/it ./demo.sh` takes it from
elsewhere. It goes into the board's RAM and is gone when the board is unplugged.

## What is on screen

- **Capture** takes one, **Repeat** one after another until **Stop**. Take
  control and arm `la1` first.
- **The selector beside each input** is its part in the trigger: low, high,
  rises, falls, or either edge. With none set a capture starts at once. The red
  line is the trigger, and the time axis counts from it.
- **Rate**, **Length** and **Before trigger** hold for the next capture; one
  changed while a capture is being taken is outlined until it does.
- **The wheel** zooms about the pointer, **dragging** moves along, a **double
  click** shows the whole capture. The pointer measures the input under it: how
  long this level lasts, and the frequency of the cycle it begins.
- **Under a decoded input** is what was read from it: a character, or a frame
  with its identifier and data, and in red what could not be read or was wrong.
  Point at it for the whole text. A dim one is a UART character read before the
  line had once been idle, which may not be where a character starts.
- **A filled block** is a stretch where the input changed too often to draw.
  Zoom in and it opens into edges, unless the capture has more than 65,536
  changes: then the page is sent close-lying ones merged, and the line under the
  trace says so. The recording always has every change.

## What the recording holds

    la1.logic     every change of every input, each capture a run of its own
    la1.acq       an account of each capture: how it ended, its trigger, how well
                  its place on the timeline is known, the board clock's drift
    la1.d0.uart   what was decoded, a stream for each decoder: d1.lin, d2.can
    la1.capture   the settings: asked for, and in force
    la1.trigger   the same, for each input's part in the trigger
    la1.control   every decision the control plane took

The picture the page is sent, `la1.view` and `la1.notes`, is in the rack's
stream only.

## The decoders

    uart:d0:115200       8N1; uart:d0:9600:7E2 for another form of character
    lin:d1:19200         either checksum; the rate is taken from each sync byte
    can:d2:500k          classic CAN, and FD frames that keep to one rate
    can:d2:500k/2M       and FD frames whose data goes at 2 Mbit/s

They are given to `-la` as `decode=`, joined by `+`, and hold until ktestd is
restarted. The capture's rate must be at least four samples a bit, of the data
rate too; the line under the trace says so if it is not.

The board's inputs take logic levels. Tap CAN and LIN at the transceiver's RXD
pin, not on the bus.
