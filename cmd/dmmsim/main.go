//go:build linux

// Command dmmsim is a simulated FNIRSI TMP-610S multimeter on a pseudo
// terminal: the serial port the real meter presents over USB, with a small
// test board on its probes. See package dmm for what it models.
//
//	dmmsim -link ./ttyDMM [flags]
//
// ktestd opens the link as it would open /dev/ttyACM0. -transcript logs every
// command and answer, the meter's own account of what it was told, written by
// nothing that writes Logb.
//
// Two front-panel buttons are on stdin, for what the serial port cannot do:
// a line "screen" toggles between the multimeter screen and the scope screen,
// on which the meter answers DEVICESN? and nothing else; "resb" presses the
// continuity-resistance button, RES_ON, which FUNC cannot select.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/trukeio/ktest/dmm"
	"github.com/trukeio/ktest/internal/tty"
)

func main() {
	link := flag.String("link", "", "make this a symlink to the pty, for a fixed path to give ktestd")
	transcript := flag.String("transcript", "", "log every command and answer to this file")
	noise := flag.Float64("noise", 0.0005, "relative noise on every reading")
	flag.Parse()

	master, slave, err := tty.OpenPty()
	if err != nil {
		fatalf("pty: %v", err)
	}
	// The simulator keeps the slave open itself, so that the master never
	// reads EIO between one client closing it and the next opening it.
	defer slave.Close()
	if err := tty.MakeRaw(slave); err != nil {
		fatalf("pty: %v", err)
	}
	if *link != "" {
		os.Remove(*link)
		if err := os.Symlink(slave.Name(), *link); err != nil {
			fatalf("%v", err)
		}
		defer os.Remove(*link)
		// A signal ends the program without running its defers, and the link
		// would be left pointing at a pty that is gone.
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		go func() {
			<-sig
			os.Remove(*link)
			os.Exit(0)
		}()
	}

	sim := dmm.NewSim(dmm.DefaultInputs())
	sim.Noise = *noise
	if *transcript != "" {
		f, err := os.Create(*transcript)
		if err != nil {
			fatalf("%v", err)
		}
		defer f.Close()
		sim.Log = f
	}
	fmt.Fprintf(os.Stderr, "dmmsim: TMP-610S on %s", slave.Name())
	if *link != "" {
		fmt.Fprintf(os.Stderr, " (%s)", *link)
	}
	fmt.Fprintln(os.Stderr, `; type "screen" or "resb" and Enter to press the meter's buttons`)

	go buttons(os.Stdin, sim)
	if err := sim.Serve(master); err != nil && err != io.EOF {
		fatalf("%v", err)
	}
}

func buttons(r io.Reader, sim *dmm.Sim) {
	multimeter := true
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		switch strings.TrimSpace(sc.Text()) {
		case "screen":
			multimeter = !multimeter
			sim.SetScreen(multimeter)
			if multimeter {
				fmt.Fprintln(os.Stderr, "dmmsim: back on the multimeter screen")
			} else {
				fmt.Fprintln(os.Stderr, "dmmsim: on the scope screen: only DEVICESN? is answered")
			}
		case "resb":
			sim.Press(dmm.RESOn, dmm.Auto)
			fmt.Fprintln(os.Stderr, "dmmsim: RES_ON selected from the front panel")
		case "":
		default:
			fmt.Fprintln(os.Stderr, `dmmsim: the buttons are "screen" and "resb"`)
		}
	}
}

func fatalf(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "dmmsim: "+format+"\n", a...)
	os.Exit(1)
}
