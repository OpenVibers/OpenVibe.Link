package agent

// fs send (plan 129): an agent hands one file on this computer to another of the owner's own machines through Link
// Send. The file is read through the computer plugin's own send op, so its folders apply and it acts (bot.command@1
// 1.3.0): refused at observe, approved one by one at ask, naming the file's bytes and the machine. The receiving
// machine must be on this account's own machine list, which is read again right before sealing, and the item is
// sealed for that machine's key, as the window's Send does. Off unless file_send is set in the local config.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"mime"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/lockeropen"
	"github.com/OpenVibers/OpenVibe.Link/internal/mono"
	"github.com/OpenVibers/OpenVibe.Link/internal/plugins"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
	"github.com/OpenVibers/OpenVibe.Link/internal/safety"
	"github.com/OpenVibers/OpenVibe.Link/internal/send"
)

// FileSendRelay is the part of Link Send that fs send uses: this account's machines and one sealed item to one of them.
type FileSendRelay interface {
	Targets(ctx context.Context) ([]send.Machine, error)
	SendItem(ctx context.Context, target, envelope string) (string, error)
}

// fsOp is an fs command's op ("" when the value has none).
func fsOp(value json.RawMessage) string {
	var v struct {
		Op string `json:"op"`
	}
	_ = json.Unmarshal(value, &v)
	return v.Op
}

func (n *Agent) fileSendRelay() FileSendRelay {
	if n.opt.FileSendRelay != nil {
		return n.opt.FileSendRelay
	}
	if n.accessClient == nil || n.opt.Creds == nil || !n.opt.Creds.NetworkPaired() {
		return nil
	}
	return &send.Client{BaseURL: n.opt.Creds.Network, Tokens: n.accessClient.Tokens, Agent: "openvibe-link/" + n.opt.Version, Self: n.opt.Creds.Principal}
}

type fileSendFault struct{ code, msg string }

// ownMachine finds to (a machine id, or the one machine with that name) on this account's own list. A list that could
// not be read refuses: it never counts as "no machines" or as "allowed".
func (n *Agent) ownMachine(ctx context.Context, relay FileSendRelay, to string) (send.Machine, *fileSendFault) {
	machines, err := relay.Targets(ctx)
	if err != nil {
		return send.Machine{}, &fileSendFault{protocol.FaultNotConnected, "your machines could not be listed, so nothing was sent"}
	}
	to = strings.TrimSpace(to)
	var found []send.Machine
	for _, m := range machines {
		if m.ID == to {
			found = []send.Machine{m}
			break
		}
		if name := strings.TrimSpace(m.Name); name != "" && strings.EqualFold(name, to) {
			found = append(found, m)
		}
	}
	switch {
	case len(found) == 0:
		return send.Machine{}, &fileSendFault{protocol.FaultNotAllowed, to + " is not one of your machines"}
	case len(found) > 1:
		return send.Machine{}, &fileSendFault{protocol.FaultBadValue, "more than one of your machines is named " + to + "; use its id"}
	}
	m := found[0]
	if n.opt.Creds != nil && m.ID == n.opt.Creds.Principal {
		return send.Machine{}, &fileSendFault{protocol.FaultBadValue, "that is this machine"}
	}
	if m.PublicKey.Kty != "EC" || m.PublicKey.Crv != "P-256" || m.PublicKey.X == "" || m.PublicKey.Y == "" {
		return send.Machine{}, &fileSendFault{protocol.FaultNotReady, m.Name + " has not set up Link Send yet"}
	}
	return m, nil
}

// fileSend runs one {"op": "send", "path", "to"}. It answers {item, to, name, bytes} once the receiving machine or the
// relay holds the sealed item. Everything after the first checks runs on its own goroutine: listing machines and
// uploading are network calls.
func (n *Agent) fileSend(c protocol.Command, entry *safety.Entry, p *plugins.Plugin, window int, nack func(code, msg string)) {
	var v struct {
		Op   string `json:"op"`
		Path string `json:"path"`
		To   string `json:"to"`
	}
	dec := json.NewDecoder(bytes.NewReader(c.Value))
	dec.DisallowUnknownFields()
	if dec.Decode(&v) != nil || strings.TrimSpace(v.Path) == "" || strings.TrimSpace(v.To) == "" {
		nack(protocol.FaultBadValue, "send takes a path and the machine to send it to, and nothing else")
		return
	}
	if !n.opt.Config.FileSend {
		nack(protocol.FaultNotAllowed, "sending files to your other machines is off on this computer (file_send in Link's config)")
		return
	}
	if c.Operator != nil && c.Operator.Role == "machine" {
		nack(protocol.FaultNotAllowed, "a machine using a grant cannot send this computer's files on")
		return
	}
	relay := n.fileSendRelay()
	if relay == nil {
		nack(protocol.FaultUnsupported, "this machine is not paired for Link Send")
		return
	}
	deadline := time.Now().Add(time.Duration(window) * time.Millisecond)
	received := mono.Now()
	go func() {
		ctx, cancel := context.WithDeadline(n.ctx, deadline)
		defer cancel()
		fail := func(f *fileSendFault) { nack(f.code, f.msg) }
		first, f := n.ownMachine(ctx, relay, v.To)
		if f != nil {
			fail(f)
			return
		}
		left := int(time.Until(deadline) / time.Millisecond)
		if left < 1 {
			fail(&fileSendFault{protocol.FaultExpired, "the deadline passed before the file was read; nothing was sent"})
			return
		}
		// The plugin's own send op (bot.command@1 1.3.0: fs send acts): refused at observe, approved one by one at ask
		// with the file's size and sha256 and the machine it goes to, and it answers with exactly those bytes.
		read, _ := json.Marshal(map[string]string{"op": "send", "path": v.Path, "to": orName(first.Name, first.ID)})
		r := p.BeginAs(n.ctx, c.ID, protocol.KindFS, read, left, c.Operator)()
		n.mu.Lock()
		delete(n.approvals, c.ID)
		n.mu.Unlock()
		if !r.OK {
			fail(&fileSendFault{r.FaultCode, r.Message})
			return
		}
		var file struct {
			Path      string `json:"path"`
			Size      int64  `json:"size"`
			Truncated bool   `json:"truncated"`
			Content   string `json:"content_b64"`
		}
		data, err := []byte(nil), json.Unmarshal(r.Data, &file)
		if err == nil {
			data, err = base64.StdEncoding.DecodeString(file.Content)
		}
		if err != nil || file.Path == "" {
			fail(&fileSendFault{protocol.FaultBadValue, "the file could not be read; nothing was sent"})
			return
		}
		if file.Truncated || int64(len(data)) != file.Size {
			fail(&fileSendFault{protocol.FaultBadValue, "the file is larger than one read on this computer allows (max_read_bytes); nothing was sent"})
			return
		}
		// A stop latched from here on ends the upload at once (onLatch), so a relay that would finish the item a moment
		// after the stop never gets the rest. It is watched before the check below, so no stop falls between the two.
		stop := n.watchFileSend(ctx)
		defer n.unwatchFileSend(stop)
		// Everything may have changed while the read waited: a stop, the files switch, the machine taken off the
		// account or its key replaced. Check again right before sealing and sending.
		if code, msg := n.actingStopped(); code != "" {
			fail(&fileSendFault{code, msg})
			return
		}
		if n.capabilityOff(protocol.KindFS) {
			fail(&fileSendFault{protocol.FaultNotAllowed, "turned off in Link: files is off on this computer"})
			return
		}
		if ctx.Err() != nil {
			fail(&fileSendFault{protocol.FaultExpired, "the deadline passed before the file was sent; nothing was sent"})
			return
		}
		// The machine the owner approved, by its id: a name that now belongs to another machine never redirects it.
		target, f := n.ownMachine(ctx, relay, first.ID)
		if f != nil {
			fail(f)
			return
		}
		name := filepath.Base(file.Path)
		kind := mime.TypeByExtension(filepath.Ext(name))
		if kind == "" {
			kind = "application/octet-stream"
		}
		sealed, err := lockeropen.Seal(send.Pack(name, kind, data), lockeropen.Subject{Type: "link", ID: target.ID},
			lockeropen.JWK{Kty: target.PublicKey.Kty, Crv: target.PublicKey.Crv, X: target.PublicKey.X, Y: target.PublicKey.Y}, lockeropen.SealOptions{})
		if err != nil {
			fail(&fileSendFault{protocol.FaultBadValue, "the file could not be sealed for " + target.Name + ": " + err.Error()})
			return
		}
		// A stop latched during the upload ends it: the relay keeps unfinished parts only, never an item. One latched
		// while the file was sealed ends it before the first part.
		if f := stop.fault(); f != nil {
			fail(f)
			return
		}
		item, err := relay.SendItem(stop.ctx, target.ID, base64.StdEncoding.EncodeToString(sealed))
		if f := stop.fault(); f != nil && err != nil {
			fail(f)
			return
		}
		if err != nil {
			fail(&fileSendFault{protocol.FaultNotConnected, "the file was not sent: " + err.Error()})
			return
		}
		n.addActivity("An agent sent " + name + " to " + orName(target.Name, target.ID))
		answer, _ := json.Marshal(map[string]any{"item": item, "to": target.ID, "name": name, "bytes": len(data)})
		msg := protocol.AckData{ID: c.ID, LatencyMS: mono.Since(received).Milliseconds(), Data: answer}
		n.dedup.Complete(entry, msg)
		n.send(msg)
	}()
}

func orName(name, id string) string {
	if strings.TrimSpace(name) == "" {
		return id
	}
	return name
}

// fileSendStop is one fs send upload that a latched stop ends at once: onLatch cancels ctx and keeps the stop's fault.
type fileSendStop struct {
	ctx    context.Context
	cancel context.CancelFunc
	mu     sync.Mutex
	code   string
	msg    string
}

// fault is the stop that ended this upload (nil while none has).
func (s *fileSendStop) fault() *fileSendFault {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.code == "" {
		return nil
	}
	return &fileSendFault{s.code, s.msg + "; the file was not sent"}
}

func (n *Agent) watchFileSend(ctx context.Context) *fileSendStop {
	s := &fileSendStop{}
	s.ctx, s.cancel = context.WithCancel(ctx)
	n.mu.Lock()
	if n.fileSendStops == nil {
		n.fileSendStops = map[*fileSendStop]bool{}
	}
	n.fileSendStops[s] = true
	n.mu.Unlock()
	return s
}

func (n *Agent) unwatchFileSend(s *fileSendStop) {
	n.mu.Lock()
	delete(n.fileSendStops, s)
	n.mu.Unlock()
	s.cancel()
}

// endFileSends ends every fs send upload in flight when st is a stop that refuses acting (the latch's own callback,
// before the stop command returns).
func (n *Agent) endFileSends(st safety.LatchState) {
	code, msg := actingStopFault(st)
	if code == "" {
		return
	}
	n.mu.Lock()
	sends := make([]*fileSendStop, 0, len(n.fileSendStops))
	for s := range n.fileSendStops {
		sends = append(sends, s)
	}
	n.mu.Unlock()
	for _, s := range sends {
		s.mu.Lock()
		if s.code == "" {
			s.code, s.msg = code, msg
		}
		s.mu.Unlock()
		s.cancel()
	}
}
