package video

import (
	"encoding/binary"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Observer only. "Moving" means a current drive deadline, not a measured wheel speed;
// unlike the filter target it excludes the spin-down tail.
func (s *motorState) commanded(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return now.Before(s.until)
}

type mixState uint8

const (
	mixOff mixState = iota
	mixOn
	mixUnknown
)

func observedMix(wire, reply string, err error) mixState {
	fields := strings.Fields(reply)
	if err != nil || len(fields) == 0 || fields[0] != "0" {
		return mixUnknown
	}
	if wire == "0.00" {
		return mixOff
	}
	return mixOn
}

type costBucket struct{ on, off, unknown, cpu, measured time.Duration }

func (b costBucket) percent() any {
	if b.measured <= 0 {
		return nil
	}
	return 100 * float64(b.cpu) / float64(b.measured)
}
func (b costBucket) attrs() slog.Value {
	return slog.GroupValue(slog.Int64("mix_on_ms", b.on.Milliseconds()), slog.Int64("mix_off_ms", b.off.Milliseconds()),
		slog.Int64("mix_unknown_ms", b.unknown.Milliseconds()), slog.Int64("cpu_coverage_ms", b.measured.Milliseconds()), slog.Any("ffmpeg_cpu_pct_one_core", b.percent()))
}

type denoiseCost struct {
	last, reported time.Time
	moving         bool
	mix            mixState
	clock          func() (time.Duration, bool)
	cpu            time.Duration
	valid          bool
	total          [2]costBucket
}

func newDenoiseCost(now time.Time, moving bool, clock func() (time.Duration, bool)) *denoiseCost {
	v, ok := clock()
	return &denoiseCost{last: now, reported: now, moving: moving, clock: clock, cpu: v, valid: ok}
}

// Charge the previous state, not the one that just arrived. No per-tick CPU read.
func (c *denoiseCost) sample(now time.Time, moving bool, mix mixState, force bool) {
	if !force && moving == c.moving && mix == c.mix {
		return
	}
	elapsed := now.Sub(c.last)
	idx := 0
	if c.moving {
		idx = 1
	}
	b := &c.total[idx]
	v, ok := c.clock()
	if elapsed > 0 {
		switch c.mix {
		case mixOn:
			b.on += elapsed
		case mixOff:
			b.off += elapsed
		default:
			b.unknown += elapsed
		}
		if c.valid && ok && v >= c.cpu {
			b.cpu += v - c.cpu
			b.measured += elapsed
		}
	}
	c.last, c.moving, c.mix, c.cpu, c.valid = now, moving, mix, v, ok
}
func (c *denoiseCost) report(log *slog.Logger, now time.Time) {
	log.Info("motor denoiser cost since microphone start", "motor_idle", c.total[0].attrs(), "motor_command_active", c.total[1].attrs())
	c.reported = now
}

// Linux ALSA capture: hold the child's proc file open so a reused PID cannot supply a
// replacement's readings. Other systems or restricted proc mounts give unknown CPU.
func processCPU(pid int) (func() (time.Duration, bool), func()) {
	hz := clockTicks()
	if hz > 0 {
		f, err := os.Open(fmt.Sprintf("/proc/%d/stat", pid))
		if err == nil {
			return func() (time.Duration, bool) {
				var buf [4096]byte
				n, _ := f.ReadAt(buf[:], 0)
				return procCPU(string(buf[:n]), hz)
			}, func() { _ = f.Close() }
		}
	}
	return func() (time.Duration, bool) { return 0, false }, func() {}
}

var clockTicks = sync.OnceValue(func() uint64 {
	// Linux AT_CLKTCK (17) is clock ticks per second, in native-word pairs.
	buf, err := os.ReadFile("/proc/self/auxv")
	if err != nil {
		return 0
	}
	size := strconv.IntSize / 8
	word := func(b []byte) uint64 {
		if size == 4 {
			return uint64(binary.NativeEndian.Uint32(b))
		}
		return binary.NativeEndian.Uint64(b)
	}
	for len(buf) >= 2*size {
		tag := word(buf)
		if tag == 17 {
			return word(buf[size:])
		}
		if tag == 0 {
			break
		}
		buf = buf[2*size:]
	}
	return 0
})

func procCPU(line string, hz uint64) (time.Duration, bool) {
	// A process name may contain spaces and parentheses. After its final ')' field 3 is state.
	end := strings.LastIndexByte(line, ')')
	if end < 0 || hz == 0 {
		return 0, false
	}
	fields := strings.Fields(line[end+1:])
	if len(fields) < 13 {
		return 0, false
	}
	u, e1 := strconv.ParseUint(fields[11], 10, 64)
	s, e2 := strconv.ParseUint(fields[12], 10, 64)
	if e1 != nil || e2 != nil {
		return 0, false
	}
	ticks := u + s
	return time.Duration(ticks/hz)*time.Second + time.Duration(ticks%hz)*time.Second/time.Duration(hz), true
}
