package main

import (
	"io"
	"runtime"
	"testing"
	"time"
)

// The load generator is only useful if it still works when it is needed, so a
// few calls of every type go through it with the normal tests.
func TestLoadGeneratorSmoke(t *testing.T) {
	if testing.Short() || runtime.GOOS != "linux" {
		t.Skip("builds and starts a PBX")
	}
	o, err := parse([]string{
		"-levels", "6", "-duration", "2s", "-extensions", "20", "-queued", "2", "-agents", "3",
		"-sip-port", "15960", "-api-port", "18960",
	})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := run(o, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Registration.Count != 20 || len(rep.Results) != 1 {
		t.Fatalf("report: %+v", rep)
	}
	r := rep.Results[0]
	if r.Answered != 6 || r.Active != 11 || r.Stuck != 0 {
		t.Fatalf("calls: %+v", r)
	}
	// 6 calls x 2 directions x 50 packets/s x 2 s, plus the 3 agent calls.
	if r.PacketsSent < 1500 || r.LossPct > 2 || r.AudioP50 > 100 || r.QueuePct < 80 {
		t.Fatalf("audio: %+v", r)
	}

	o.mode, o.rates, o.queued, o.duration, o.callTime = "rate", []int{5}, 0, 2*time.Second, 200*time.Millisecond
	if rep, err = run(o, io.Discard); err != nil {
		t.Fatal(err)
	}
	if r := rep.Results[0]; r.Attempted != 10 || r.Answered != 10 || r.Stuck != 0 {
		t.Fatalf("rate: %+v", r)
	}
}
