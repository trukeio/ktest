package gen

import "testing"

// The answers are firmware/ad9834/main.py's own, to the same commands in the
// same order.
func TestSimAnswersAsFirmware(t *testing.T) {
	s := NewSim()
	for _, c := range [][2]string{
		{"*IDN?", "OK ktest,AD9834,75000000,2"},
		{"STATE?", "OK FREQ 999.961048 PHASE 0.000000 WAVE SINE OUT OFF"},
		{"FREQ 1000", "OK 999.961048"},
		{"OUT ON", "OK ON"},
		{"FREQ 37500000", "OK 37500000.000000"},
		{"FREQ 12345678.9", "OK 12345678.918064"},
		{"FREQ 10", "OK 10.058284"},
		{"FREQ 10000", "OK 9999.889880"},
		{"FREQ 100000", "OK 100000.016391"},
		{"FREQ 1000000", "OK 999999.884516"},
		{"wave tri", "OK TRI"},
		{"PHASE 90", "OK 90.000000"},
		{"STATE?", "OK FREQ 999999.884516 PHASE 90.000000 WAVE TRI OUT ON"},
		{"PHASE 359.99", "OK 0.000000"},
		{"PHASE 360", "ERR phase out of range"},
		{"FREQ 0", "ERR frequency out of range"},
		{"FREQ 0.2", "OK 0.279397"},
		{"FREQ 37500000.1", "ERR frequency out of range"},
		{"FREQ 99999999999999999999", "ERR frequency out of range"},
		{"FREQ -5", "ERR bad number"},
		{"FREQ 1e3", "ERR bad number"},
		{"FREQ .", "ERR bad number"},
		{"FREQ", "ERR one argument expected"},
		{"WAVE SQ", "ERR SINE or TRI expected"},
		{"BOO", "ERR unknown command"},
		{"HOLD 2.5", "OK 2.500000"},
		{"HOLD 3600.1", "ERR hold out of range"},
		{"HOLD 0", "OK 0.000000"},
		{"OUT OFF", "OK OFF"},
	} {
		if got := s.answerLocked(c[0], false); got != c[1] {
			t.Errorf("%s: %q, want %q", c[0], got, c[1])
		}
	}
}

func TestParseState(t *testing.T) {
	st, err := ParseState("FREQ 999.961048 PHASE 90.000000 WAVE TRI OUT ON")
	if err != nil || st != (State{999.961048, 90, Triangle, true}) {
		t.Errorf("%+v %v", st, err)
	}
	for _, s := range []string{"", "999.961048", "FREQ x PHASE 0 WAVE SINE OUT ON",
		"FREQ 1 PHASE 0 WAVE SQ OUT ON", "FREQ 1 PHASE 0 WAVE SINE OUT MAYBE"} {
		if st, err := ParseState(s); err == nil {
			t.Errorf("%q read as %+v", s, st)
		}
	}
}
