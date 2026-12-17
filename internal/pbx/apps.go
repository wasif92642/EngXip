package pbx

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/emiago/sipgo/sip"

	"engxip/internal/media"
)

// Third-party applications (speech bots, transcription, recorders) are not
// part of the PBX. They attach to a call and exchange audio through a Stream;
// the HTTP layer maps it to a WebSocket.

// Control is a command from an application.
type Control struct {
	Type string `json:"type"` // clear, mark, hangup, transfer
	Name string `json:"name,omitempty"`
	To   string `json:"to,omitempty"`
}

type Stream struct {
	Audio    chan []int16        // caller to application
	FromApp  chan []int16        // application to caller, any length
	Controls chan Control        // application commands, in order with FromApp
	Events   chan map[string]any // PBX to application
	Done     chan struct{}
	once     sync.Once
}

func NewStream() *Stream {
	return &Stream{
		Audio: make(chan []int16, 100), FromApp: make(chan []int16), Controls: make(chan Control),
		Events: make(chan map[string]any, 100), Done: make(chan struct{}),
	}
}

func (s *Stream) Close() { s.once.Do(func() { close(s.Done) }) }

func (s *Stream) emit(e map[string]any) {
	select {
	case s.Events <- e:
	default:
	}
}

// Attach connects an application to a call that is waiting for one.
func (p *PBX) Attach(ctx context.Context, callID string, s *Stream) error {
	c := p.liveCall(callID)
	if c == nil {
		return errors.New("no such call")
	}
	select {
	case c.attach <- s:
		return nil
	case <-c.ctx.Done():
		return errors.New("call ended")
	case <-time.After(2 * time.Second):
		return errors.New("call is not waiting for an application (route it to app:<name>)")
	case <-ctx.Done():
		return ctx.Err()
	}
}

const maxQueued = 60 * media.SampleRate // one minute of application audio

func (p *PBX) toApp(call *Call, caller *party, name string) (string, *party) {
	call.mu.Lock()
	call.info.App = name
	call.mu.Unlock()
	call.setState("waiting_app")
	p.Bus.Publish("call.app_waiting", map[string]any{"call_id": call.Info().ID, "app": name, "from": call.Info().From, "to": call.Info().To})

	wait, cancel := context.WithTimeout(caller.ctx, time.Duration(p.Cfg.AppTimeout)*time.Second)
	defer cancel()
	if !caller.answered.Load() && caller.srv != nil {
		ringback(wait, caller)
	}
	var s *Stream
	select {
	case s = <-call.attach:
	case <-wait.Done():
		if caller.ctx.Err() == nil {
			call.logf("no application connected for app:%s", name)
			call.setCode(480)
			caller.hangup(480, "Temporarily Unavailable")
		}
		return "", nil
	}
	cancel()
	defer s.Close()
	if err := caller.answer(); err != nil {
		call.logf("%v", err)
		return "", nil
	}
	call.setState("answered")
	call.logf("application %s connected", name)
	info := call.Info()
	s.emit(map[string]any{"type": "start", "call_id": info.ID, "from": info.From, "to": info.To, "app": name})

	media.Drain(caller.leg)
	const interval = 20 * time.Millisecond
	tick := time.NewTicker(interval)
	defer tick.Stop()
	var queue []int16
	var lastSent time.Time
	var queued, played int // samples, since the start of the stream
	type mark struct {
		name string
		at   int
	}
	var marks []mark
	flushMarks := func() {
		for len(marks) > 0 && marks[0].at <= played {
			s.emit(map[string]any{"type": "mark", "name": marks[0].name, "played_ms": played / 8})
			marks = marks[1:]
		}
	}
	sendFrame := func() {
		f := make([]int16, media.FrameSize)
		n := copy(f, queue)
		queue = queue[n:]
		played += n
		lastSent = time.Now()
		_ = caller.leg.Send(f)
		flushMarks()
	}

	for {
		select {
		case <-caller.ctx.Done():
			s.emit(map[string]any{"type": "stop"})
			return "", nil
		case <-s.Done:
			call.logf("application disconnected")
			caller.hangup(200, "OK")
			return "", nil
		case t := <-call.transfer:
			return t.dest, caller
		case f := <-caller.leg.Audio():
			select {
			case s.Audio <- f:
			default: // the application is too slow; drop rather than lag
			}
		case d := <-caller.leg.DTMF():
			s.emit(map[string]any{"type": "dtmf", "digit": string(d)})
		case a := <-s.FromApp:
			if len(queue)+len(a) <= maxQueued {
				idle := len(queue) == 0
				queue = append(queue, a...)
				queued += len(a)
				// A reply starts at once instead of waiting for the next
				// tick; the frames after it are paced from here.
				if idle && len(queue) >= media.FrameSize && time.Since(lastSent) >= interval {
					sendFrame()
					tick.Reset(interval)
				}
			}
		case <-tick.C:
			if len(queue) > 0 {
				sendFrame()
			}
		case c := <-s.Controls:
			switch c.Type {
			case "clear": // barge-in: stop speaking now
				s.emit(map[string]any{"type": "cleared", "played_ms": played / 8, "dropped_ms": len(queue) / 8})
				queue, queued, marks = nil, played, nil
			case "mark": // echoed once everything sent before it has played
				marks = append(marks, mark{c.Name, queued})
				flushMarks()
			case "hangup":
				call.logf("application hung up")
				caller.hangup(200, "OK")
				return "", nil
			case "transfer":
				// Internal targets only, so a manipulated bot cannot dial out.
				dest := internalDestination(p.Store.Snapshot(), c.To)
				if dest == "" {
					s.emit(map[string]any{"type": "error", "error": "transfer target must be an internal number"})
					continue
				}
				call.logf("application transferred the call to %s", c.To)
				s.emit(map[string]any{"type": "stop"})
				return dest, caller
			}
		}
	}
}

func (p *PBX) sendInfo(to *party, d rune) {
	var target sip.Uri
	switch {
	case to.cli != nil:
		target = to.cli.InviteRequest.Recipient
	case to.srv != nil && to.srv.InviteRequest.Contact() != nil:
		target = to.srv.InviteRequest.Contact().Address
	default:
		return
	}
	req := sip.NewRequest(sip.INFO, target)
	req.AppendHeader(sip.NewHeader("Content-Type", "application/dtmf-relay"))
	req.SetBody([]byte("Signal=" + string(d) + "\r\nDuration=160\r\n"))
	ctx, cancel := context.WithTimeout(to.ctx, 3*time.Second)
	defer cancel()
	var tx sip.ClientTransaction
	var err error
	if to.cli != nil {
		tx, err = to.cli.TransactionRequest(ctx, req)
	} else {
		tx, err = to.srv.TransactionRequest(ctx, req)
	}
	if err != nil {
		to.call.logf("DTMF INFO to %s failed: %v", to.label, err)
		return
	}
	select {
	case <-tx.Responses():
	case <-ctx.Done():
	}
	tx.Terminate()
}

func contentSDP() sip.Header { return sip.NewHeader("Content-Type", "application/sdp") }

// Originate places a call on behalf of the API. With app set, the answered
// party talks to that application; otherwise from (an extension) is rung
// first and then connected to to.
func (p *PBX) Originate(from, to, app string) (string, error) {
	d := p.Store.Snapshot()
	var admin = internalDestination(d, to)
	if _, ok := matchOutbound(d.Outbound, to); ok && admin == "" {
		admin = "trunk:" + to
	}
	if admin == "" {
		return "", errors.New("no route to " + to)
	}
	if app == "" {
		ext, ok := d.Extensions[from]
		if !ok {
			return "", errors.New("from must be an extension, or set app")
		}
		if strings.HasPrefix(admin, "trunk:") && !ext.AllowOutbound {
			return "", errors.New("extension " + from + " may not call out")
		}
		if len(p.reg.bindings(from)) == 0 {
			return "", errors.New("extension " + from + " is not registered")
		}
	}
	caller := from
	if app != "" {
		caller = "app"
		if from != "" {
			caller = from
		}
	}
	call := p.newCall(caller, to, "api")
	go func() {
		defer call.finish()
		ctx, cancel := context.WithTimeout(call.ctx, 60*time.Second)
		defer cancel()
		if app == "" {
			first, code := p.ring(ctx, call, []string{from})
			if first == nil {
				call.setCode(code)
				return
			}
			p.run(call, first, admin)
			return
		}
		var pt *party
		code := 404
		kind, arg, _ := strings.Cut(admin, ":")
		switch kind {
		case "ext":
			pt, code = p.ring(ctx, call, []string{arg})
		case "trunk":
			for _, t := range p.trunkTargets(call, arg) {
				x, err := p.dial(ctx, call, t)
				if err == nil {
					pt = x
					break
				}
				if code = sipCode(err); !failover(code) {
					break
				}
			}
		}
		if pt == nil {
			call.setCode(code)
			return
		}
		p.run(call, pt, "app:"+app)
	}()
	return call.Info().ID, nil
}

// Busy lists the extensions that are ringing or talking.
func (p *PBX) Busy() []string {
	out := []string{}
	for n := range p.Store.Snapshot().Extensions {
		if p.activeExtension(n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}
