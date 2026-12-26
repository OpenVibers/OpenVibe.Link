package safety

import (
	"container/list"
	"sync"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

// Entry is one command id's result, pending until Complete.
type Entry struct {
	id     string
	done   chan struct{}
	result protocol.Message
	at     time.Time
	until  time.Time // the command's own time limit: kept at least until then (zero: no limit given)
	elem   *list.Element
}

// Done is closed when the result is known.
func (e *Entry) Done() <-chan struct{} { return e.done }

// Result is the first result (an Ack or a Nack). Valid after Done.
func (e *Entry) Result() protocol.Message { return e.result }

// Seen is what Begin knows of an id.
type Seen int

const (
	// New: never seen; the caller executes the command and later calls Complete.
	New Seen = iota
	// Repeat: seen and remembered; the caller waits on e.Done() and answers with e.Result().
	Repeat
	// Forgotten: handled before, and its answer is no longer kept. Whether it ran is unknown to the caller, so it is
	// answered as such and never executed again.
	Forgotten
	// Full: every remembered command is still running or inside its time limit, so none can be forgotten to make
	// room. The caller refuses the new id rather than forget one that could still be repeated.
	Full
)

// Dedup remembers command ids so a repeated id is answered with the first result and never executed twice. It lives
// for the whole process, across reconnects, so a server that re-sends after a reconnect gets the old answer. An id is
// kept while its command runs and until its own time limit (Hold) has passed, whatever the capacity and TTL say; once
// forgotten its id stays in a longer, answer-less list, so a late repeat is reported as unknown and not run again.
type Dedup struct {
	mu    sync.Mutex
	max   int
	ttl   time.Duration
	items map[string]*Entry
	order *list.List // oldest first
	gone  map[string]struct{}
	goneQ []string // forgotten ids, oldest first, at most goneMax
	now   func() time.Time
}

// ForgottenPerAnswer is how many more forgotten ids than answers are kept (ids only: at most 256 bytes each).
const ForgottenPerAnswer = 4

func NewDedup(max int, ttl time.Duration) *Dedup {
	return &Dedup{max: max, ttl: ttl, items: map[string]*Entry{}, order: list.New(), gone: map[string]struct{}{}, now: time.Now}
}

// Begin registers id when it is New. For Repeat e is the first command's entry; for Forgotten and Full e is nil and
// nothing is registered.
func (d *Dedup) Begin(id string) (e *Entry, seen Seen) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	// Capacity and TTL only retire completed requests whose own time limit has passed. Pending work, and a command a
	// repeat of which would still be inside its deadline, keep their identity even when a peer floods the cache.
	for f := d.order.Front(); f != nil; {
		next := f.Next()
		old := f.Value.(*Entry)
		select {
		case <-old.done:
			if (len(d.items) >= d.max || now.Sub(old.at) >= d.ttl) && !now.Before(old.until) {
				d.order.Remove(f)
				delete(d.items, old.id)
				d.forget(old.id)
			}
		default:
		}
		f = next
	}
	if e, ok := d.items[id]; ok {
		return e, Repeat
	}
	if _, ok := d.gone[id]; ok {
		return nil, Forgotten
	}
	if len(d.items) >= d.max {
		return nil, Full
	}
	e = &Entry{id: id, done: make(chan struct{}), at: now}
	e.elem = d.order.PushBack(e)
	d.items[id] = e
	return e, New
}

// forget moves id to the forgotten list, dropping the oldest forgotten id past goneMax. Call with d.mu held.
func (d *Dedup) forget(id string) {
	if _, ok := d.gone[id]; ok {
		return
	}
	if len(d.goneQ) >= d.max*ForgottenPerAnswer {
		delete(d.gone, d.goneQ[0])
		d.goneQ = d.goneQ[1:]
	}
	d.gone[id] = struct{}{}
	d.goneQ = append(d.goneQ, id)
}

// Hold keeps e at least until until: the instant the command's own time limit passes, on this machine's clock. A
// later Hold never shortens an earlier one.
func (d *Dedup) Hold(e *Entry, until time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if until.After(e.until) {
		e.until = until
	}
}

// Complete records the first result. Later calls are ignored.
func (d *Dedup) Complete(e *Entry, result protocol.Message) {
	d.mu.Lock()
	defer d.mu.Unlock()
	select {
	case <-e.done:
		return
	default:
	}
	e.result = result
	close(e.done)
}
