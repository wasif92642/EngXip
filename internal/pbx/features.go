package pbx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"engxip/internal/media"
	"engxip/internal/store"
)

func sleep(ctx context.Context, ms int) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(time.Duration(ms) * time.Millisecond):
		return true
	}
}

// run moves a caller to destinations until the call is over. A transfer
// returns the next destination and the party that stays on.
func (p *PBX) run(call *Call, caller *party, dest string) {
	for hops := 0; dest != "" && caller != nil && caller.ctx.Err() == nil; hops++ {
		if hops > 10 {
			call.logf("too many transfers or fallbacks")
			return
		}
		kind, arg, _ := strings.Cut(dest, ":")
		switch kind {
		case "ext":
			dest, caller = p.toExtension(call, caller, arg)
		case "trunk":
			dest, caller = p.toTrunk(call, caller, arg)
		case "queue":
			dest, caller = p.toQueue(call, caller, arg)
		case "voicemail":
			dest, caller = p.toVoicemail(call, caller, arg)
		case "mailbox":
			dest, caller = p.toMailbox(call, caller, arg)
		case "app":
			dest, caller = p.toApp(call, caller, arg)
		case "group":
			dest, caller = p.toGroup(call, caller, arg)
		case "ivr":
			dest, caller = p.toIVR(call, caller, arg)
		case "hours":
			dest, caller = p.toHours(call, caller, arg)
		case "conf":
			dest, caller = p.toConference(call, caller, arg)
		case "feature":
			dest, caller = p.toFeature(call, caller, arg)
		case "park":
			dest, caller = p.park(call, caller, arg)
		case "slot":
			dest, caller = p.toSlot(call, caller, arg)
		case "pickup":
			dest, caller = p.toPickup(call, caller, arg)
		case "lend":
			dest, caller = lend(call, caller)
		default:
			call.logf("unknown destination %q", dest)
			return
		}
	}
}

// ringback tells a waiting caller that the other side is ringing.
func ringback(ctx context.Context, caller *party) {
	if caller.srv != nil && !caller.answered.Load() {
		_ = caller.srv.Respond(180, "Ringing", nil)
		return
	}
	go func() {
		tone := append(media.Tone(1000, 440, 480), media.Silence(3000)...)
		for ctx.Err() == nil {
			if _, err := media.Play(ctx, caller.leg, tone, false); err != nil {
				return
			}
		}
	}()
}

// bridge connects two answered parties until one hangs up or transfers.
func (p *PBX) bridge(call *Call, a, b *party) (string, *party) {
	ctx, cancel := context.WithCancel(call.ctx)
	defer cancel()
	a.peer.Store(b)
	b.peer.Store(a)
	a.using.Store(call)
	b.using.Store(call)
	if p.autoRecord(a, b) {
		if err := p.startRecording(call); err != nil {
			call.logf("recording not started: %v", err)
		}
	}
	media.Drain(a.leg)
	media.Drain(b.leg)
	done := make(chan struct{}, 2)
	// Audio is passed on by the goroutine that receives it; digits, which can be
	// slow to send on, have their own.
	forward := func(side int, from, to *party) {
		from.leg.Pipe(func(f []int16) {
			if !from.held.Load() {
				if r := call.rec.Load(); r != nil {
					r.rec.Write(side, f)
				}
				_ = to.leg.Send(f)
			}
		})
	}
	digits := func(from, to *party) {
		defer func() { done <- struct{}{} }()
		for {
			select {
			case <-ctx.Done():
				return
			case d := <-from.leg.DTMF():
				call.logf("%s pressed %c", from.label, d)
				p.sendDigit(to, d)
			}
		}
	}
	forward(0, a, b)
	forward(1, b, a)
	go digits(a, b)
	go digits(b, a)
	stop := func() {
		a.leg.Pipe(nil)
		b.leg.Pipe(nil)
		cancel()
		<-done
		<-done
		a.peer.Store(nil)
		b.peer.Store(nil)
	}
	select {
	case <-a.ctx.Done():
		stop()
		b.hangup(200, "OK")
	case <-b.ctx.Done():
		stop()
		a.hangup(200, "OK")
	case <-call.ctx.Done():
		stop()
		a.hangup(200, "OK") // one of them may be borrowed from another call
		b.hangup(200, "OK")
	case t := <-call.transfer:
		stop()
		keep := a
		if t.by == a {
			keep = b
		}
		t.by.held.Store(false) // stops the hold music it started
		t.by.hangup(200, "OK")
		p.setHold(keep, false)
		if t.released != nil {
			close(t.released)
		}
		if t.with != nil {
			p.setHold(t.with, false)
			return p.bridge(call, keep, t.with)
		}
		return t.dest, keep
	}
	return "", nil
}

func (p *PBX) sendDigit(to *party, d rune) {
	if !to.dtmfInfo {
		_ = to.leg.SendDTMF(d)
		return
	}
	p.sendInfo(to, d)
}

func (p *PBX) toExtension(call *Call, caller *party, number string) (string, *party) {
	d := p.Store.Snapshot()
	ext, ok := d.Extensions[number]
	if !ok {
		call.setCode(404)
		caller.hangup(404, "Not Found")
		return "", nil
	}
	if dest := p.forward(d, call, caller, ext, ext.Forward.Always, "always"); dest != "" {
		return dest, caller
	}
	if ext.Forward.Busy != "" && p.activeExtension(number) {
		if dest := p.forward(d, call, caller, ext, ext.Forward.Busy, "busy"); dest != "" {
			return dest, caller
		}
	}
	code := 486
	if ext.DND {
		call.logf("%s has do not disturb on", number)
	} else {
		var next string
		var keep *party
		var done bool
		next, keep, code, done = p.ringAndBridge(call, caller, []string{number}, ext.RingTimeout)
		if done || caller.ctx.Err() != nil {
			return next, keep
		}
	}
	target, why := ext.Forward.NoAnswer, "no answer"
	if code == 486 && ext.Forward.Busy != "" {
		target, why = ext.Forward.Busy, "busy"
	}
	if code != 603 {
		if dest := p.forward(d, call, caller, ext, target, why); dest != "" {
			return dest, caller
		}
		if ext.Voicemail {
			call.logf("%s did not answer (%d), going to voicemail", number, code)
			return "voicemail:" + number, caller
		}
	}
	call.setCode(code)
	caller.hangup(code, "Unavailable")
	return "", nil
}

// forward returns where a forwarding setting sends the call, or "". Outside
// numbers need the forwarding extension to have allow_outbound, and also:
// for a caller from an extension, that extension's allow_outbound; for a
// caller from a trunk, forward_external on the forwarding extension.
func (p *PBX) forward(d store.Data, call *Call, caller *party, ext store.Extension, number, why string) string {
	if number == "" {
		return ""
	}
	identity := &store.Extension{Number: ext.Number}
	if c, ok := d.Extensions[caller.ext]; ok {
		identity.AllowOutbound = c.AllowOutbound && ext.AllowOutbound
	} else if caller.trunk != "" {
		identity.AllowOutbound = ext.ForwardExternal && ext.AllowOutbound
	}
	dest := p.resolve(number, identity, "")
	if dest == "" {
		call.logf("cannot forward %s to %s: no such number, or outside forwarding is not allowed (needs allow_outbound, and forward_external for incoming trunk calls)", ext.Number, number)
		return ""
	}
	call.logf("%s forwards to %s (%s)", ext.Number, number, why)
	return dest
}

func (p *PBX) toTrunk(call *Call, caller *party, number string) (string, *party) {
	targets := p.trunkTargets(call, number)
	code := 503
	ctx, cancel := context.WithTimeout(caller.ctx, 90*time.Second)
	defer cancel()
	if len(targets) == 0 {
		call.logf("no usable trunk for %s", number)
	}
	for _, t := range targets {
		earlyCtx, stopEarly := context.WithCancel(ctx)
		earlyDone := make(chan struct{})
		started := false
		t.early = func(callee *party) {
			// Pass the carrier's ringback or announcement to the caller.
			stopEarly()
			earlyCtx, stopEarly = context.WithCancel(ctx)
			if caller.srv != nil && !caller.answered.Load() {
				_ = caller.srv.Respond(183, "Session Progress", caller.sdp, contentSDP())
			}
			started = true
			go func(ctx context.Context) {
				defer close(earlyDone)
				for {
					select {
					case <-ctx.Done():
						return
					case f := <-callee.leg.Audio():
						_ = caller.leg.Send(f)
					}
				}
			}(earlyCtx)
		}
		ringCtx, stopRing := context.WithCancel(ctx)
		if caller.answered.Load() {
			ringback(ringCtx, caller)
		} else if caller.srv != nil {
			_ = caller.srv.Respond(180, "Ringing", nil)
		}
		callee, err := p.dial(ctx, call, t)
		stopRing()
		stopEarly()
		if started {
			<-earlyDone
		}
		if err == nil {
			if err := caller.answer(); err != nil {
				call.logf("%v", err)
				callee.hangup(200, "OK")
				return "", nil
			}
			call.setState("answered")
			return p.bridge(call, caller, callee)
		}
		code = sipCode(err)
		if caller.ctx.Err() != nil {
			return "", nil
		}
		if !failover(code) {
			break
		}
		call.logf("trying the next trunk after %d", code)
	}
	call.setCode(code)
	if code < 400 {
		code = 503
	}
	// Do not pass the provider's auth challenge on to the caller.
	if code == 401 || code == 407 {
		code = 503
	}
	caller.hangup(code, "Call Failed")
	return "", nil
}

func (p *PBX) toQueue(call *Call, caller *party, name string) (string, *party) {
	q, ok := p.Store.Snapshot().Queues[name]
	if !ok {
		caller.hangup(404, "Not Found")
		return "", nil
	}
	if err := caller.answer(); err != nil {
		call.logf("%v", err)
		return "", nil
	}
	call.logf("waiting in queue %s", name)
	p.Bus.Publish("queue.joined", map[string]any{"queue": name, "call_id": call.Info().ID})

	ctx, cancel := context.WithTimeout(caller.ctx, time.Duration(q.MaxWait)*time.Second)
	defer cancel()
	musicCtx, stopMusic := context.WithCancel(ctx)
	musicDone := make(chan struct{})
	go func() {
		defer close(musicDone)
		music := p.holdMusic()
		for musicCtx.Err() == nil {
			if _, err := media.Play(musicCtx, caller.leg, music, false); err != nil {
				return
			}
		}
	}()
	quiet := func() { stopMusic(); <-musicDone }

	for ctx.Err() == nil {
		var free []string
		d := p.Store.Snapshot()
		for _, m := range q.Members {
			if m != caller.ext && !d.Extensions[m].DND && len(p.reg.bindings(m)) > 0 && !p.activeExtension(m) {
				free = append(free, m)
			}
		}
		if q.Strategy == "roundrobin" && len(free) > 0 {
			p.mu.Lock()
			i := p.rr[name]
			p.rr[name] = i + 1
			p.mu.Unlock()
			free = []string{free[i%len(free)]}
		}
		if len(free) > 0 {
			rctx, rcancel := context.WithTimeout(ctx, time.Duration(q.RingTimeout)*time.Second)
			agent, _ := p.ring(rctx, call, free)
			rcancel()
			if agent != nil {
				quiet()
				call.logf("queue %s: answered by %s", name, agent.label)
				return p.bridge(call, caller, agent)
			}
		}
		sleep(ctx, 1000)
	}
	quiet()
	if caller.ctx.Err() != nil {
		call.logf("caller left queue %s", name)
		return "", nil
	}
	call.logf("queue %s: maximum wait reached", name)
	return q.Fallback, caller
}

// Voicemail is one stored message.
type Voicemail struct {
	ID        string    `json:"id"`
	Extension string    `json:"extension"`
	From      string    `json:"from"`
	Time      time.Time `json:"time"`
	Seconds   int       `json:"seconds"`
}

var idRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

// VoicemailPath returns the recording of a message.
func (p *PBX) VoicemailPath(ext, id string) (string, error) {
	if _, ok := p.Store.Snapshot().Extensions[ext]; !ok || !idRe.MatchString(id) {
		return "", errors.New("no such message")
	}
	path := p.dataPath("voicemail", ext, id+".wav")
	_, err := os.Stat(path)
	return path, err
}

func (p *PBX) Voicemails(ext string) []Voicemail {
	out := []Voicemail{}
	if _, ok := p.Store.Snapshot().Extensions[ext]; !ok {
		return out
	}
	files, _ := filepath.Glob(p.dataPath("voicemail", ext, "*.json"))
	for _, f := range files {
		var v Voicemail
		if b, err := os.ReadFile(f); err == nil && json.Unmarshal(b, &v) == nil {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b Voicemail) int { return a.Time.Compare(b.Time) })
	return out
}

func (p *PBX) DeleteVoicemail(ext, id string) error {
	path, err := p.VoicemailPath(ext, id)
	if err != nil {
		return err
	}
	return errors.Join(os.Remove(path), os.Remove(strings.TrimSuffix(path, ".wav")+".json"))
}

func (p *PBX) saveVoicemail(ext, from string, pcm []int16) error {
	dir := p.dataPath("voicemail", ext)
	if err := mkdir(dir); err != nil {
		return err
	}
	v := Voicemail{ID: newID(), Extension: ext, From: from, Time: time.Now().UTC(), Seconds: len(pcm) / media.SampleRate}
	if err := media.WriteWAV(filepath.Join(dir, v.ID+".wav"), pcm); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, v.ID+".json"), b, 0o600); err != nil {
		return err
	}
	p.Bus.Publish("voicemail.new", v)
	return nil
}

func (p *PBX) toVoicemail(call *Call, caller *party, ext string) (string, *party) {
	if err := caller.answer(); err != nil {
		call.logf("%v", err)
		return "", nil
	}
	// A recorded greeting is used when data/greetings/<ext>.wav exists.
	greeting, err := media.ReadWAV(p.dataPath("greetings", ext+".wav"))
	if err != nil {
		greeting = append(media.Tone(200, 660), media.Tone(200, 550)...)
	}
	greeting = append(append(greeting, media.Silence(300)...), media.Tone(400, 1000)...)
	// The leading silence lets the media path settle before the greeting.
	if _, err := media.Play(caller.ctx, caller.leg, append(media.Silence(300), greeting...), false); err != nil {
		return "", nil
	}
	call.logf("recording voicemail for %s", ext)
	media.Drain(caller.leg)
	var pcm []int16
	max := 120 * media.SampleRate
	idle := time.NewTimer(10 * time.Second)
	defer idle.Stop()
record:
	for len(pcm) < max {
		select {
		case <-caller.ctx.Done():
			break record
		case <-idle.C:
			break record
		case d := <-caller.leg.DTMF():
			if d == '#' {
				break record
			}
		case f := <-caller.leg.Audio():
			pcm = append(pcm, f...)
			idle.Reset(10 * time.Second)
		}
	}
	if len(pcm) >= media.SampleRate {
		if err := p.saveVoicemail(ext, call.Info().From, pcm); err != nil {
			call.logf("voicemail not saved: %v", err)
		} else {
			call.logf("voicemail saved (%ds)", len(pcm)/media.SampleRate)
		}
	}
	caller.hangup(200, "OK")
	return "", nil
}

// toMailbox plays the caller's own messages: 7 deletes, # skips. One beep
// comes before each message and two low tones end the list.
func (p *PBX) toMailbox(call *Call, caller *party, ext string) (string, *party) {
	if err := caller.answer(); err != nil {
		call.logf("%v", err)
		return "", nil
	}
	sleep(caller.ctx, 500)
	for _, v := range p.Voicemails(ext) {
		path, err := p.VoicemailPath(ext, v.ID)
		if err != nil {
			continue
		}
		pcm, err := media.ReadWAV(path)
		if err != nil {
			call.logf("message %s: %v", v.ID, err)
			continue
		}
		media.Drain(caller.leg)
		audio := slices.Concat(media.Tone(200, 1000), media.Silence(300), pcm, media.Silence(2000))
		d, err := media.Play(caller.ctx, caller.leg, audio, true)
		if err != nil {
			return "", nil
		}
		if d == '7' {
			if err := p.DeleteVoicemail(ext, v.ID); err != nil {
				call.logf("delete failed: %v", err)
			} else {
				call.logf("message deleted by %s", ext)
			}
			_, _ = media.Play(caller.ctx, caller.leg, media.Tone(150, 400), false)
		}
	}
	end := fmt.Sprintf("end of mailbox %s", ext)
	call.logf("%s", end)
	_, _ = media.Play(caller.ctx, caller.leg, slices.Concat(media.Tone(200, 440), media.Silence(100), media.Tone(200, 440)), false)
	caller.hangup(200, "OK")
	return "", nil
}
