package egress

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Filter selects events.
type Filter struct {
	Since      time.Time
	DeniedOnly bool
}

func (f Filter) match(e Event) bool {
	if !f.Since.IsZero() && e.Time.Before(f.Since) {
		return false
	}
	return !f.DeniedOnly || e.Decision == Denied
}

// Reader tails every event file in a directory. It keeps a byte offset per
// file and only consumes complete lines, so a line being written is picked
// up on the next poll, never half-read.
type Reader struct {
	dir     string
	filter  Filter
	offsets map[string]int64
	// Skipped counts lines that were not valid events.
	Skipped int
}

// NewReader reads events from dir.
func NewReader(dir string, f Filter) *Reader {
	return &Reader{dir: dir, filter: f, offsets: map[string]int64{}}
}

// Poll returns events appended since the last call, oldest first.
func (r *Reader) Poll() ([]Event, error) {
	ents, err := os.ReadDir(r.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Event
	for _, e := range ents {
		m := fileRE.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			continue
		}
		if !r.filter.Since.IsZero() {
			if d, err := time.Parse(dayLayout, m[2]); err == nil && d.Add(24*time.Hour).Before(r.filter.Since) {
				continue
			}
		}
		evs, err := r.readFile(e.Name())
		if err != nil {
			return out, err
		}
		out = append(out, evs...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out, nil
}

func (r *Reader) readFile(name string) ([]Event, error) {
	f, err := os.Open(filepath.Join(r.dir, name)) // #nosec G304 -- name matched the event-file pattern inside the log dir
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			delete(r.offsets, name)
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	off := r.offsets[name]
	if fi, err := f.Stat(); err == nil && fi.Size() < off {
		off = 0 // truncated or replaced
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, err
	}
	var out []Event
	buf := make([]byte, 0, 64<<10)
	chunk := make([]byte, 64<<10)
	for {
		n, err := f.Read(chunk)
		buf = append(buf, chunk[:n]...)
		for {
			i := bytes.IndexByte(buf, '\n')
			if i < 0 {
				break
			}
			line := buf[:i]
			buf = buf[i+1:]
			off += int64(i + 1)
			var e Event
			if len(line) > MaxLine || json.Unmarshal(line, &e) != nil || e.Time.IsZero() {
				r.Skipped++
				continue
			}
			if r.filter.match(e) {
				out = append(out, e)
			}
		}
		if len(buf) > MaxLine {
			// An over-long line with no newline: skip what we have.
			off += int64(len(buf))
			buf = buf[:0]
			r.Skipped++
		}
		if err == io.EOF || n == 0 {
			break
		}
		if err != nil {
			return out, err
		}
	}
	r.offsets[name] = off
	return out, nil
}

// PollInterval is how often Follow checks for new events.
const PollInterval = 250 * time.Millisecond

// Follow calls fn for every matching event, existing ones first, then new
// ones as they are written, until ctx is done.
func (r *Reader) Follow(ctx context.Context, fn func(Event) error) error {
	t := time.NewTicker(PollInterval)
	defer t.Stop()
	for {
		evs, err := r.Poll()
		for _, e := range evs {
			if ferr := fn(e); ferr != nil {
				return ferr
			}
		}
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}
