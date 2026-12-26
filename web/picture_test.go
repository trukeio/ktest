//go:build linux

package web

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/trukeio/logb"

	"github.com/trukeio/ktest/record"
)

// The logic widget's reading of a capture: the times against the trigger, to
// the nanosecond ten days into a recording, and what it draws from them.
func TestLogicPicture(t *testing.T) {
	node := needNode(t)
	now := time.Unix(1_700_000_000, 0)
	var buf bytes.Buffer
	w, err := record.New(&buf, record.Config{Bus: "bench", NoBus: true, Live: true, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	b, err := w.NewBatch(record.Schema("la1.view", 8*12, []logb.Field{
		{Name: "bits", BitOffset: 64, BitWidth: 16, Type: logb.TypeUint},
		{Name: "busy", BitOffset: 80, BitWidth: 16, Type: logb.TypeUint},
	}, map[string]string{"kind": "logic-view", "of": "la1", "channels": "16"}))
	if err != nil {
		t.Fatal(err)
	}
	ns := []int64{0, 2_000_000, 2_000_042, 2_000_083}
	bits, busy := []uint16{1, 0x8001, 0, 3}, []uint16{0, 4, 0, 0}
	var recs []byte
	for i := range ns {
		recs = binary.LittleEndian.AppendUint64(recs, uint64(ns[i]))
		recs = binary.LittleEndian.AppendUint16(recs, bits[i])
		recs = binary.LittleEndian.AppendUint16(recs, busy[i])
	}
	trigger := now.Add(240 * time.Hour)
	if err := w.BeginAcq(trigger, &record.Acq{RunID: 1<<31 | 5, Params: map[string]string{
		"first": "-0.002", "last": "0.1", "triggered": "true"}}); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteBatch(trigger.Add(-2*time.Millisecond), b, 1<<31|5, recs); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "view.logb")
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, "--experimental-strip-types", "--no-warnings", "test/picture.ts", path)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var got struct {
		Of         string
		Run        uint32
		T          []float64
		Bits, Busy []uint16
		Last, At   float64
		Triggered  bool
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%q: %v", out, err)
	}
	if got.Of != "la1" || got.Run != 1<<31|5 || !got.Triggered || got.Last != 0.1 || math.Abs(got.At-864000) > 1e-6 ||
		!slices.Equal(got.Bits, bits) || !slices.Equal(got.Busy, busy) || len(got.T) != len(ns) {
		t.Fatalf("decoded %+v", got)
	}
	for i, x := range got.T {
		if want := -0.002 + float64(ns[i])*1e-9; math.Abs(x-want) > 1e-12 {
			t.Errorf("record %d is at %v, want %v", i, x, want)
		}
	}
}
