package pbx

import (
	"context"
	"testing"
	"time"

	"engxip/internal/media"
)

// sentLeg is a leg that only notes when audio was sent on it.
type sentLeg struct{ sent chan time.Time }

func (l sentLeg) Audio() <-chan []int16 { return nil }
func (l sentLeg) Pipe(func([]int16))    {}
func (l sentLeg) Send([]int16) error    { l.sent <- time.Now(); return nil }
func (l sentLeg) DTMF() <-chan rune     { return nil }
func (l sentLeg) SendDTMF(rune) error   { return nil }
func (l sentLeg) InjectDTMF(rune)       {}
func (l sentLeg) Stats() media.Stats    { return media.Stats{} }
func (l sentLeg) Close() error          { return nil }

// An application's reply must start at once, not wait for the next 20 ms tick,
// while the rest of it still plays in real time.
func TestApplicationAudioStartsAtOnce(t *testing.T) {
	p := busyFixture(t)
	call := p.newCall("15550100", "2000", "inbound")
	ctx, cancel := context.WithCancel(call.ctx)
	defer cancel()
	leg := sentLeg{make(chan time.Time, 100)}
	caller := &party{call: call, label: "caller", leg: leg, ctx: ctx, cancel: cancel}
	s := NewStream()
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.toApp(call, caller, "bot")
	}()
	call.attach <- s

	for i := range 5 {
		// Long enough to be idle again, and at a varying point in the tick.
		time.Sleep(time.Duration(45+4*i) * time.Millisecond)
		start := time.Now()
		s.FromApp <- make([]int16, 3*media.FrameSize)
		first := <-leg.sent
		if d := first.Sub(start); d > 10*time.Millisecond {
			t.Errorf("reply %d started after %v", i, d)
		}
		<-leg.sent
		if third := <-leg.sent; third.Sub(first) < 30*time.Millisecond {
			t.Errorf("reply %d: three frames in %v, faster than real time", i, third.Sub(first))
		}
	}
	cancel()
	<-done
}
