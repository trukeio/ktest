package main

import (
	"strings"
	"testing"
)

func TestCompareLa(t *testing.T) {
	good := func() (map[uint32]*laRun, []laAcq) {
		return map[uint32]*laRun{
				7: {n: 4, first: 1_000, last: 9_000},
				8: {n: 1, first: 20_000, last: 20_000},
				9: {n: 3, first: 40_000, last: 41_000}, // in flight at the end
			}, []laAcq{
				{t: 3_000, run: 7, event: 1, changes: 3, first: -2e-6, last: 7e-6},
				{t: 15_000, event: 2, end: 2},
				{t: 20_000, run: 8, event: 1, last: 5e-6},
			}
	}
	runs, acqs := good()
	if n, err := compareLa("la1", runs, acqs); n != 2 || err != nil {
		t.Errorf("a faithful recording: %d, %v", n, err)
	}
	for want, plant := range map[string]func(map[uint32]*laRun, []laAcq) []laAcq{
		"its account makes it":     func(r map[uint32]*laRun, a []laAcq) []laAcq { r[7].n--; return a },
		"no records":               func(r map[uint32]*laRun, a []laAcq) []laAcq { delete(r, 7); return a },
		"from where its account":   func(r map[uint32]*laRun, a []laAcq) []laAcq { r[7].first += 42; return a },
		"after its end":            func(r map[uint32]*laRun, a []laAcq) []laAcq { r[7].last += 5_000; return a },
		"records and no account":   func(r map[uint32]*laRun, a []laAcq) []laAcq { return a[1:] },
		"two accounts":             func(r map[uint32]*laRun, a []laAcq) []laAcq { return append(a, a[0]) },
		"says nothing was kept":    func(r map[uint32]*laRun, a []laAcq) []laAcq { a[1].run = 5; return a },
		"record 2 changes nothing": func(r map[uint32]*laRun, a []laAcq) []laAcq { r[7].fault = "record 2 changes nothing"; return a },
	} {
		runs, acqs := good()
		if _, err := compareLa("la1", runs, plant(runs, acqs)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("planted %q: %v", want, err)
		}
	}
}

func TestCompareDecoded(t *testing.T) {
	good := func() (map[string]map[uint32]*laRun, []laAcq) {
		return map[string]map[uint32]*laRun{
				"la1.d0.uart": {7: {n: 4, first: 1_000, last: 9_000}},
				"la1.d1.can":  {7: {n: 2, first: 2_000, last: 10_000}},
			}, []laAcq{
				{t: 3_000, run: 7, event: 1, decoded: 6, first: -2e-6, last: 7e-6},
				{t: 20_000, run: 8, event: 1, last: 5e-6},
			}
	}
	d, acqs := good()
	if n, err := compareDecoded("la1", d, acqs); n != 6 || err != nil {
		t.Errorf("a faithful recording: %d, %v", n, err)
	}
	for want, plant := range map[string]func(map[string]map[uint32]*laRun){
		"5 decoded items":     func(d map[string]map[uint32]*laRun) { d["la1.d0.uart"][7].n-- },
		"4 decoded items":     func(d map[string]map[uint32]*laRun) { delete(d, "la1.d1.can") },
		"outside the capture": func(d map[string]map[uint32]*laRun) { d["la1.d1.can"][7].last += 100 },
		"item 1 begins":       func(d map[string]map[uint32]*laRun) { d["la1.d0.uart"][7].fault = "item 1 begins before" },
	} {
		d, acqs := good()
		plant(d)
		if _, err := compareDecoded("la1", d, acqs); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("planted %q: %v", want, err)
		}
	}
}
