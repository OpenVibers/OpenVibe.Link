// Package outputring is the Link side of the reattachable session output contract (plan item 125;
// Run side: OpenVibe.Run server/sessions/store.js appendOutput/readOutput).
//
// One process's output is one byte stream. Producers Append at monotonic byte offsets; a consumer
// reattaches with the offset it last saw and receives exactly the bytes after it — reconnect dedup by
// construction: no duplicates after a reconnect, no silent gaps. Retention is bounded: when the cap is
// exceeded the oldest whole chunks are evicted, base advances, and a reader behind the base is told
// (truncated) instead of silently skipping bytes. Offsets, eviction and the truncated flag mean the
// same thing on both sides of the bridge.
package outputring

import (
	"io"
	"sync"
)

// DefaultCapBytes is the retained window when no cap is configured: 1 MiB, Run's default.
const DefaultCapBytes = 1 << 20

// Chunk is one retained slice of the stream. Data is a copy; mutating it cannot corrupt the ring.
type Chunk struct {
	Stream    string
	StartByte int64
	Data      []byte
}

// Ring is a bounded, offset-addressed byte stream. Safe for concurrent use.
type Ring struct {
	mu       sync.Mutex
	capBytes int64
	chunks   []Chunk
	base     int64 // start byte of the oldest retained chunk (0 when nothing was ever evicted)
	next     int64 // offset the next Append will assign
	retained int64
}

// New creates a Ring retaining at most capBytes (DefaultCapBytes when capBytes <= 0).
func New(capBytes int64) *Ring {
	if capBytes <= 0 {
		capBytes = DefaultCapBytes
	}
	return &Ring{capBytes: capBytes}
}

// Append adds one chunk at the next offset and returns its [start, next) span. Empty data is a no-op
// reporting the current span end. Eviction drops oldest whole chunks until the window fits the cap;
// the just-appended chunk is never evicted, however large.
func (r *Ring) Append(stream string, data []byte) (start, next int64) {
	if len(data) == 0 {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.next, r.next
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	start = r.next
	cp := make([]byte, len(data))
	copy(cp, data)
	r.chunks = append(r.chunks, Chunk{Stream: stream, StartByte: start, Data: cp})
	r.next += int64(len(cp))
	r.retained += int64(len(cp))
	for r.retained > r.capBytes && len(r.chunks) > 1 {
		old := r.chunks[0]
		r.chunks = r.chunks[1:]
		r.retained -= int64(len(old.Data))
		r.base = r.chunks[0].StartByte
	}
	return start, r.next
}

// Read returns the retained bytes from fromByte onward, up to limitBytes (all retained when limitBytes
// <= 0), as chunks whose StartByte is the offset of their first byte. nextByte is the offset to pass
// next time — exactly the byte after the last returned. truncated reports that fromByte was behind the
// retained base: those bytes were evicted and are gone; baseByte says where the retained stream starts.
func (r *Ring) Read(fromByte int64, limitBytes int) (chunks []Chunk, nextByte, baseByte int64, truncated bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	baseByte = r.base
	if fromByte < 0 {
		fromByte = 0
	}
	truncated = fromByte < r.base
	eff := fromByte
	if eff < r.base {
		eff = r.base
	}
	nextByte = eff
	remaining := int64(limitBytes)
	for _, c := range r.chunks {
		end := c.StartByte + int64(len(c.Data))
		if end <= eff {
			continue
		}
		if limitBytes > 0 && remaining <= 0 {
			break
		}
		skip := eff - c.StartByte
		if skip < 0 {
			skip = 0
		}
		slice := c.Data[skip:]
		if limitBytes > 0 && int64(len(slice)) > remaining {
			slice = slice[:remaining]
		}
		cp := make([]byte, len(slice))
		copy(cp, slice)
		chunks = append(chunks, Chunk{Stream: c.Stream, StartByte: c.StartByte + skip, Data: cp})
		nextByte = c.StartByte + skip + int64(len(slice))
		remaining -= int64(len(slice))
	}
	return chunks, nextByte, baseByte, truncated
}

// BaseByte is the oldest retained offset (where a reader at 0 would be truncated).
func (r *Ring) BaseByte() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.base
}

// NextByte is the offset the next Append will assign (the stream's current end).
func (r *Ring) NextByte() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.next
}

// Writer returns a writer whose Writes Append as chunks of the given stream — the shape a process
// bridge copies a child's stdout/stderr into, e.g. io.Copy(ring.Writer("stdout"), stdoutPipe).
func (r *Ring) Writer(stream string) io.Writer {
	return &streamWriter{ring: r, stream: stream}
}

type streamWriter struct {
	ring   *Ring
	stream string
}

func (w *streamWriter) Write(p []byte) (int, error) {
	w.ring.Append(w.stream, p)
	return len(p), nil
}
