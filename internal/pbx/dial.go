package pbx

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"

	"engxip/internal/media"
	"engxip/internal/store"
)

// target is one place to send an INVITE: a registered device or a trunk.
type target struct {
	label    string
	ext      string
	trunk    *store.Trunk
	uri      sip.Uri
	dest     string
	tp       string // UDP, TCP, TLS, WS, WSS
	from     sip.Uri
	fromName string
	headers  []sip.Header
	// early is called once if the far end sends audio before answering.
	early func(*party)
	// responded limits how long to wait for the first reply (failover).
	responded time.Duration
}

type dialError struct {
	code int
	err  error
}

func (e *dialError) Error() string { return e.err.Error() }

func sipCode(err error) int {
	var d *dialError
	if errors.As(err, &d) {
		return d.code
	}
	return 500
}

// dial calls a target and returns once it answered. Cancelling ctx sends
// CANCEL.
func (p *PBX) dial(ctx context.Context, call *Call, t target) (*party, error) {
	var (
		leg   media.Leg
		offer []byte
		apply func([]byte) error
		err   error
	)
	if t.tp == "WS" || t.tp == "WSS" {
		w, e := p.newWebRTC()
		if e != nil {
			return nil, e
		}
		leg, apply = w, w.SetAnswer
		offer, err = w.Offer()
	} else {
		r, e := p.newRTP(t.dest)
		if e != nil {
			return nil, e
		}
		var codecs []string
		secure := false
		if t.trunk != nil {
			codecs, secure = t.trunk.Codecs, t.trunk.SRTP
		}
		leg, offer = r, r.Offer(codecs, secure)
		apply = func(body []byte) error {
			d, err := media.ParseSDP(body)
			if err != nil {
				return err
			}
			return r.SetAnswer(d)
		}
	}
	if err != nil {
		leg.Close()
		return nil, err
	}

	req := sip.NewRequest(sip.INVITE, t.uri)
	req.SetTransport(t.tp)
	req.SetDestination(t.dest)
	if t.tp == "UDP" {
		req.Laddr = p.udpAddr
	}
	from := &sip.FromHeader{DisplayName: t.fromName, Address: t.from, Params: sip.NewParams()}
	from.Params.Add("tag", newID())
	callID := sip.CallIDHeader(newID() + newID() + "@engxip")
	req.AppendHeader(from)
	req.AppendHeader(&callID)
	for _, h := range t.headers {
		req.AppendHeader(h)
	}
	req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	req.SetBody(offer)

	rewrite := t.trunk == nil || t.trunk.NAT
	pctx, pcancel := context.WithCancel(context.Background())
	pt := &party{label: t.label, ext: t.ext, leg: leg, sipID: callID.Value(), ctx: pctx, cancel: pcancel, sdp: offer}
	if t.trunk != nil {
		pt.trunk, pt.dtmfInfo = t.trunk.Name, t.trunk.DTMF == "info"
	}

	wctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var firstReply *time.Timer
	if t.responded > 0 {
		firstReply = time.AfterFunc(t.responded, func() { stop(sipgo.WaitAnswerForceCancelErr) })
		defer firstReply.Stop()
	}

	dlg, err := p.dialogUA(t.tp, t.dest, rewrite).WriteInvite(wctx, req)
	if err != nil {
		pcancel()
		leg.Close()
		return nil, &dialError{0, fmt.Errorf("send INVITE: %w", err)}
	}
	pt.cli = dlg
	call.addParty(pt)
	call.logf("calling %s (%s %s)", t.label, t.tp, t.dest)

	opts := sipgo.AnswerOptions{OnResponse: func(res *sip.Response) error {
		if firstReply != nil {
			firstReply.Stop()
		}
		if res.IsProvisional() && res.StatusCode != 100 {
			call.logf("%s: %d %s", t.label, res.StatusCode, res.Reason)
			if res.StatusCode == 183 && len(res.Body()) > 0 && t.early != nil {
				if err := apply(res.Body()); err == nil {
					t.early(pt)
					t.early = nil
				}
			}
		}
		return nil
	}}
	if t.trunk != nil && t.trunk.Password != "" {
		opts.Username, opts.Password = t.trunk.AuthUsername, t.trunk.Password
		if opts.Username == "" {
			opts.Username = t.trunk.Username
		}
	}

	abort := func(code int, err error) (*party, error) {
		pt.cancel()
		dlg.Close()
		leg.Close()
		return nil, &dialError{code, err}
	}
	if err := dlg.WaitAnswer(wctx, opts); err != nil {
		var resp *sipgo.ErrDialogResponse
		switch {
		case errors.As(err, &resp):
			call.logf("%s: %d %s", t.label, resp.Res.StatusCode, resp.Res.Reason)
			return abort(resp.Res.StatusCode, err)
		case ctx.Err() != nil:
			call.logf("%s: cancelled", t.label)
			return abort(487, err)
		default:
			call.logf("%s: no answer (%v)", t.label, err)
			return abort(408, err)
		}
	}
	// The dialog context ends on BYE.
	context.AfterFunc(dlg.Context(), pt.cancel)
	answerErr := apply(dlg.InviteResponse.Body())
	ackCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := dlg.Ack(ackCtx); err != nil {
		return abort(500, fmt.Errorf("ACK: %w", err))
	}
	pt.answered.Store(true)
	if answerErr != nil {
		call.logf("%s: unusable answer: %v", t.label, answerErr)
		pt.hangup(488, "Not Acceptable Here")
		return nil, &dialError{488, answerErr}
	}
	if ctx.Err() != nil { // answered just as we gave up
		pt.hangup(487, "Request Terminated")
		return nil, &dialError{487, ctx.Err()}
	}
	call.logf("%s answered", t.label)
	context.AfterFunc(call.ctx, func() { pt.hangup(480, "Temporarily Unavailable") })
	return pt, nil
}

func (p *PBX) deviceTargets(call *Call, ext string) []target {
	info := call.Info()
	var out []target
	for _, b := range p.reg.bindings(ext) {
		host := p.localIP(b.Source)
		out = append(out, target{
			label: ext, ext: ext, uri: b.uri, dest: b.Source, tp: b.Transport,
			from: sip.Uri{Scheme: "sip", User: info.From, Host: host},
		})
	}
	return out
}

// ring dials all devices of the extensions at once; the first answer wins.
func (p *PBX) ring(ctx context.Context, call *Call, exts []string) (*party, int) {
	var targets []target
	for _, e := range exts {
		targets = append(targets, p.deviceTargets(call, e)...)
	}
	if len(targets) == 0 {
		return nil, 480
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		pt  *party
		err error
	}
	ch := make(chan result)
	for _, t := range targets {
		go func() {
			pt, err := p.dial(ctx, call, t)
			ch <- result{pt, err}
		}()
	}
	var winner *party
	code := 480
	for range targets {
		r := <-ch
		switch {
		case r.err != nil:
			if c := sipCode(r.err); c != 487 {
				code = c
			}
		case winner == nil:
			winner = r.pt
			cancel()
		default:
			go r.pt.hangup(487, "Request Terminated")
		}
	}
	return winner, code
}

// trunkTargets prepares the failover list for an outbound number.
func (p *PBX) trunkTargets(call *Call, number string) []target {
	d := p.Store.Snapshot()
	route, ok := matchOutbound(d.Outbound, number)
	if !ok {
		return nil
	}
	dialled := route.Prepend + number[route.Strip:]
	info := call.Info()
	var active map[string]int // counted only if a trunk has a channel limit
	var out []target
	for _, name := range route.Trunks {
		t, ok := d.Trunks[name]
		if !ok || t.Disabled {
			continue
		}
		if t.MaxChannels > 0 {
			// Counting looks at every live dialog, so only when it matters.
			if active == nil {
				active = p.activeByTrunk()
			}
			if active[name] >= t.MaxChannels {
				call.logf("trunk %s is at its channel limit", name)
				continue
			}
		}
		cid := t.CallerID
		if cid == "" {
			cid = info.From
			if cid == "app" {
				cid = t.Username
			}
		}
		domain := t.FromDomain
		if domain == "" {
			domain = t.Host
		}
		// Providers that authenticate accounts usually require From to be the
		// account; the caller ID then travels in PAI or RPID.
		user := t.FromUser
		if user == "" {
			user = t.Username
		}
		if user == "" || (t.CallerID != "" && t.FromUser == "" && !t.SendPAI && !t.SendRPID) {
			user = cid
		}
		var headers []sip.Header
		identity := fmt.Sprintf("<sip:%s@%s>", cid, domain)
		if t.SendPAI {
			headers = append(headers, sip.NewHeader("P-Asserted-Identity", identity))
		}
		if t.SendRPID {
			headers = append(headers, sip.NewHeader("Remote-Party-ID", identity+";party=calling;screen=yes;privacy=off"))
		}
		for k, v := range t.Headers {
			headers = append(headers, sip.NewHeader(k, v))
		}
		req := p.trunks.request(sip.INVITE, t, trunkURI(t, dialled))
		out = append(out, target{
			label: "trunk:" + name, trunk: &t, uri: req.Recipient, dest: req.Destination(), tp: strings.ToUpper(t.Transport),
			from: sip.Uri{Scheme: "sip", User: user, Host: domain}, fromName: cid,
			headers: headers, responded: 8 * time.Second,
		})
	}
	return out
}

// failover reports whether another trunk is worth trying after this status.
func failover(code int) bool {
	switch code {
	case 0, 401, 403, 407, 408, 488, 500, 502, 503, 504:
		return true
	}
	return false
}
