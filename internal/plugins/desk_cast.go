package plugins

import (
	"encoding/json"

	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
)

// DeskCast is a local receipt for the current capture on one plugin process.
// The computer driver has one cast (which can be any desk) and sends its ACKs
// and End lines in order. Go waiters and the event pump need not run in order.
type DeskCast struct {
	plugin *Plugin
	queue  chan line
	sid    string // only an exact echo authorizes a targeted stop
}

func (c *DeskCast) Current() bool {
	if c == nil {
		return false
	}
	p := c.plugin
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.queue == c.queue && p.deskCast == c
}

type deskStartReply struct {
	sid   string
	queue chan line
	ended bool
	late  bool
	cast  *DeskCast
}

func (p *Plugin) deskStartAckLocked(id string, ok bool, data json.RawMessage) *DeskCast {
	req := p.deskStarts[id]
	if req == nil {
		return nil
	}
	delete(p.deskStarts, id)
	if !ok || req.ended || p.queue != req.queue {
		return nil
	}
	var ack struct {
		SID     string `json:"sid"`
		Capture struct {
			Kind string `json:"kind"`
		} `json:"capture"`
	}
	if json.Unmarshal(data, &ack) != nil || ack.Capture.Kind == "" {
		return nil
	}
	cast := &DeskCast{plugin: p, queue: req.queue}
	if ack.SID == req.sid {
		cast.sid = req.sid
	}
	req.cast, p.deskCast = cast, cast
	if req.late {
		p.stopLateDeskCastLocked(id, cast)
		return nil
	}
	return cast
}

func (p *Plugin) observeDeskEnd(sid string) {
	if sid == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, req := range p.deskStarts {
		if req.sid == sid {
			req.ended = true
		}
	}
	if p.deskCast != nil && p.deskCast.sid == sid {
		p.deskCast = nil
	}
}

func (p *Plugin) abandonDeskStart(id string, req *deskStartReply) {
	p.mu.Lock()
	defer p.mu.Unlock()
	req.late = true
	if req.cast != nil {
		p.stopLateDeskCastLocked(id, req.cast)
	}
}

// A timeout must not send the broad plugin stop, which would tear down an
// unrelated desk. A late ACK can stop only its exact, still-bound SID. Legacy
// capture ACKs with no matching SID are never stopped speculatively.
func (p *Plugin) stopLateDeskCastLocked(id string, cast *DeskCast) {
	if p.queue != cast.queue || p.deskCast != cast {
		return
	}
	p.deskCast = nil
	if cast.sid == "" {
		return
	}
	msg, _ := json.Marshal(map[string]any{
		"op": "command", "id": id + ":late-cast-stop", "kind": protocol.KindDeskStream, "deadline_ms": 10000,
		"value": map[string]any{"action": "stop", "sid": cast.sid},
	})
	select {
	case p.queue <- line{b: append(msg, '\n')}:
	default:
		p.log.Warn("could not queue stop for expired desk cast")
	}
}
