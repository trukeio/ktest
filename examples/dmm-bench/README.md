# Multimeter bench demo

The rack driving a FNIRSI TMP-610S multimeter over USB: its reading on a meter
face, with buttons for its mode and range, and the reading plotted over the
last minute.

    ./demo.sh              # the meter on USB if one is plugged in, else the simulator
    ./demo.sh /dev/ttyACM1 # that serial port
    ./demo.sh sim          # the simulator, meter or no meter

It builds ktestd and dmmsim, makes a login token the first time, and runs until
Ctrl-C, recording to `demo.logb`. Open `https://localhost:8445/`, accept the
self-signed certificate and paste the token it prints. It needs `vcan0`, and
says how to make it if it is missing.

## The meter

The meter must be in its serial mode (USB `2E3C:5740`, `AT32 Virtual Com
Port`, `/dev/ttyACM*`), which is what it is after power-up. USB Sharing turns it
into a USB drive with no serial port. The demo finds it by its USB ids. You need
to be in the port's group (`dialout` on most systems).

**Keep it on its multimeter screen.** On the scope and generator screens the
meter answers only `DEVICESN?`. The rack shows "not on its multimeter screen",
greys the reading, refuses mode and range changes, and picks up again when you
come back.

## What is on screen

- **The meter face** (`dmm` widget, bound to `dmm1`). The big text is the
  meter's own screen text as it sent it (`-2.83mV`, `OLkΩ`), shown in red when
  it is over range. Above it are the mode and range the meter reports. The bar
  is the reading against the full scale of a fixed range. On AUTO the scale is
  not known, so no bar is drawn.
- **Mode buttons**: V⎓, V~, V⎓~, A⎓, A~, A⎓~, Ω, F, diode, continuity, Hz, °C.
  **Range buttons** are those of the mode in force, plus AUTO. Take control
  and arm `dmm1` first. A button lights when the *meter's reading* says it is
  in that mode or range, not when the write was answered OK.
- **The plot** is `dmm1.meas.value`, the reading in the mode's base unit (V,
  A, Ω, F, Hz, °C) with the SI prefix taken out. An OL reading has no value, so
  the line breaks.

## Things to try

- **Ω**, then **600Ω**: the simulator's 4.7 kΩ resistor reads `OLΩ`. **6kΩ**
  reads it.
- **V⎓**, then **600mV**: the 3.3 V rail is over range. **AUTO** brings it
  back.
- Press a mode button on the meter itself. The rack follows, and the recording
  marks the change as one the meter reported unasked (`event` 3, `seq` 0).
- Simulator only: `echo screen > buttons` moves it to its scope screen and back.
  `echo resb > buttons` selects RES_ON, which FUNC cannot.

## What the API refuses

The firmware answers `OK` to some names it does not select: `AUTO+` gives
AUTO, and `RES_ON` gives RES. ktestd refuses both rather than record a write
that did not happen:

    curl ... -X PUT -d '{"value": 8}' .../channels/dmm1.func.mode.set
    {"error":"the multimeter cannot do that: the meter answers OK to RES_ON and selects RES instead; use the meter's own button"}

A range is the full scale in the mode's unit (`6` is DCV's 6 V range, `6000` is
RES's 6 kΩ). `0` is AUTO. A range the current mode does not have is refused, and
the refusal lists the ranges it does have. Mode numbers are in the schema's
description: 1 DCV, 2 ACV, 3 ACDC_V, 4 DCI, 5 ACI, 6 ACDC_I, 7 RES, 8 RES_ON,
9 CAP, 10 DIODE, 11 CONT, 12 FREQ, 13 TEMP.

## What the recording holds

    dmm1.meas     every reading: the screen text, value, unit, mode and range as
                  the meter spelt them, and whether it was over range
    dmm1.func     mode and range: what a client asked for beside what the
                  meter's next reading named; connected and on-screen
    dmm1.control  every decision the control plane took

`dmm.log` (simulator only) is the meter's own account of every command and
answer.
