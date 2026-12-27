package video

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestDenoiserReportsMeasuredCPUAndOnOffTimesForCommandedMotorAndIdle(t *testing.T) {
	start := time.Unix(200, 0)
	var cpu time.Duration
	c := newDenoiseCost(start, false, func() (time.Duration, bool) { return cpu, true })
	step := func(s int, ms int, moving bool, mix mixState) {
		cpu = time.Duration(ms) * time.Millisecond
		c.sample(start.Add(time.Duration(s)*time.Second), moving, mix, true)
	}
	step(2, 100, false, mixOn) // idle/off 2s
	step(3, 150, true, mixOn)  // tail: idle/on 1s
	step(5, 650, true, mixUnknown)
	step(6, 750, true, mixOff) // an unconfirmed command must not count as on or off
	step(7, 800, false, mixOff)
	a, b := c.total[0], c.total[1]
	if a.on != time.Second || a.off != 2*time.Second || a.unknown != 0 || b.on != 2*time.Second || b.off != time.Second || b.unknown != time.Second {
		t.Fatalf("wrong intervals: idle=%+v moving=%+v", a, b)
	}
	if a.percent() != 5.0 || b.percent() != 16.25 {
		t.Fatalf("CPU as percent of one core: idle=%v moving=%v", a.percent(), b.percent())
	}
}
func TestDenoiserUnknownClockOrUnobservedPeriodIsNotZeroCPU(t *testing.T) {
	start := time.Unix(200, 0)
	var cpu time.Duration
	ok := false
	c := newDenoiseCost(start, false, func() (time.Duration, bool) { return cpu, ok })
	c.sample(start.Add(time.Second), true, mixOff, true)
	if c.total[0].percent() != nil || c.total[1].percent() != nil {
		t.Fatal("clock unavailable or no samples is unknown, not free")
	}
	ok = true
	cpu = time.Second
	c.sample(start.Add(2*time.Second), true, mixOff, true)
	cpu += time.Second
	c.sample(start.Add(3*time.Second), true, mixOff, true)
	if c.total[1].percent() != 100.0 || c.total[1].measured != time.Second {
		t.Fatalf("partial CPU coverage: %+v", c.total[1])
	}
}
func TestDenoiserMixDiagnosticsUseWireAcknowledgement(t *testing.T) {
	for _, row := range []struct {
		mix, reply string
		want       mixState
	}{{"0.00", "0 Success", mixOff}, {"0.01", "0 Success", mixOn}, {"0.00", "22 Invalid argument", mixUnknown}, {"0.50", "", mixUnknown}} {
		if got := observedMix(row.mix, row.reply, nil); got != row.want {
			t.Fatalf("%+v: %v", row, got)
		}
	}
}

func TestDenoiserReadsWholeMicProcessCPUTicks(t *testing.T) {
	const row = "33 (my ) ffmpeg) S 0 0 0 0 0 0 0 0 0 0 300 50 99 99"
	if v, ok := procCPU(row, 100); !ok || v != 3500*time.Millisecond {
		t.Fatalf("got %v/%v", v, ok)
	}
	for _, bad := range []string{"", "33 (ended) Z", "33 (broken) S 0 0 0 0 0 0 0 0 0 0 ? 0"} {
		if _, ok := procCPU(bad, 100); ok {
			t.Fatal("malformed CPU sample accepted")
		}
	}
}

// Only synthesized, deterministic noise goes to a null sink. Compare otherwise identical
// encoders; mix zero is still an installed filter, not the no-filter baseline.
func BenchmarkMotorDenoiserCPU(b *testing.B) {
	tool, err := exec.LookPath("ffmpeg")
	if err != nil {
		b.Skip("ffmpeg unavailable")
	}
	b.Setenv("XDG_CACHE_HOME", b.TempDir())
	model, err := modelFile()
	if err != nil {
		b.Fatal(err)
	}
	const seconds = 4
	phase := func(mix string) string {
		if mix == "" {
			return MicFilter
		}
		i := strings.LastIndex(MicFilter, ",alimiter")
		return MicFilter[:i] + ",arnndn=m=" + escapeFilterArg(model) + ":mix=" + mix + MicFilter[i:]
	}
	var cpu [3]time.Duration
	for i := 0; i < b.N; i++ {
		for next := 0; next < 3; next++ {
			n := (next + i) % 3
			cmd := exec.Command(tool, "-hide_banner", "-v", "error", "-nostdin", "-filter_threads", "1", "-f", "lavfi", "-i", "anoisesrc=d=4:r=48000:a=0.2:seed=42", "-af", phase([]string{"", "0", "1"}[n]), "-c:a", "libopus", "-b:a", "64k", "-f", "null", "-")
			if out, err := cmd.CombinedOutput(); err != nil {
				b.Fatalf("synthetic filter run %d: %v: %s", n, err, out)
			}
			cpu[n] += cmd.ProcessState.UserTime() + cmd.ProcessState.SystemTime()
		}
	}
	for i, label := range []string{"plain", "idle_mix0", "active_mix1"} {
		pct := 100 * cpu[i].Seconds() / float64(b.N*seconds)
		b.ReportMetric(pct, label+"_cpu_pct_realtime")
		if i > 0 {
			b.ReportMetric(100*(cpu[i]-cpu[0]).Seconds()/float64(b.N*seconds), label+"_minus_plain_points")
		}
	}
}
