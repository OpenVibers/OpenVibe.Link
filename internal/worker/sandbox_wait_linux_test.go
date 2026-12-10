package worker

import (
	"testing"
	"time"
)

// A machine's first job copies the whole artifact directory (the Codes runner) before its sandbox reports; on a small
// machine with a cold cache that took over 10 s (12-10, ov-th-van-1 and ov-node-01). The wait stays long enough for it,
// and bounded.
func TestSandboxReadyWaitCoversAColdArtifactCopy(t *testing.T) {
	if sandboxReadyWait < 60*time.Second {
		t.Fatalf("sandboxReadyWait is %v: a cold copy of the Codes runner takes longer than that on a small machine", sandboxReadyWait)
	}
	if sandboxReadyWait > 5*time.Minute {
		t.Fatalf("sandboxReadyWait is %v: an init that never reports must not hold a job slot that long", sandboxReadyWait)
	}
}
