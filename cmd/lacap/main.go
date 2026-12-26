//go:build linux

// Command lacap captures digital signals with an FX2 logic analyzer board, and
// says what is on each input.
//
//	lacap -rate 24M -time 100ms -trigger 0=f -pre 1ms -o capture.vcd
//
// The file is a VCD, which PulseView and GTKWave open. The first use after the
// board is plugged in loads sigrok's firmware into it; see package la. -sim
// captures from a simulator instead: a comma-separated list of signals, one a
// channel, each 0, 1, square:hz or uart:baud:text.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/trukeio/ktest/la"
	"github.com/trukeio/ktest/la/decode"
)

func main() {
	list := flag.Bool("list", false, "list the boards connected and exit")
	port := flag.String("port", "", "the board's USB port, such as 1-5.4, if there are several")
	firmware := flag.String("firmware", la.DefaultFirmware, "sigrok's fx2lafw image for the board")
	rate := flag.String("rate", "1M", "samples a second: up to 24M, or 12M with -wide")
	wide := flag.Bool("wide", false, "sample 16 channels rather than 8")
	dur := flag.Duration("time", time.Second, "how long to capture, from the trigger if there is one; 0 is until interrupted")
	trigger := flag.String("trigger", "", "wait for a condition: 0=r,1=1 is channel 0 rising while 1 is high (0, 1, r, f, e)")
	pre := flag.Duration("pre", 0, "how much to keep from before the trigger")
	out := flag.String("o", "", "write the capture to this file, as VCD")
	names := flag.String("names", "", "the channels' names, comma-separated from channel 0")
	sim := flag.String("sim", "", "capture these simulated signals instead of a board's")
	dec := flag.String("decode", "", "read buses from the capture and print them: uart:d0:115200,lin:d1:19200,can:d2:500k/2M")
	flag.Parse()
	if flag.NArg() > 0 {
		fatalf("unexpected argument %q", flag.Arg(0))
	}

	if *list {
		bs, err := la.Find()
		if err != nil {
			fatalf("%v", err)
		}
		for _, b := range bs {
			state := "no firmware loaded"
			if b.Loaded {
				state = "fx2lafw loaded"
			}
			fmt.Printf("%s\t%s\n", b.Port, state)
		}
		return
	}

	r, err := la.ParseRate(*rate)
	if err != nil {
		fatalf("%v", err)
	}
	o := la.Options{Config: la.Config{Rate: r, Wide: *wide}}
	if err := o.Check(); err != nil {
		fatalf("%v", err)
	}
	if *dur < 0 || *pre < 0 {
		fatalf("-time and -pre cannot be negative")
	}
	o.Pre, o.Samples = o.Config.Samples(*pre), o.Config.Samples(*dur)
	if *trigger != "" {
		if o.Trigger, err = la.ParseTrigger(*trigger); err != nil {
			fatalf("%v", err)
		}
	}

	var decoders []decode.Decoder
	if *dec != "" {
		for _, spec := range strings.Split(*dec, ",") {
			d, err := decode.Parse(spec)
			if err == nil {
				err = d.Check(o.Config)
			}
			if err != nil {
				fatalf("%v", err)
			}
			decoders = append(decoders, d)
		}
	}

	var src la.Source
	if *sim != "" {
		s := &la.Sim{}
		for _, spec := range strings.Split(*sim, ",") {
			sig, err := la.ParseSignal(spec)
			if err != nil {
				fatalf("%v", err)
			}
			s.Signals = append(s.Signals, sig)
		}
		if len(s.Signals) > o.Channels() {
			fatalf("%d signals for %d channels", len(s.Signals), o.Channels())
		}
		src = s
	} else {
		b, err := la.Open(*port, *firmware)
		if err != nil {
			fatalf("%v", err)
		}
		defer b.Close()
		fmt.Fprintf(os.Stderr, "lacap: board at %s, firmware %s\n", b.Port, b.Firmware)
		src = b
	}

	stop := make(chan struct{})
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		signal.Stop(sig) // a second one ends the program
		close(stop)
	}()

	c, err := la.Run(src, o, stop)
	if err != nil {
		fatalf("%v", err)
	}
	report(c, strings.Split(*names, ","))
	for _, d := range decoders {
		zero := c.First
		if c.Triggered {
			zero = c.Trigger
		}
		for _, it := range d.Decode(c) {
			// From the trigger, or from the first sample without one.
			at := (float64(it.From) - float64(zero)) / float64(c.Rate)
			fmt.Printf("%14.9f  %-8s %s\n", at, d.Name(), d.Text(it))
		}
	}
	if *out != "" {
		if err := write(c, *out, strings.Split(*names, ",")); err != nil {
			fatalf("%v", err)
		}
	}
	if c.End == la.Overrun || c.End == la.Full {
		os.Exit(3) // a capture, but a short one
	}
}

func write(c *la.Capture, path string, names []string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := c.WriteVCD(f, names); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// report says how the capture went and what each input did.
func report(c *la.Capture, names []string) {
	length := c.Duration(c.Len())
	fmt.Printf("%s: %d samples, %v at %s, %d changes\n", c.End, c.Len(), length, la.FormatRate(c.Rate), len(c.Changes))
	if c.Triggered {
		fmt.Printf("trigger: %v into the capture, %v after sampling began\n", c.Duration(c.Trigger-c.First), c.Duration(c.Trigger))
	}
	if !c.Latest.IsZero() {
		fmt.Printf("sampling began: %s, known to %v\n", c.Earliest.Format("15:04:05.000000"), c.Latest.Sub(c.Earliest).Round(time.Microsecond))
	}
	if c.HaveDrift {
		fmt.Printf("sample clock: %+.0f ppm against this computer's\n", c.Drift)
	}
	for ch := range c.Channels() {
		var rises, falls int
		var firstRise, lastRise uint64
		prev := c.Init >> ch & 1
		start := prev
		for _, x := range c.Changes {
			v := x.Bits() >> ch & 1
			if v == prev {
				continue
			}
			if prev = v; v == 1 {
				if rises == 0 {
					firstRise = x.At()
				}
				lastRise = x.At()
				rises++
			} else {
				falls++
			}
		}
		name := ""
		if ch < len(names) {
			name = names[ch]
		}
		switch {
		case rises+falls == 0:
			fmt.Printf("  %2d %-10s steady %d\n", ch, name, start)
		case rises < 2:
			fmt.Printf("  %2d %-10s %d edges\n", ch, name, rises+falls)
		default:
			hz := float64(rises-1) * float64(c.Rate) / float64(lastRise-firstRise)
			fmt.Printf("  %2d %-10s %d edges, %.6g Hz average\n", ch, name, rises+falls, hz)
		}
	}
}

func fatalf(format string, a ...any) {
	fmt.Fprintln(os.Stderr, "lacap: "+strings.TrimPrefix(fmt.Sprintf(format, a...), "la: "))
	os.Exit(1)
}
