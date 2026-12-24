//go:build !windows

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/OpenVibers/OpenVibe.Link/internal/config"
	"github.com/OpenVibers/OpenVibe.Link/internal/localctl"
	"github.com/OpenVibers/OpenVibe.Link/internal/lockeropen"
	"github.com/OpenVibers/OpenVibe.Link/internal/protocol"
	"github.com/OpenVibers/OpenVibe.Link/internal/send"
)

// stubSendRelay is this account's machine list and Link Send's upload, in memory. targets answers each Targets call
// (by its index); block holds an upload until its context ends.
type stubSendRelay struct {
	mu      sync.Mutex
	calls   int
	targets func(call int) ([]send.Machine, error)
	block   bool
	entered chan struct{}
	// release, when set, holds an upload until it is closed; the upload then makes its item unless its context has
	// ended by then (a real relay finishing the item a moment after the stop).
	release chan struct{}
	sent    []string // envelopes, one per item made
	to      []string
}

func (s *stubSendRelay) Targets(context.Context) ([]send.Machine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	return s.targets(s.calls - 1)
}

func (s *stubSendRelay) SendItem(ctx context.Context, target, envelope string) (string, error) {
	s.mu.Lock()
	block, entered, release := s.block, s.entered, s.release
	s.mu.Unlock()
	if release != nil {
		close(entered)
		<-release
		if ctx.Err() != nil {
			return "", errors.New("sending was stopped")
		}
	} else if block {
		close(entered)
		<-ctx.Done()
		return "", errors.New("sending was stopped")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, envelope)
	s.to = append(s.to, target)
	return "snd_0123456789abcdef0123456789abcdef", nil
}

func (s *stubSendRelay) items() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

func (s *stubSendRelay) set(f func(*stubSendRelay)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = 0
	f(s)
}

func TestFileSendToOwnMachineOnly(t *testing.T) {
	laptopKey, err := send.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	laptop := send.Machine{ID: "lnk_laptop", Name: "Laptop", Online: true, PublicKey: send.Public(laptopKey)}
	mine := func(int) ([]send.Machine, error) { return []send.Machine{laptop}, nil }
	relay := &stubSendRelay{targets: mine}
	e, work := startComputerWith(t, "trusted", func(plugin *config.PluginConfig, opt *Options) {
		plugin.Config["max_read_bytes"] = 1024
		opt.Config.FileSend = true
		opt.FileSendRelay = relay
	})
	if err := os.WriteFile(filepath.Join(work, "notes.txt"), []byte("plan for tuesday\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(work, "notes.txt")
	refused := func(t *testing.T, id string, value map[string]any, code string) {
		t.Helper()
		before := relay.items()
		nk := nackOf(t, e.computerCmd(id, "fs", value, 10*time.Second))
		if nk.FaultCode != code {
			t.Fatalf("want %s, got %s: %s", code, nk.FaultCode, nk.Message)
		}
		if relay.items() != before {
			t.Fatalf("a refused send made an item")
		}
	}

	t.Run("sealed for the named machine", func(t *testing.T) {
		d := dataOf(t, e.computerCmd("send-1", "fs", map[string]any{"op": "send", "path": notes, "to": "laptop"}, 10*time.Second))
		if d["item"] != "snd_0123456789abcdef0123456789abcdef" || d["to"] != "lnk_laptop" || d["name"] != "notes.txt" || d["bytes"] != float64(17) || len(d) != 4 {
			t.Fatalf("answer %v", d)
		}
		if relay.items() != 1 || relay.to[0] != "lnk_laptop" {
			t.Fatalf("items %v to %v", relay.items(), relay.to)
		}
		raw, err := lockeropen.DecodeEnvelope(relay.sent[0])
		if err != nil {
			t.Fatal(err)
		}
		plain, err := lockeropen.Open(raw, lockeropen.JWK{Kty: laptopKey.Kty, Crv: laptopKey.Crv, X: laptopKey.X, Y: laptopKey.Y, D: laptopKey.D},
			lockeropen.Subject{Type: "link", ID: "lnk_laptop"})
		if err != nil {
			t.Fatalf("the laptop cannot open it: %v", err)
		}
		packed, err := send.Unpack(plain)
		if err != nil || packed.Name != "notes.txt" || string(packed.Data) != "plan for tuesday\n" || packed.Kind != send.KindFile {
			t.Fatalf("unpacked %+v %v", packed, err)
		}
	})

	t.Run("the same command twice makes one item", func(t *testing.T) {
		r := e.computerCmd("send-1", "fs", map[string]any{"op": "send", "path": notes, "to": "laptop"}, 10*time.Second)
		if d := dataOf(t, r); d["item"] != "snd_0123456789abcdef0123456789abcdef" || relay.items() != 1 {
			t.Fatalf("repeat answered %v with %d items", d, relay.items())
		}
	})

	t.Run("not one of yours", func(t *testing.T) {
		refused(t, "send-2", map[string]any{"op": "send", "path": notes, "to": "lnk_stranger"}, protocol.FaultNotAllowed)
	})

	t.Run("a list that failed is not a yes", func(t *testing.T) {
		relay.set(func(s *stubSendRelay) {
			s.targets = func(int) ([]send.Machine, error) { return nil, errors.New("network down") }
		})
		refused(t, "send-3", map[string]any{"op": "send", "path": notes, "to": "lnk_laptop"}, protocol.FaultNotConnected)
	})

	t.Run("taken off the account while the file was read", func(t *testing.T) {
		relay.set(func(s *stubSendRelay) {
			s.targets = func(call int) ([]send.Machine, error) {
				if call == 0 {
					return []send.Machine{laptop}, nil
				}
				return []send.Machine{}, nil
			}
		})
		refused(t, "send-4", map[string]any{"op": "send", "path": notes, "to": "lnk_laptop"}, protocol.FaultNotAllowed)
		relay.set(func(s *stubSendRelay) { s.targets = mine })
	})

	t.Run("outside the allowed folders", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "secret.txt")
		if err := os.WriteFile(outside, []byte("no"), 0o600); err != nil {
			t.Fatal(err)
		}
		refused(t, "send-5", map[string]any{"op": "send", "path": outside, "to": "lnk_laptop"}, protocol.FaultNotAllowed)
	})

	t.Run("never part of a file", func(t *testing.T) {
		big := filepath.Join(work, "big.bin")
		if err := os.WriteFile(big, make([]byte, 2000), 0o600); err != nil {
			t.Fatal(err)
		}
		refused(t, "send-9", map[string]any{"op": "send", "path": big, "to": "lnk_laptop"}, protocol.FaultBadValue)
	})

	t.Run("a granted machine cannot send", func(t *testing.T) {
		b, _ := json.Marshal(map[string]any{"op": "send", "path": notes, "to": "lnk_laptop"})
		if err := e.conn.Command(protocol.Command{ID: "send-6", Kind: "fs", Value: b, Operator: &protocol.Operator{Subject: "lnk_other", Role: "machine"}}, 20000); err != nil {
			t.Fatal(err)
		}
		r, err := e.conn.Reply("send-6", 10*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if nk := nackOf(t, r); nk.FaultCode != protocol.FaultNotAllowed || relay.items() != 1 {
			t.Fatalf("granted machine: %#v", nk)
		}
	})

	t.Run("unknown fields", func(t *testing.T) {
		refused(t, "send-7", map[string]any{"op": "send", "path": notes, "to": "lnk_laptop", "also": "lnk_x"}, protocol.FaultBadValue)
	})

	t.Run("a stop during the upload ends it", func(t *testing.T) {
		entered := make(chan struct{})
		relay.set(func(s *stubSendRelay) { s.block, s.entered = true, entered })
		b, _ := json.Marshal(map[string]any{"op": "send", "path": notes, "to": "lnk_laptop"})
		if err := e.conn.Command(protocol.Command{ID: "send-8", Kind: "fs", Value: b}, 20000); err != nil {
			t.Fatal(err)
		}
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("the upload never started")
		}
		if r := e.node.control(localctl.Request{Cmd: localctl.CmdStop}); !r.OK {
			t.Fatal(r)
		}
		r, err := e.conn.Reply("send-8", 10*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if nk := nackOf(t, r); nk.FaultCode != protocol.FaultLocalStop {
			t.Fatalf("stopped upload: %#v", nk)
		}
		if r := e.node.control(localctl.Request{Cmd: localctl.CmdResume}); !r.OK {
			t.Fatal(r)
		}
	})
}

func TestFileSendIsOffByDefault(t *testing.T) {
	relay := &stubSendRelay{targets: func(int) ([]send.Machine, error) { return nil, errors.New("not asked") }}
	e, work := startComputerWith(t, "trusted", func(_ *config.PluginConfig, opt *Options) { opt.FileSendRelay = relay })
	nk := nackOf(t, e.computerCmd("send-off", "fs", map[string]any{"op": "send", "path": filepath.Join(work, "readme.txt"), "to": "lnk_laptop"}, 10*time.Second))
	if nk.FaultCode != protocol.FaultNotAllowed || relay.calls != 0 || relay.items() != 0 {
		t.Fatalf("off by default: %#v, %d lists, %d items", nk, relay.calls, relay.items())
	}
}

// A stop is latched while the upload is under way and the relay would finish the item a moment later: the stop must
// end the upload at once, not on a later poll, so no item is made and the answer is the stop.
func TestFileSendStopEndsTheUploadAtOnce(t *testing.T) {
	laptopKey, err := send.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	laptop := send.Machine{ID: "lnk_laptop", Name: "Laptop", Online: true, PublicKey: send.Public(laptopKey)}
	relay := &stubSendRelay{targets: func(int) ([]send.Machine, error) { return []send.Machine{laptop}, nil }}
	e, work := startComputerWith(t, "trusted", func(_ *config.PluginConfig, opt *Options) {
		opt.Config.FileSend = true
		opt.FileSendRelay = relay
	})
	notes := filepath.Join(work, "notes.txt")
	if err := os.WriteFile(notes, []byte("plan for tuesday\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, stop := range []struct {
		name   string
		latch  func()
		code   string
		resume func()
	}{
		{"openvibe-link stop", func() {
			if r := e.node.control(localctl.Request{Cmd: localctl.CmdStop}); !r.OK {
				t.Fatal(r)
			}
		}, protocol.FaultLocalStop, func() {
			if r := e.node.control(localctl.Request{Cmd: localctl.CmdResume}); !r.OK {
				t.Fatal(r)
			}
		}},
		// On a computer the server's stop also latches the computer stop, which only a local resume clears.
		{"the owner's stop from the server", func() { e.node.remoteEstop("stopped from the phone", "test") },
			protocol.FaultLocalStop, func() {
				if r := e.node.control(localctl.Request{Cmd: localctl.CmdResume}); !r.OK {
					t.Fatal(r)
				}
			}},
	} {
		t.Run(stop.name, func(t *testing.T) {
			entered, release := make(chan struct{}), make(chan struct{})
			relay.set(func(s *stubSendRelay) { s.entered, s.release = entered, release })
			id := "send-stop-" + stop.name
			b, _ := json.Marshal(map[string]any{"op": "send", "path": notes, "to": "lnk_laptop"})
			if err := e.conn.Command(protocol.Command{ID: id, Kind: "fs", Value: b}, 20000); err != nil {
				t.Fatal(err)
			}
			select {
			case <-entered:
			case <-time.After(10 * time.Second):
				t.Fatal("the upload never started")
			}
			stop.latch()
			defer stop.resume()
			close(release)
			r, err := e.conn.Reply(id, 10*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			if nk := nackOf(t, r); nk.FaultCode != stop.code || relay.items() != 0 {
				t.Fatalf("a stop during the upload: %#v, %d items", nk, relay.items())
			}
		})
	}
}
