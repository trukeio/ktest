//go:build linux

// Command gensim is a simulated AD9834 signal generator on a pseudo terminal:
// the serial port that a Pico running firmware/ad9834 presents over USB. See
// package gen for what it models.
//
//	gensim -link ./ttyGEN [flags]
//
// -transcript logs every command and answer, the generator's own account of
// what it was told, written by nothing that writes Logb.
//
// Two faults are on stdin: a line "hang" makes the generator ignore commands
// until the next "hang"; "reset" is a power cycle, after which the output is
// off.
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

	"github.com/trukeio/ktest/gen"
	"github.com/trukeio/ktest/internal/tty"
)

func main() {
	link := flag.String("link", "", "make this a symlink to the pty, for a fixed path to give ktestd")
	transcript := flag.String("transcript", "", "log every command and answer to this file")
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

	sim := gen.NewSim()
	if *transcript != "" {
		f, err := os.Create(*transcript)
		if err != nil {
			fatalf("%v", err)
		}
		defer f.Close()
		sim.Log = f
	}
	fmt.Fprintf(os.Stderr, "gensim: AD9834 generator on %s", slave.Name())
	if *link != "" {
		fmt.Fprintf(os.Stderr, " (%s)", *link)
	}
	fmt.Fprintln(os.Stderr, `; type "hang" or "reset" and Enter for a fault`)

	go faults(os.Stdin, sim)
	if err := sim.Serve(master); err != nil && err != io.EOF {
		fatalf("%v", err)
	}
}

func faults(r io.Reader, sim *gen.Sim) {
	hung := false
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		switch strings.TrimSpace(sc.Text()) {
		case "hang":
			hung = !hung
			sim.Hang(hung)
			if hung {
				fmt.Fprintln(os.Stderr, "gensim: ignoring commands")
			} else {
				fmt.Fprintln(os.Stderr, "gensim: answering again")
			}
		case "reset":
			sim.Reset()
			fmt.Fprintln(os.Stderr, "gensim: power cycled: 1 kHz sine, output off")
		case "":
		default:
			fmt.Fprintln(os.Stderr, `gensim: the faults are "hang" and "reset"`)
		}
	}
}

func fatalf(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "gensim: "+format+"\n", a...)
	os.Exit(1)
}
