# AD9834 signal generator on a Raspberry Pi Pico 2, in MicroPython.
#
# Wiring (the AD9834 board has its own 3.3 V regulator, so it takes 5 V):
#
#   Pico pin 40  VBUS   5V
#   Pico pin 23  GND    GND
#   Pico pin 22  GP17   FSYNC
#   Pico pin 24  GP18   SCLK
#   Pico pin 25  GP19   SDATA
#   Pico pin 38  GND    RESET, FSELECT, PSELECT, SLEEP
#
# Protocol, over the USB serial port: one command per line, one answer per
# line. An answer starts with OK or ERR.
#
#   *IDN?            OK ktest,AD9834,<mclk>,<version>
#   FREQ <Hz>        OK <Hz the chip was given>
#   PHASE <deg>      OK <degrees the chip was given>
#   WAVE SINE|TRI    OK <wave>
#   SQUARE ON|OFF    OK <state>: a square wave as well, of the same frequency,
#                    at SIGN BIT OUT while the output is on; not with TRI
#   OUT ON|OFF       OK <state>
#   HOLD <s>         OK <s>: switch the output off when no command has come for
#                    this long; 0, as at power-up, is never
#   STATE?           OK FREQ <Hz> PHASE <deg> WAVE <wave>
#                       SQUARE <state> OUT <state>
#
# The AD9834 cannot be read back: every answer is what was sent to it.
# Ctrl-C switches the output off and leaves the MicroPython prompt.

import select
import sys
import time

from machine import Pin, SPI

VERSION = "3"
MCLK = 75_000_000  # Hz, as marked on the board's oscillator

# Control register. PIN/SW (bit 9) stays 0, so the chip ignores its RESET,
# FSELECT and PSELECT pins and takes those settings from here.
B28 = 1 << 13  # a frequency is written as two consecutive words
RESET = 1 << 8  # holds the DAC at midscale
SLEEP12 = 1 << 6  # powers the DAC down
OPBITEN = 1 << 5  # connects SIGN BIT OUT; without it the pin floats
DIV2 = 1 << 3  # the square wave at the full frequency, not at half of it
MODE = 1 << 1  # triangle instead of sine

FREQ0 = 0x4000
PHASE0 = 0xC000

MAX_LINE = 64
MAX_HOLD = 3600  # s


def parse_micro(text):
    """Reads a plain decimal as an integer number of millionths.

    MicroPython's floats are single precision here, which is too coarse for a
    28-bit frequency word, so the arithmetic is all in integers.
    """
    whole, dot, frac = text.partition(".")
    if not (whole or frac) or not (whole + frac + "0").isdigit() or len(frac) > 6:
        raise ValueError("bad number")
    return int(whole or "0") * 1000000 + int((frac + "000000")[:6])


def format_micro(n):
    return "%d.%06d" % (n // 1000000, n % 1000000)


def divide(a, b):
    """Integer division, rounded to nearest."""
    return (a + b // 2) // b


class AD9834:
    def __init__(self):
        self.fsync = Pin(17, Pin.OUT, value=1)
        # Mode 2: the clock idles high and data is taken on its falling edge.
        self.spi = SPI(
            0, baudrate=1_000_000, polarity=1, phase=0, sck=Pin(18), mosi=Pin(19)
        )
        self.freq_word = 0
        self.phase_word = 0
        self.triangle = False
        self.square = False
        self.on = False
        self.hold_us = 0
        self.heard = time.ticks_ms()
        self.off()
        self.set_freq(1000 * 1000000)
        self.set_phase(0)

    def write(self, word):
        self.fsync(0)
        self.spi.write(bytes((word >> 8, word & 0xFF)))
        self.fsync(1)

    def control(self, bits=0):
        self.write(B28 | (MODE if self.triangle else 0) | bits)

    def run(self):
        self.control(OPBITEN | DIV2 if self.square else 0)

    def set_freq(self, uhz):
        word = divide(uhz << 28, MCLK * 1000000)
        if word < 1 or uhz > MCLK * 500000:
            raise ValueError("frequency out of range")
        self.write(FREQ0 | (word & 0x3FFF))
        self.write(FREQ0 | (word >> 14))
        self.freq_word = word

    def set_phase(self, udeg):
        if udeg >= 360 * 1000000:
            raise ValueError("phase out of range")
        word = divide(udeg << 12, 360 * 1000000) & 0xFFF
        self.write(PHASE0 | word)
        self.phase_word = word

    def set_wave(self, triangle):
        if triangle and self.square:
            raise ValueError("no triangle with the square output on")
        self.triangle = triangle
        if self.on:
            self.run()

    def set_square(self, square):
        if square and self.triangle:
            raise ValueError("no square output with a triangle")
        self.square = square
        if self.on:
            self.run()

    def start(self):
        if not self.on:
            self.control(RESET)  # wake the DAC before the waveform starts
            time.sleep_ms(1)
            self.run()
            self.on = True

    def off(self):
        # Reset alone would leave the DAC at midscale; asleep it gives no current.
        self.control(RESET | SLEEP12)
        self.on = False

    def set_hold(self, us):
        if us > MAX_HOLD * 1000000:
            raise ValueError("hold out of range")
        self.hold_us = us

    def hear(self):
        self.heard = time.ticks_ms()

    def expire(self):
        """Switches the output off when the computer has gone silent."""
        if self.on and self.hold_us:
            if time.ticks_diff(time.ticks_ms(), self.heard) * 1000 > self.hold_us:
                self.off()

    def freq(self):
        return format_micro(divide(self.freq_word * MCLK * 1000000, 1 << 28))

    def phase(self):
        return format_micro(divide(self.phase_word * 360 * 1000000, 1 << 12))

    def wave(self):
        return "TRI" if self.triangle else "SINE"

    def sq(self):
        return "ON" if self.square else "OFF"

    def out(self):
        return "ON" if self.on else "OFF"


def execute(gen, line):
    words = line.upper().split()
    cmd, args = words[0], words[1:]
    if cmd in ("*IDN?", "STATE?"):
        if args:
            raise ValueError("unexpected argument")
        if cmd == "*IDN?":
            return "ktest,AD9834,%d,%s" % (MCLK, VERSION)
        return "FREQ %s PHASE %s WAVE %s SQUARE %s OUT %s" % (
            gen.freq(),
            gen.phase(),
            gen.wave(),
            gen.sq(),
            gen.out(),
        )
    if cmd not in ("FREQ", "PHASE", "WAVE", "SQUARE", "OUT", "HOLD"):
        raise ValueError("unknown command")
    if len(args) != 1:
        raise ValueError("one argument expected")
    arg = args[0]
    if cmd == "FREQ":
        gen.set_freq(parse_micro(arg))
        return gen.freq()
    if cmd == "PHASE":
        gen.set_phase(parse_micro(arg))
        return gen.phase()
    if cmd == "HOLD":
        gen.set_hold(parse_micro(arg))
        return format_micro(gen.hold_us)
    if cmd == "WAVE":
        if arg not in ("SINE", "TRI"):
            raise ValueError("SINE or TRI expected")
        gen.set_wave(arg == "TRI")
        return gen.wave()
    if arg not in ("ON", "OFF"):
        raise ValueError("ON or OFF expected")
    if cmd == "SQUARE":
        gen.set_square(arg == "ON")
        return gen.sq()
    if arg == "ON":
        gen.start()
    else:
        gen.off()
    return gen.out()


def read_line(gen, poller):
    """Reads up to CR or LF. Returns None for a line that is too long."""
    line = ""
    while True:
        gen.expire()
        if not poller.poll(50):
            continue
        c = sys.stdin.read(1)
        if c in ("\r", "\n"):
            return line if len(line) <= MAX_LINE else None
        if len(line) <= MAX_LINE:
            line += c


def main():
    gen = AD9834()
    poller = select.poll()
    poller.register(sys.stdin, select.POLLIN)
    try:
        while True:
            line = read_line(gen, poller)
            gen.hear()
            if line is None:
                print("ERR line too long")
            elif line.strip():
                try:
                    print("OK " + execute(gen, line))
                except ValueError as e:
                    print("ERR " + str(e))
    finally:
        gen.off()


if __name__ == "__main__":
    main()
