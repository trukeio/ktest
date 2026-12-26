//go:build linux

package record

import (
	"encoding/binary"
	"fmt"
	"time"

	"github.com/trukeio/logb"
)

// A Batch is a stream whose records are laid out by the caller, many at a time,
// under a run: what an instrument captured by itself and hands over afterwards,
// with a time for each record rather than a uniform axis.
//
// It is not a Stream, whose records arrive one by one as they happen, and not a
// Waveform, whose axis is a step.
type Batch struct{ s *logb.Schema }

// NewBatch declares a stream made with Schema.
func (w *Writer) NewBatch(s *logb.Schema) (*Batch, error) {
	if len(s.Fields) == 0 || s.Fields[0].Name != "t" || s.Fields[0].BitWidth != axisBits || s.AxisField != 0 {
		return nil, fmt.Errorf("record: stream %q does not lead with the time axis; make it with Schema", s.Name)
	}
	if err := w.w.AddStream(s); err != nil {
		return nil, err
	}
	return &Batch{s}, nil
}

// PutTime writes a record's axis field: its time from the base its batch is
// written with.
func PutTime(rec []byte, d time.Duration) { binary.LittleEndian.PutUint64(rec, uint64(d)) }

// WriteBatch writes whole records under a run begun with BeginAcq. Their times
// count from base.
func (w *Writer) WriteBatch(base time.Time, b *Batch, runID uint32, records []byte) error {
	n := b.s.RecordBytes()
	if len(records)%n != 0 {
		return fmt.Errorf("record: stream %q: %d bytes is not a whole number of %d-byte records", b.s.Name, len(records), n)
	}
	count := len(records) / n
	if count == 0 {
		return nil
	}
	if err := w.w.WriteData(b.s, logb.TickVal(base.Sub(w.epoch).Nanoseconds()), runID, uint32(count), records); err != nil {
		return err
	}
	w.stats.Samples += int64(count)
	return nil
}
