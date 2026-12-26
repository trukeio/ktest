package record

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/trukeio/logb"
)

// What Restate begins a segment with is what is held now, not what was when
// the last segment began, however lately that was.
func TestRestate(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var buf bytes.Buffer
	w, err := New(&buf, Config{Bus: "bench", NoBus: true, Live: true, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	st, err := w.NewStream(Schema("x", 8*9, []logb.Field{
		{Name: "state", BitOffset: 64, BitWidth: 8, Type: logb.TypeUint, Hold: true},
	}, nil))
	if err != nil {
		t.Fatal(err)
	}
	put := func(after time.Duration, v byte) {
		if err := w.Write(now.Add(after), st, func(rec []byte) { rec[8] = v }); err != nil {
			t.Fatal(err)
		}
	}
	put(2*time.Second, 1) // begins a segment
	put(2100*time.Millisecond, 7)
	if err := w.Restate(now.Add(2200 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := logb.NewReader(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	var last uint64
	held := 0
	r.OnHold = func(h *logb.Hold) {
		if h.Schema.Name == "x" && h.Has(1) {
			v, _ := h.Raw(1)
			last, _ = v.(uint64)
			held++
		}
	}
	for {
		if _, err := r.Next(); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if held == 0 || last != 7 {
		t.Fatalf("restated %d times, last %d; want 7", held, last)
	}
}
