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
	nb, err := w.NewBatch(record.Schema("la1.notes", 8*32, []logb.Field{
		{Name: "length", BitOffset: 64, BitWidth: 64, Type: logb.TypeUint},
		{Name: "input", BitOffset: 128, BitWidth: 8, Type: logb.TypeUint},
		{Name: "fault", BitOffset: 136, BitWidth: 1, Type: logb.TypeBool},
		{Name: "unsure", BitOffset: 137, BitWidth: 1, Type: logb.TypeBool},
		{Name: "text", BitOffset: 144, BitWidth: 112, Type: logb.TypeString},
	}, map[string]string{"kind": "logic-notes", "of": "la1"}))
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
	// Notes come in as many batches as they like, before the picture.
	for i := range 2 {
		note := make([]byte, 32)
		binary.LittleEndian.PutUint64(note, uint64(1000*(i+1)))
		binary.LittleEndian.PutUint64(note[8:], 500)
		note[16], note[17] = 3, byte(i)
		copy(note[18:], "h 68")
		if err := w.WriteBatch(trigger.Add(-2*time.Millisecond), nb, 1<<31|5, note); err != nil {
			t.Fatal(err)
		}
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
		Notes      []struct {
			From, To      float64
			Text          string
			Fault, Unsure bool
		}
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%q: %v", out, err)
	}
	if got.Of != "la1" || got.Run != 1<<31|5 || !got.Triggered || got.Last != 0.1 || math.Abs(got.At-864000) > 1e-6 ||
		!slices.Equal(got.Bits, bits) || !slices.Equal(got.Busy, busy) || len(got.T) != len(ns) {
		t.Fatalf("decoded %+v", got)
	}
	if len(got.Notes) != 2 {
		t.Fatalf("%d notes, want 2", len(got.Notes))
	}
	for i, n := range got.Notes {
		from := -0.002 + float64(i+1)*1e-6
		if n.Text != "h 68" || n.Fault != (i == 1) || n.Unsure || math.Abs(n.From-from) > 1e-12 || math.Abs(n.To-from-0.5e-6) > 1e-12 {
			t.Errorf("note %d: %+v", i, n)
		}
	}
	for i, x := range got.T {
		if want := -0.002 + float64(ns[i])*1e-9; math.Abs(x-want) > 1e-12 {
			t.Errorf("record %d is at %v, want %v", i, x, want)
		}
	}
}
