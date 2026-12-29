// Package traffic keeps the byte-level history of a session.
package traffic

import (
	"encoding/csv"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/K0I05/OpenLogic/internal/modbus"
)

// Entry is one frame or event on the wire.
type Entry struct {
	Seq      int64       `json:"seq"`
	Time     time.Time   `json:"time"`
	Dir      string      `json:"dir"` // tx, rx or note
	Hex      string      `json:"hex"`
	Note     string      `json:"note"`
	Bad      bool        `json:"bad"`
	Response bool        `json:"response"`
	Mode     modbus.Mode `json:"mode"`
	Raw      []byte      `json:"-"`
	Wide     bool        `json:"-"`
}

// Log is a bounded, concurrency-safe history.
type Log struct {
	mu      sync.Mutex
	entries []Entry
	seq     int64
	max     int
	sink    func(Entry)
}

// New returns a log that keeps max entries and passes each one to sink.
func New(max int, sink func(Entry)) *Log { return &Log{max: max, sink: sink} }

// Add records e and stamps its sequence number and time.
func (l *Log) Add(e Entry) {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	e.Raw = append([]byte(nil), e.Raw...)
	e.Hex = modbus.HexString(e.Raw)
	l.mu.Lock()
	l.seq++
	e.Seq = l.seq
	l.entries = append(l.entries, e)
	if len(l.entries) > l.max+l.max/4 {
		l.entries = append([]Entry(nil), l.entries[len(l.entries)-l.max:]...)
	}
	l.mu.Unlock()
	if l.sink != nil {
		l.sink(e)
	}
}

// Last returns up to n of the newest entries, oldest first.
func (l *Log) Last(n int) []Entry {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n > len(l.entries) {
		n = len(l.entries)
	}
	return append([]Entry{}, l.entries[len(l.entries)-n:]...)
}

// Get finds an entry by sequence number.
func (l *Log) Get(seq int64) (Entry, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.entries) == 0 {
		return Entry{}, false
	}
	i := seq - l.entries[0].Seq
	if i < 0 || i >= int64(len(l.entries)) {
		return Entry{}, false
	}
	return l.entries[i], true
}

// Clear removes all entries. Sequence numbers keep increasing.
func (l *Log) Clear() {
	l.mu.Lock()
	l.entries = nil
	l.mu.Unlock()
}

// WriteCSV exports the history.
func (l *Log) WriteCSV(w io.Writer) error {
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"time", "direction", "framing", "bytes", "note"})
	for _, e := range l.Last(1 << 30) {
		dir := map[string]string{"tx": "sent", "rx": "received", "note": "event"}[e.Dir]
		if err := cw.Write([]string{e.Time.Format("2006-01-02 15:04:05.000"), dir, string(e.Mode), e.Hex, e.Note}); err != nil {
			return fmt.Errorf("export traffic: %w", err)
		}
	}
	cw.Flush()
	return cw.Error()
}
