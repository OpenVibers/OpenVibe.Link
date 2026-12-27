package outputring

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func join(chunks []Chunk) string {
	var b strings.Builder
	for _, c := range chunks {
		b.Write(c.Data)
	}
	return b.String()
}

func TestOffsetsAndReattachDedup(t *testing.T) {
	r := New(0)
	start, next := r.Append("stdout", []byte("hello "))
	if start != 0 || next != 6 {
		t.Fatalf("first span = [%d,%d), want [0,6)", start, next)
	}
	start, next = r.Append("stderr", []byte("oops\n"))
	if start != 6 || next != 11 {
		t.Fatalf("second span = [%d,%d), want [6,11)", start, next)
	}
	chunks, cursor, base, truncated := r.Read(0, 0)
	if join(chunks) != "hello oops\n" || cursor != 11 || base != 0 || truncated {
		t.Fatalf("read0 = %q cursor=%d base=%d truncated=%v", join(chunks), cursor, base, truncated)
	}
	if chunks[1].Stream != "stderr" || chunks[1].StartByte != 6 {
		t.Fatalf("chunk[1] = %+v", chunks[1])
	}
	// Reconnect with the cursor: nothing already seen is served again.
	chunks, cursor, _, truncated = r.Read(cursor, 0)
	if len(chunks) != 0 || cursor != 11 || truncated {
		t.Fatalf("reattach = %d chunks cursor=%d truncated=%v", len(chunks), cursor, truncated)
	}
	r.Append("stdout", []byte("again"))
	chunks, cursor, _, _ = r.Read(11, 0)
	if join(chunks) != "again" || cursor != 16 {
		t.Fatalf("after append = %q cursor=%d", join(chunks), cursor)
	}
	// Empty append is a no-op at the current end.
	if s, n := r.Append("stdout", nil); s != 16 || n != 16 {
		t.Fatalf("empty append span = [%d,%d)", s, n)
	}
}

func TestPagingReconstructsStream(t *testing.T) {
	r := New(0)
	payload := bytes.Repeat([]byte("abcdefgh"), 100) // 800 bytes
	r.Append("stdout", payload[:300])
	r.Append("stdout", payload[300:])
	var got []byte
	for from := int64(0); ; {
		chunks, next, _, _ := r.Read(from, 64)
		for _, c := range chunks {
			got = append(got, c.Data...)
		}
		if next == from {
			break
		}
		from = next
		if from >= 800 {
			break
		}
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("paged read mismatch: got %d bytes", len(got))
	}
}

func TestEvictionFlagsTruncation(t *testing.T) {
	r := New(100)
	for i := 0; i < 5; i++ {
		r.Append("stdout", []byte(fmt.Sprintf("chunk-%d-%s", i, strings.Repeat("-", 31))))
	}
	_, _, base, truncated := r.Read(0, 0)
	if !truncated || base <= 0 {
		t.Fatalf("lagging reader: base=%d truncated=%v, want truncated past eviction", base, truncated)
	}
	chunks, _, base2, truncated2 := r.Read(base, 0)
	if truncated2 || base2 != base {
		t.Fatalf("reader at base truncated=%v base=%d", truncated2, base2)
	}
	text := join(chunks)
	if !strings.Contains(text, "chunk-4-") || strings.Contains(text, "chunk-0-") {
		t.Fatalf("retained = %q, want newest kept, oldest evicted", text)
	}
	if r.BaseByte() != base || r.NextByte() != int64(len(fmt.Sprintf("chunk-%d-%s", 0, strings.Repeat("-", 31))))*5 {
		t.Fatalf("span base=%d next=%d", r.BaseByte(), r.NextByte())
	}
}

func TestOversizedChunkRetainedWhole(t *testing.T) {
	r := New(16)
	r.Append("stdout", bytes.Repeat([]byte("x"), 100))
	chunks, cursor, base, truncated := r.Read(0, 0)
	if join(chunks) != strings.Repeat("x", 100) || cursor != 100 || base != 0 || truncated {
		t.Fatalf("oversized chunk: len=%d cursor=%d base=%d truncated=%v", len(join(chunks)), cursor, base, truncated)
	}
}

func TestWriterAndConcurrentUse(t *testing.T) {
	r := New(0)
	w := r.Writer("stdout")
	if _, err := w.Write([]byte("via writer")); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				r.Append("stderr", []byte(fmt.Sprintf("g%d-%02d;", g, i)))
				r.Read(0, 128)
			}
		}(g)
	}
	wg.Wait()
	chunks, cursor, _, _ := r.Read(0, 0)
	if cursor != r.NextByte() || !strings.Contains(join(chunks), "via writer") {
		t.Fatalf("cursor=%d next=%d", cursor, r.NextByte())
	}
}
