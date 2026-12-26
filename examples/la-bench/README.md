# Logic analyzer bench demo

The rack driving a Cypress FX2 board (CY7C68013A, the one sigrok and PulseView
use) as a logic analyzer: its captures drawn a lane an input, with buttons to
take one and to say what it triggers on.

    ./demo.sh       # the board if one is plugged in, else the simulator
    ./demo.sh sim   # the simulator, board or no board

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
- **A filled block** is a stretch where the input changed too often to draw.
  Zoom in and it opens into edges, unless the capture has more than 65,536
  changes: then the page is sent close-lying ones merged, and the line under the
  trace says so. The recording always has every change.

## What the recording holds

    la1.logic     every change of every input, each capture a run of its own
    la1.acq       an account of each capture: how it ended, its trigger, how well
                  its place on the timeline is known, the board clock's drift
    la1.capture   the settings: asked for, and in force
    la1.trigger   the same, for each input's part in the trigger
    la1.control   every decision the control plane took

The picture the page is sent, `la1.view`, is in the rack's stream only.
