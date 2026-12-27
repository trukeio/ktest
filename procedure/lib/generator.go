package lib

import (
	"fmt"
	"strings"

	"github.com/trukeio/ktest/procedure"
)

// waves are the waveforms by name, as gen1.out.wave.set numbers them.
var waves = map[string]float64{"sine": 1, "triangle": 2}

// oneOf is a text that is one of a few words, or left out, which reads as "".
func oneOf(name string, words ...string) procedure.Param {
	return procedure.Opt(procedure.Checked(procedure.Text(name), func(s string) error {
		if s == "" {
			return nil
		}
		for _, w := range words {
			if strings.EqualFold(s, w) {
				return nil
			}
		}
		return fmt.Errorf("%q is not one of %s", s, strings.Join(words, ", "))
	}), "${None}")
}

// addGenerator adds the signal generator's keywords. They are not Stress Apply
// and Stress Remove, whose level is a voltage: a generator's is a frequency,
// and its amplitude cannot be set.
func addGenerator(l *procedure.Library, r Rack) {
	target := procedure.Checked(procedure.Text("target"), r.Generator)

	l.Add(&procedure.Keyword{
		Name: "Generator Apply",
		Doc: "Sets a signal generator's frequency, and its waveform, phase in degrees and square output where they are " +
			"given, then switches its output on. Generator Apply    gen1    1kHz    wave=sine    phase=90    square=on. " +
			"What is left out stays as the generator holds it. It has no square output with a triangle. The instrument " +
			"is leased and armed by the run.",
		Params: []procedure.Param{target, procedure.Quantity("frequency", "Hz"),
			oneOf("wave", "sine", "triangle"),
			procedure.Opt(procedure.Quantity("phase", ""), "${None}"),
			oneOf("square", "on", "off")},
		CheckArgs: func(a map[string]procedure.Static) error {
			w, s := a["wave"], a["square"]
			if w.Known && s.Known && strings.EqualFold(w.Val.Str, "triangle") && strings.EqualFold(s.Val.Str, "on") {
				return fmt.Errorf("a generator has no square output with a triangle")
			}
			return nil
		},
		Run: func(c *procedure.Ctx, a procedure.Args) (procedure.Value, error) {
			t := a["target"].Str + ".out."
			type write struct {
				what  string
				value float64
			}
			writes := []write{{"freq", a["frequency"].Num}}
			if p := a["phase"]; p.Kind == procedure.VNumber {
				writes = append(writes, write{"phase", p.Num})
			}
			// The square output goes off before a triangle is chosen, and on
			// after the triangle is gone: the generator refuses the two together.
			square := strings.ToLower(a["square"].Str)
			if square == "off" {
				writes = append(writes, write{"square", 0})
			}
			if w, ok := waves[strings.ToLower(a["wave"].Str)]; ok {
				writes = append(writes, write{"wave", w})
			}
			if square == "on" {
				writes = append(writes, write{"square", 1})
			}
			for _, w := range append(writes, write{"on", 1}) {
				if err := r.Set(c, t+w.what+".set", w.value); err != nil {
					return procedure.Value{}, err
				}
			}
			return procedure.Value{}, nil
		},
	})

	l.Add(&procedure.Keyword{
		Name:   "Generator Off",
		Doc:    "Switches a signal generator's output off, its square output with it. Generator Off    gen1.",
		Params: []procedure.Param{target},
		Run: func(c *procedure.Ctx, a procedure.Args) (procedure.Value, error) {
			return procedure.Value{}, r.Set(c, a["target"].Str+".out.on.set", 0)
		},
	})
}
