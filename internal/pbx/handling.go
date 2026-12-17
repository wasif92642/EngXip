package pbx

// Call handling: feature codes, ring groups, menus and opening hours.

import (
	"context"
	"strings"
	"time"

	"engxip/internal/media"
	"engxip/internal/store"
)

// featureCode maps the star codes an extension can dial to a destination.
//
//	*97        own voicemail
//	*78 / *79  do not disturb on / off
//	*72<n>     forward all calls to n
//	*73        cancel forwarding
//	*8         pick up any ringing call
//	**<ext>    pick up a call ringing at ext
//	*51 - *59  parking slots: transfer to one to park, dial it to retrieve
func featureCode(number, ext string) string {
	switch {
	case number == "*97":
		return "mailbox:" + ext
	case number == "*78":
		return "feature:dnd-on"
	case number == "*79":
		return "feature:dnd-off"
	case number == "*73":
		return "feature:forward-off"
	case strings.HasPrefix(number, "*72") && len(number) > 4:
		return "feature:forward-" + number[3:]
	case number == "*8":
		return "pickup:"
	case strings.HasPrefix(number, "**") && len(number) > 3:
		return "pickup:" + number[2:]
	case len(number) == 3 && strings.HasPrefix(number, "*5") && number[2] >= '1' && number[2] <= '9':
		return "slot:" + number[2:]
	}
	return ""
}

// toFeature changes a setting of the caller's extension and confirms with
// two rising beeps (accepted) or one low tone (refused).
func (p *PBX) toFeature(call *Call, caller *party, arg string) (string, *party) {
	if err := caller.answer(); err != nil {
		call.logf("%v", err)
		return "", nil
	}
	err := p.Store.Update(func(d *store.Data) error {
		e, ok := d.Extensions[caller.ext]
		if !ok {
			return errUnknownExtension
		}
		old := e
		switch {
		case arg == "dnd-on":
			e.DND = true
		case arg == "dnd-off":
			e.DND = false
		case arg == "forward-off":
			e.Forward = store.Forward{}
		default:
			e.Forward.Always = strings.TrimPrefix(arg, "forward-")
		}
		if err := e.Prepare(p.Cfg.SIP.Realm, &old); err != nil {
			return err
		}
		d.Extensions[caller.ext] = e
		return nil
	})
	tone := append(append(media.Tone(150, 600), media.Silence(80)...), media.Tone(150, 900)...)
	if err != nil {
		call.logf("feature code refused: %v", err)
		tone = media.Tone(600, 300)
	} else {
		call.logf("extension %s: %s", caller.ext, arg)
	}
	_, _ = media.Play(caller.ctx, caller.leg, append(media.Silence(300), append(tone, media.Silence(200)...)...), false)
	caller.hangup(200, "OK")
	return "", nil
}

// ringAndBridge rings extensions for the caller, allowing another phone to
// pick the call up. done is false when nobody answered.
func (p *PBX) ringAndBridge(call *Call, caller *party, exts []string, timeout int) (next string, keep *party, code int, done bool) {
	ctx, cancel := context.WithTimeout(caller.ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	stopPickup := p.offerPickup(call, exts)
	defer stopPickup()
	ringback(ctx, caller)

	type result struct {
		pt   *party
		code int
	}
	ch := make(chan result, 1)
	go func() {
		pt, code := p.ring(ctx, call, exts)
		ch <- result{pt, code}
	}()
	var callee *party
	select {
	case r := <-ch:
		callee, code = r.pt, r.code
	case picker := <-call.pickup:
		cancel()
		if r := <-ch; r.pt != nil { // answered at the same moment
			r.pt.hangup(200, "OK")
		}
		call.logf("picked up by %s", picker.label)
		callee = picker
	}
	cancel() // stops ringback
	if callee == nil {
		return "", caller, code, false
	}
	if err := caller.answer(); err != nil {
		call.logf("%v", err)
		callee.hangup(200, "OK")
		return "", nil, 0, true
	}
	call.setState("answered")
	next, keep = p.bridge(call, caller, callee)
	return next, keep, 0, true
}

// reachable drops members that asked not to be disturbed.
func (p *PBX) reachable(d store.Data, members []string, caller string) []string {
	var out []string
	for _, m := range members {
		if e, ok := d.Extensions[m]; ok && !e.DND && m != caller {
			out = append(out, m)
		}
	}
	return out
}

func (p *PBX) toGroup(call *Call, caller *party, name string) (string, *party) {
	d := p.Store.Snapshot()
	g, ok := d.RingGroups[name]
	if !ok {
		caller.hangup(404, "Not Found")
		return "", nil
	}
	next, keep, code, done := p.ringAndBridge(call, caller, p.reachable(d, g.Members, caller.ext), g.RingTimeout)
	if done || caller.ctx.Err() != nil {
		return next, keep
	}
	if g.Fallback != "" {
		call.logf("ring group %s did not answer (%d)", name, code)
		return g.Fallback, caller
	}
	call.setCode(code)
	caller.hangup(code, "Unavailable")
	return "", nil
}

func (p *PBX) toHours(call *Call, caller *party, name string) (string, *party) {
	h, ok := p.Store.Snapshot().Hours[name]
	if !ok {
		caller.hangup(404, "Not Found")
		return "", nil
	}
	if h.IsOpen(time.Now()) {
		call.logf("%s: open", name)
		return h.Open, caller
	}
	call.logf("%s: closed", name)
	return h.Closed, caller
}

// prompt loads an uploaded recording, or returns fallback.
func (p *PBX) prompt(name string, fallback []int16) []int16 {
	if name != "" {
		if pcm, err := media.ReadWAV(p.dataPath("prompts", name+".wav")); err == nil {
			return pcm
		}
	}
	return fallback
}

// holdMusic is data/prompts/moh.wav when present.
func (p *PBX) holdMusic() []int16 { return p.prompt("moh", media.HoldMusic()) }

// digit waits for one key.
func digit(ctx context.Context, leg media.Leg, wait time.Duration) (rune, bool) {
	select {
	case d := <-leg.DTMF():
		return d, true
	case <-time.After(wait):
	case <-ctx.Done():
	}
	return 0, false
}

func (p *PBX) toIVR(call *Call, caller *party, name string) (string, *party) {
	v, ok := p.Store.Snapshot().IVRs[name]
	if !ok {
		caller.hangup(404, "Not Found")
		return "", nil
	}
	if err := caller.answer(); err != nil {
		call.logf("%v", err)
		return "", nil
	}
	greeting := append(media.Silence(300), p.prompt(v.Prompt, append(media.Tone(200, 500), media.Tone(200, 700)...))...)
	media.Drain(caller.leg)
	for attempt := 0; attempt <= v.Retries && caller.ctx.Err() == nil; attempt++ {
		key, err := media.Play(caller.ctx, caller.leg, greeting, true)
		if err != nil {
			return "", nil
		}
		if key == 0 {
			var pressed bool
			if key, pressed = digit(caller.ctx, caller.leg, time.Duration(v.Timeout)*time.Second); !pressed {
				continue
			}
		}
		keys := string(key)
		if v.DirectDial {
			// Keep collecting while the keys could still be an extension.
			d := p.Store.Snapshot()
			for len(keys) < 15 && prefixOfExtension(d, keys) {
				next, pressed := digit(caller.ctx, caller.leg, 2*time.Second)
				if !pressed {
					break
				}
				keys += string(next)
			}
			if _, isExt := d.Extensions[keys]; isExt {
				call.logf("menu %s: dialled %s", name, keys)
				return "ext:" + keys, caller
			}
		}
		if dest, ok := v.Options[keys]; ok {
			call.logf("menu %s: key %s", name, keys)
			return dest, caller
		}
		call.logf("menu %s: invalid choice %q", name, keys)
		_, _ = media.Play(caller.ctx, caller.leg, media.Tone(400, 300), false)
	}
	if v.Fallback != "" && caller.ctx.Err() == nil {
		return v.Fallback, caller
	}
	caller.hangup(200, "OK")
	return "", nil
}

func prefixOfExtension(d store.Data, keys string) bool {
	for n := range d.Extensions {
		if len(n) > len(keys) && strings.HasPrefix(n, keys) {
			return true
		}
	}
	return false
}

// blocked reports whether calls from this number are refused.
func (p *PBX) blocked(number string) bool {
	for _, b := range p.Store.Snapshot().Blocked {
		if b.Matches(number) {
			return true
		}
	}
	return false
}
