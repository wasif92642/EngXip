package pbx

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/emiago/sipgo"

	"engxip/internal/media"
	"engxip/internal/trace"
)

type CallEvent struct {
	Time time.Time `json:"time"`
	Text string    `json:"text"`
}

type LegReport struct {
	Label string `json:"label"`
	media.Stats
}

// CallInfo is the record of a call, live or finished (the CDR).
type CallInfo struct {
	ID         string      `json:"id"`
	From       string      `json:"from"`
	To         string      `json:"to"`
	Direction  string      `json:"direction"` // inbound, internal, outbound, api
	State      string      `json:"state"`     // ringing, answered, waiting_app, ended
	Start      time.Time   `json:"start"`
	Answered   *time.Time  `json:"answered,omitempty"`
	End        *time.Time  `json:"end,omitempty"`
	SIPCode    int         `json:"sip_code,omitempty"`
	App        string      `json:"app,omitempty"`
	Events     []CallEvent `json:"events"`
	Legs       []LegReport `json:"legs,omitempty"`
	Diagnosis  []string    `json:"diagnosis,omitempty"`
	SIPCallIDs []string    `json:"sip_call_ids"`
}

type transferReq struct {
	by   *party
	dest string
	// with is a party to connect next instead of following dest.
	with *party
	// released, when set, is closed once the bridge has let go of its parties.
	released chan struct{}
}

type Call struct {
	p      *PBX
	ctx    context.Context
	cancel context.CancelFunc

	transfer chan transferReq
	attach   chan *Stream
	pickup   chan *party
	rec      atomic.Pointer[recording]

	mu      sync.Mutex
	info    CallInfo
	parties []*party
}

// party is one SIP dialog of a call together with its audio.
type party struct {
	call       *Call
	using      atomic.Pointer[Call] // set while another call has borrowed it
	label      string
	ext, trunk string
	leg        media.Leg
	sipID      string
	srv        *sipgo.DialogServerSession // they called us
	cli        *sipgo.DialogClientSession // we called them
	ctx        context.Context            // ends when the party hangs up
	cancel     context.CancelFunc
	sdp        []byte // our current SDP
	dtmfInfo   bool
	answered   atomic.Bool
	held       atomic.Bool
	peer       atomic.Pointer[party]
	once       sync.Once
}

func (p *PBX) newCall(from, to, direction string) *Call {
	ctx, cancel := context.WithCancel(p.ctx)
	c := &Call{
		p: p, ctx: ctx, cancel: cancel,
		transfer: make(chan transferReq, 1), attach: make(chan *Stream), pickup: make(chan *party),
		info: CallInfo{ID: newID(), From: from, To: to, Direction: direction, State: "ringing", Start: time.Now().UTC()},
	}
	p.mu.Lock()
	p.calls[c.info.ID] = c
	p.mu.Unlock()
	p.Bus.Publish("call.started", c.Info())
	return c
}

func (c *Call) logf(format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	c.mu.Lock()
	c.info.Events = append(c.info.Events, CallEvent{time.Now().UTC(), text})
	id := c.info.ID
	c.mu.Unlock()
	slog.Debug("call", "id", id, "event", text)
}

func (c *Call) setCode(code int) {
	c.mu.Lock()
	c.info.SIPCode = code
	c.mu.Unlock()
}

func (c *Call) setState(s string) {
	c.mu.Lock()
	c.info.State = s
	if s == "answered" && c.info.Answered == nil {
		now := time.Now().UTC()
		c.info.Answered = &now
	}
	c.mu.Unlock()
	c.p.Bus.Publish("call."+s, c.Info())
}

// Info returns a copy that is safe to serialise.
func (c *Call) Info() CallInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	i := c.info
	i.Events = slices.Clone(i.Events)
	i.SIPCallIDs = slices.Clone(i.SIPCallIDs)
	i.Legs = nil
	for _, pt := range c.parties {
		if !pt.answered.Load() {
			continue // never carried audio
		}
		i.Legs = append(i.Legs, LegReport{pt.label, pt.leg.Stats()})
	}
	return i
}

// current is the call whose bridge the party is in.
func (pt *party) current() *Call {
	if c := pt.using.Load(); c != nil {
		return c
	}
	return pt.call
}

// addParty tracks a dialog so later SIP requests can be routed to it.
func (c *Call) addParty(pt *party) {
	pt.call = c
	c.mu.Lock()
	c.parties = append(c.parties, pt)
	c.info.SIPCallIDs = append(c.info.SIPCallIDs, pt.sipID)
	c.mu.Unlock()
	c.p.mu.Lock()
	c.p.dialogs[pt.sipID] = pt
	if pt.ext != "" {
		if c.p.byExt[pt.ext] == nil {
			c.p.byExt[pt.ext] = map[*party]struct{}{}
		}
		c.p.byExt[pt.ext][pt] = struct{}{}
	}
	c.p.mu.Unlock()
}

// unindex forgets a dialog. p.mu must be held.
func (p *PBX) unindex(pt *party) {
	if p.dialogs[pt.sipID] == pt {
		delete(p.dialogs, pt.sipID)
	}
	delete(p.byExt[pt.ext], pt)
	if len(p.byExt[pt.ext]) == 0 {
		delete(p.byExt, pt.ext)
	}
}

func (p *PBX) partyByID(sipID string) *party {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.dialogs[sipID]
}

// activeExtension reports whether the extension is ringing or talking.
func (p *PBX) activeExtension(ext string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Queues ask this for every member every second for every waiting caller,
	// so it must not look at anybody else's dialogs.
	for pt := range p.byExt[ext] {
		if pt.ctx.Err() == nil {
			return true
		}
	}
	return false
}

func (p *PBX) activeByTrunk() map[string]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]int{}
	for _, pt := range p.dialogs {
		if pt.trunk != "" && pt.ctx.Err() == nil {
			out[pt.trunk]++
		}
	}
	return out
}

// hangup ends the party: BYE if answered, otherwise a final response (code)
// to their INVITE, or CANCEL for ours via the dial context.
func (pt *party) hangup(code int, reason string) {
	pt.once.Do(func() {
		gone := pt.ctx.Err() != nil // they ended it first
		pt.cancel()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var err error
		switch {
		case gone:
		case pt.srv != nil && pt.answered.Load():
			err = pt.srv.Bye(ctx)
		case pt.srv != nil:
			err = pt.srv.Respond(code, reason, nil)
		case pt.cli != nil && pt.answered.Load():
			err = pt.cli.Bye(ctx)
		}
		if err != nil {
			slog.Debug("hangup", "party", pt.label, "err", err)
		}
		pt.leg.Close()
	})
}

// answer accepts an inbound call; it is a no-op once answered.
func (pt *party) answer() error {
	if pt.srv == nil || pt.answered.Load() {
		return nil
	}
	pt.answered.Store(true)
	if err := pt.srv.RespondSDP(pt.sdp); err != nil {
		pt.answered.Store(false)
		return fmt.Errorf("answer %s: %w", pt.label, err)
	}
	pt.call.setState("answered")
	return nil
}

// finish releases everything and writes the call record.
func (c *Call) finish() {
	c.cancel()
	c.p.stopRecording(c)
	c.mu.Lock()
	parties := slices.Clone(c.parties)
	c.mu.Unlock()
	info := c.Info()
	for _, pt := range parties {
		pt.hangup(480, "Temporarily Unavailable")
	}
	now := time.Now().UTC()
	info.End, info.State = &now, "ended"
	if info.Answered != nil {
		talk := now.Sub(*info.Answered)
		for _, l := range info.Legs {
			info.Diagnosis = append(info.Diagnosis, l.Diagnose(l.Label, talk)...)
		}
	}
	if why := trace.Explain(info.SIPCode); why != "" {
		info.Diagnosis = append(info.Diagnosis, why)
	}

	p := c.p
	p.mu.Lock()
	delete(p.calls, info.ID)
	for _, pt := range parties {
		p.unindex(pt)
	}
	p.history = append(p.history, info)
	if len(p.history) > 500 {
		p.history = p.history[len(p.history)-500:]
	}
	b, err := json.Marshal(info)
	if err == nil {
		var f *os.File
		if f, err = os.OpenFile(p.dataPath("cdr.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, err = f.Write(append(b, '\n'))
			f.Close()
		}
	}
	p.mu.Unlock()
	if err != nil {
		slog.Error("write CDR", "err", err)
	}
	p.Bus.Publish("call.ended", info)
}

func (p *PBX) loadHistory() {
	f, err := os.Open(p.dataPath("cdr.jsonl"))
	if err != nil {
		return
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 64*1024), 4<<20)
	for s.Scan() {
		var i CallInfo
		if json.Unmarshal(s.Bytes(), &i) == nil {
			p.history = append(p.history, i)
			if len(p.history) > 500 {
				p.history = p.history[1:]
			}
		}
	}
}

// Calls returns the live calls.
func (p *PBX) Calls() []CallInfo {
	p.mu.Lock()
	list := make([]*Call, 0, len(p.calls))
	for _, c := range p.calls {
		list = append(list, c)
	}
	p.mu.Unlock()
	out := []CallInfo{}
	for _, c := range list {
		out = append(out, c.Info())
	}
	slices.SortFunc(out, func(a, b CallInfo) int { return a.Start.Compare(b.Start) })
	return out
}

// History returns finished calls, newest first.
func (p *PBX) History() []CallInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := slices.Clone(p.history)
	slices.Reverse(out)
	return out
}

func (p *PBX) liveCall(id string) *Call {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[id]
}

// Call returns one call, live or finished.
func (p *PBX) Call(id string) (CallInfo, bool) {
	if c := p.liveCall(id); c != nil {
		return c.Info(), true
	}
	for _, i := range p.History() {
		if i.ID == id {
			return i, true
		}
	}
	return CallInfo{}, false
}

// Hangup ends a live call.
func (p *PBX) Hangup(id string) bool {
	c := p.liveCall(id)
	if c == nil {
		return false
	}
	c.logf("hung up through the API")
	c.cancel()
	return true
}
