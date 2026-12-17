package pbx

// Features where one call takes over a party of another: parking, pickup,
// attended transfer and conferences.
//
// A party always stays registered with the call it arrived on. To lend it to
// another call, its own call just waits until the party hangs up.

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/emiago/sipgo/sip"

	"engxip/internal/media"
)

var errUnknownExtension = errors.New("unknown extension")

// lend keeps a call alive while another call is using its party.
func lend(call *Call, pt *party) (string, *party) {
	select {
	case <-pt.ctx.Done():
	case <-call.ctx.Done():
	}
	return "", nil
}

func (p *PBX) playLoop(ctx context.Context, leg media.Leg, pcm []int16) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			if _, err := media.Play(ctx, leg, pcm, false); err != nil {
				return
			}
		}
	}()
	return func() { cancel(); <-done }
}

// Parking.

type parked struct {
	take  chan *party
	since time.Time
	label string
}

const parkTimeout = 3 * time.Minute

// park holds a party in a numbered slot until another phone dials the slot.
// If nobody does, the extension that parked it is rung back.
func (p *PBX) park(call *Call, pt *party, arg string) (string, *party) {
	slot, by, _ := strings.Cut(arg, ":")
	entry := &parked{take: make(chan *party), since: time.Now(), label: pt.label}
	p.mu.Lock()
	_, busy := p.parking[slot]
	if !busy {
		p.parking[slot] = entry
	}
	p.mu.Unlock()
	if busy {
		call.logf("slot %s is taken, ringing %s again", slot, by)
		return "ext:" + by, pt
	}
	defer func() {
		p.mu.Lock()
		if p.parking[slot] == entry {
			delete(p.parking, slot)
		}
		p.mu.Unlock()
	}()
	call.logf("parked in slot %s", slot)
	p.Bus.Publish("call.parked", map[string]any{"call_id": call.Info().ID, "slot": slot, "by": by})
	stop := p.playLoop(pt.ctx, pt.leg, p.holdMusic())
	select {
	case other := <-entry.take:
		stop()
		call.logf("retrieved from slot %s by %s", slot, other.label)
		return p.bridge(call, pt, other)
	case <-pt.ctx.Done():
		stop()
	case <-call.ctx.Done():
		stop()
	case <-time.After(parkTimeout):
		stop()
		call.logf("nobody retrieved slot %s, ringing %s", slot, by)
		return "ext:" + by, pt
	}
	return "", nil
}

// toSlot retrieves a parked call.
func (p *PBX) toSlot(call *Call, caller *party, slot string) (string, *party) {
	p.mu.Lock()
	entry := p.parking[slot]
	delete(p.parking, slot)
	p.mu.Unlock()
	if entry == nil {
		call.setCode(404)
		caller.hangup(404, "Nothing Parked")
		return "", nil
	}
	if err := caller.answer(); err != nil {
		call.logf("%v", err)
		return "", nil
	}
	call.setState("answered")
	select {
	case entry.take <- caller:
		call.logf("retrieved slot %s", slot)
		return lend(call, caller)
	case <-time.After(2 * time.Second):
		caller.hangup(480, "Temporarily Unavailable")
		return "", nil
	}
}

// Parked lists the occupied parking slots.
func (p *PBX) Parked() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := []map[string]any{}
	for slot, e := range p.parking {
		out = append(out, map[string]any{"slot": slot, "caller": e.label, "since": e.since.UTC()})
	}
	return out
}

// Pickup.

// offerPickup lets other phones take over a call while exts ring.
func (p *PBX) offerPickup(call *Call, exts []string) (stop func()) {
	p.mu.Lock()
	p.ringing[call] = exts
	p.mu.Unlock()
	return func() {
		p.mu.Lock()
		delete(p.ringing, call)
		p.mu.Unlock()
	}
}

func (p *PBX) toPickup(call *Call, caller *party, ext string) (string, *party) {
	p.mu.Lock()
	var target *Call
	for c, exts := range p.ringing {
		if c != call && (ext == "" || slices.Contains(exts, ext)) {
			if target == nil || c.info.Start.Before(target.info.Start) {
				target = c
			}
		}
	}
	p.mu.Unlock()
	if target == nil {
		call.setCode(404)
		caller.hangup(404, "No Ringing Call")
		return "", nil
	}
	if err := caller.answer(); err != nil {
		call.logf("%v", err)
		return "", nil
	}
	call.setState("answered")
	select {
	case target.pickup <- caller:
		call.logf("picked up call %s", target.info.ID)
		return lend(call, caller)
	case <-time.After(2 * time.Second):
		caller.hangup(480, "Temporarily Unavailable")
		return "", nil
	}
}

// Conferences.

type member struct {
	pt    *party
	muted bool
	frame []int16
}

type room struct {
	mu      sync.Mutex
	members map[*member]struct{}
}

// mix sends every member the sum of what the others said, every 20 ms.
func (p *PBX) mix(name string, r *room) {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for range tick.C {
		r.mu.Lock()
		if len(r.members) == 0 {
			r.mu.Unlock()
			p.mu.Lock()
			r.mu.Lock()
			empty := len(r.members) == 0
			if empty && p.rooms[name] == r {
				delete(p.rooms, name)
			}
			r.mu.Unlock()
			p.mu.Unlock()
			if empty {
				return
			}
			continue
		}
		var sum [media.FrameSize]int
		for m := range r.members {
			m.frame = nil
			// Keep at most 100 ms queued so delay cannot build up.
			for len(m.pt.leg.Audio()) > 5 {
				<-m.pt.leg.Audio()
			}
			select {
			case f := <-m.pt.leg.Audio():
				if !m.muted && !m.pt.held.Load() {
					m.frame = f
					for i := range min(len(f), len(sum)) {
						sum[i] += int(f[i])
					}
				}
			default:
			}
		}
		for m := range r.members {
			out := make([]int16, media.FrameSize)
			for i := range out {
				v := sum[i]
				if m.frame != nil {
					v -= int(m.frame[i])
				}
				out[i] = int16(max(-32768, min(32767, v)))
			}
			_ = m.pt.leg.Send(out)
		}
		r.mu.Unlock()
	}
}

func (p *PBX) toConference(call *Call, caller *party, name string) (string, *party) {
	conf, ok := p.Store.Snapshot().Conferences[name]
	if !ok {
		caller.hangup(404, "Not Found")
		return "", nil
	}
	if err := caller.answer(); err != nil {
		call.logf("%v", err)
		return "", nil
	}
	media.Drain(caller.leg)
	if conf.PIN != "" && !p.askPIN(caller, conf.PIN) {
		call.logf("conference %s: wrong PIN", name)
		caller.hangup(200, "OK")
		return "", nil
	}

	m := &member{pt: caller}
	p.mu.Lock()
	r := p.rooms[name]
	if r == nil {
		r = &room{members: map[*member]struct{}{}}
		p.rooms[name] = r
		go p.mix(name, r)
	}
	r.mu.Lock()
	full := len(r.members) >= conf.MaxMembers
	if !full {
		r.members[m] = struct{}{}
	}
	n := len(r.members)
	r.mu.Unlock()
	p.mu.Unlock()
	if full {
		call.logf("conference %s is full", name)
		caller.hangup(486, "Busy")
		return "", nil
	}
	call.logf("joined conference %s (%d present)", name, n)
	p.Bus.Publish("conference.joined", map[string]any{"conference": name, "call_id": call.Info().ID, "members": n})
	defer func() {
		r.mu.Lock()
		delete(r.members, m)
		r.mu.Unlock()
		p.Bus.Publish("conference.left", map[string]any{"conference": name, "call_id": call.Info().ID})
	}()
	for {
		select {
		case <-caller.ctx.Done():
			return "", nil
		case <-call.ctx.Done():
			return "", nil
		case d := <-caller.leg.DTMF():
			if d == '*' { // mute or unmute yourself
				r.mu.Lock()
				m.muted = !m.muted
				r.mu.Unlock()
			}
		}
	}
}

// askPIN allows three attempts.
func (p *PBX) askPIN(caller *party, pin string) bool {
	for range 3 {
		entered := ""
		d, err := media.Play(caller.ctx, caller.leg, append(media.Silence(300), media.Tone(300, 700)...), true)
		if err != nil {
			return false
		}
		if d != 0 && d != '#' {
			entered = string(d)
		}
		for len(entered) < len(pin) {
			d, ok := digit(caller.ctx, caller.leg, 8*time.Second)
			if !ok || d == '#' {
				break
			}
			entered += string(d)
		}
		if entered == pin {
			return true
		}
	}
	return false
}

// Attended transfer: the phone consulted the target on a second call and now
// asks to connect the two people it is talking to (REFER with Replaces).

// parseReplaces reads the dialog named in a Refer-To header (RFC 3891).
func parseReplaces(referTo string) (callID, tagA, tagB string, ok bool) {
	_, v, _ := strings.Cut(referTo, "Replaces=")
	v, _, _ = strings.Cut(v, "&")
	v, _, _ = strings.Cut(v, ">")
	v, err := url.PathUnescape(v)
	if err != nil {
		return "", "", "", false
	}
	parts := strings.Split(v, ";")
	for _, part := range parts[1:] {
		k, val, _ := strings.Cut(part, "=")
		switch strings.ToLower(k) {
		case "to-tag":
			tagA = val
		case "from-tag":
			tagB = val
		}
	}
	return parts[0], tagA, tagB, parts[0] != "" && tagA != "" && tagB != ""
}

// hasTags reports whether the tags are those of the party's dialog, in either
// order: phones differ on which side they call "to".
func (pt *party) hasTags(a, b string) bool {
	id := ""
	switch {
	case pt.srv != nil:
		id = pt.srv.ID
	case pt.cli != nil:
		id = pt.cli.ID
	}
	return id == sip.DialogIDMake(pt.sipID, a, b) || id == sip.DialogIDMake(pt.sipID, b, a)
}

func (p *PBX) attendedTransfer(req *sip.Request, tx sip.ServerTransaction, pt *party, referTo string) {
	callID, tagA, tagB, ok := parseReplaces(referTo)
	other := p.partyByID(callID)
	// Both calls must belong to the extension that asks.
	if !ok || pt.ext == "" || other == nil || other == pt || other.ext != pt.ext || !other.hasTags(tagA, tagB) {
		respond(tx, req, 481, "Call To Replace Does Not Exist")
		return
	}
	held, consulted := pt.peer.Load(), other.peer.Load()
	from, to := pt.current(), other.current()
	if held == nil || consulted == nil || from == to {
		respond(tx, req, 480, "Both Calls Must Be Answered")
		return
	}
	respond(tx, req, 202, "Accepted")
	p.acceptRefer(req, pt)
	from.logf("%s connected %s to %s (attended transfer)", pt.label, held.label, consulted.label)

	released := make(chan struct{})
	select {
	case to.transfer <- transferReq{by: other, dest: "lend:", released: released}:
	default:
		return
	}
	select {
	case <-released:
	case <-time.After(3 * time.Second):
		from.logf("attended transfer failed: the other call did not let go")
		return
	}
	select {
	case from.transfer <- transferReq{by: pt, with: consulted}:
	default:
		consulted.hangup(200, "OK")
	}
}
