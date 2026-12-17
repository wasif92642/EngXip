package pbx

import (
	"context"
	"strconv"
	"testing"

	"engxip/internal/config"
	"engxip/internal/events"
)

func busyFixture(t testing.TB) *PBX {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	p := New(cfg, nil, events.New())
	p.ctx = context.Background()
	return p
}

func ringing(p *PBX, sipID, ext string) (*Call, *party) {
	call := p.newCall("caller", ext, "internal")
	ctx, cancel := context.WithCancel(call.ctx)
	pt := &party{label: ext, ext: ext, sipID: sipID, ctx: ctx, cancel: cancel}
	call.addParty(pt)
	return call, pt
}

func TestActiveExtension(t *testing.T) {
	p := busyFixture(t)
	_, a := ringing(p, "a", "1001")
	_, b := ringing(p, "b", "1001")
	ringing(p, "c", "1002")

	if !p.activeExtension("1001") || !p.activeExtension("1002") || p.activeExtension("1003") {
		t.Fatal("wrong busy state")
	}
	a.cancel() // hung up, but the call is not finished yet
	if !p.activeExtension("1001") {
		t.Fatal("the second dialog keeps 1001 busy")
	}
	b.cancel()
	if p.activeExtension("1001") {
		t.Fatal("1001 has hung up everywhere")
	}
	// What finishing a call does, so that the index does not grow for ever.
	p.mu.Lock()
	p.unindex(a)
	p.unindex(b)
	p.mu.Unlock()
	if len(p.byExt) != 1 || len(p.dialogs) != 1 {
		t.Fatalf("index left behind: %v %v", p.byExt, p.dialogs)
	}
}

// Cost per question with 5000 other extensions on the phone.
func BenchmarkActiveExtension(b *testing.B) {
	p := busyFixture(b)
	for i := range 5000 {
		n := strconv.Itoa(10000 + i)
		ringing(p, n, n)
	}
	for b.Loop() {
		if p.activeExtension("99999") {
			b.Fatal("not busy")
		}
	}
}
