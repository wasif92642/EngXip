package pbx

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/emiago/sipgo/sip"

	"engxip/internal/media"
	"engxip/internal/store"
)

// onInvite handles a new call. It blocks for the lifetime of the call.
func (p *PBX) onInvite(req *sip.Request, tx sip.ServerTransaction) {
	if to := req.To(); to != nil {
		if tag, _ := to.Params.Get("tag"); tag != "" {
			p.onUpdate(req, tx) // re-INVITE: hold, resume, session refresh
			return
		}
	}
	from, to := req.From(), req.To()
	if from == nil || to == nil || req.CallID() == nil {
		respond(tx, req, 400, "Bad Request")
		return
	}
	number := req.Recipient.User
	if number == "" {
		number = to.Address.User
	}

	// Who is calling? A known trunk address, otherwise an extension that must
	// prove its password. Anything else is refused.
	var ext *store.Extension
	trunk, fromTrunk := p.trunks.match(hostOf(req.Source()), number)
	if !fromTrunk {
		e, ok := p.reg.authenticate(req, tx, true)
		if !ok {
			return
		}
		ext = &e
	}

	transport := strings.ToUpper(req.Transport())
	rewrite := transport == "WS" || transport == "WSS" || !fromTrunk || trunk.NAT
	dlg, err := p.dialogUA(transport, req.Source(), rewrite).ReadInvite(req, tx)
	if err != nil {
		slog.Warn("bad INVITE", "from", req.Source(), "err", err)
		respond(tx, req, 400, "Bad Request")
		return
	}
	_ = dlg.Respond(100, "Trying", nil)

	direction, label := "internal", from.Address.User
	if fromTrunk {
		direction, label = "inbound", "trunk:"+trunk.Name
		number = trunk.InboundAddPrefix + strings.TrimPrefix(number, trunk.InboundStripPrefix)
	}
	dest := p.resolve(number, ext, trunk.Name)
	if strings.HasPrefix(dest, "trunk:") {
		direction = "outbound"
	}
	call := p.newCall(from.Address.User, number, direction)
	defer call.finish()
	call.logf("INVITE from %s (%s %s) to %s", label, transport, req.Source(), number)

	reject := func(code int, reason, why string) {
		call.setCode(code)
		call.logf("rejected %d %s: %s", code, reason, why)
		_ = dlg.Respond(code, reason, nil)
	}
	leg, sdp, err := p.answerMedia(req, trunk, fromTrunk)
	if err != nil {
		reject(488, "Not Acceptable Here", err.Error())
		return
	}
	ctx, cancel := context.WithCancel(dlg.Context())
	caller := &party{label: label, leg: leg, sipID: req.CallID().Value(), srv: dlg, ctx: ctx, cancel: cancel, sdp: sdp}
	if ext != nil {
		caller.ext = ext.Number
	} else {
		caller.trunk, caller.dtmfInfo = trunk.Name, trunk.DTMF == "info"
	}
	call.addParty(caller)
	context.AfterFunc(call.ctx, func() { caller.hangup(487, "Request Terminated") })

	if fromTrunk && p.blocked(from.Address.User) {
		reject(603, "Decline", "caller "+from.Address.User+" is on the blocked list")
		caller.cancel()
		return
	}
	if dest == "" {
		reject(404, "Not Found", "no extension, queue or route matches "+number)
		caller.cancel()
		return
	}
	p.run(call, caller, dest)
}

// answerMedia builds our side of the audio for an inbound INVITE.
func (p *PBX) answerMedia(req *sip.Request, trunk store.Trunk, fromTrunk bool) (media.Leg, []byte, error) {
	desc, err := media.ParseSDP(req.Body())
	if err != nil {
		return nil, nil, err
	}
	if desc.WebRTC {
		leg, err := p.newWebRTC()
		if err != nil {
			return nil, nil, err
		}
		sdp, err := leg.Answer(req.Body())
		if err != nil {
			leg.Close()
			return nil, nil, err
		}
		return leg, sdp, nil
	}
	leg, err := p.newRTP(req.Source())
	if err != nil {
		return nil, nil, err
	}
	var codecs []string
	if fromTrunk {
		codecs = trunk.Codecs
	}
	sdp, err := leg.Answer(desc, codecs, fromTrunk && trunk.SRTP)
	if err != nil {
		leg.Close()
		return nil, nil, err
	}
	return leg, sdp, nil
}

// match looks up the dialog a request inside a call belongs to.
func (p *PBX) match(req *sip.Request) *party {
	if req.CallID() == nil {
		return nil
	}
	return p.partyByID(req.CallID().Value())
}

// fromPeer checks the request carries the dialog's tags, so that knowing a
// Call-ID alone is not enough to control somebody's call.
func (pt *party) fromPeer(req *sip.Request) bool {
	if pt.srv != nil {
		id, err := sip.DialogIDFromRequestUAS(req)
		return err == nil && id == pt.srv.ID
	}
	id, err := sip.DialogIDFromRequestUAC(req)
	return err == nil && pt.cli != nil && id == pt.cli.ID
}

func (p *PBX) onAck(req *sip.Request, tx sip.ServerTransaction) {
	if pt := p.match(req); pt != nil && pt.srv != nil {
		if err := pt.srv.ReadAck(req, tx); err != nil {
			slog.Debug("ACK", "err", err) // normal for a re-INVITE
		}
	}
}

func (p *PBX) onBye(req *sip.Request, tx sip.ServerTransaction) {
	pt := p.match(req)
	if pt == nil || !pt.fromPeer(req) {
		respond(tx, req, 481, "Call/Transaction Does Not Exist")
		return
	}
	var err error
	if pt.srv != nil {
		err = pt.srv.ReadBye(req, tx)
	} else {
		err = pt.cli.ReadBye(req, tx)
	}
	if err != nil {
		slog.Debug("BYE", "err", err)
		respond(tx, req, 200, "OK")
	}
	pt.call.logf("%s hung up", pt.label)
	pt.cancel()
}

func (p *PBX) onCancel(req *sip.Request, tx sip.ServerTransaction) {
	// Matching CANCELs are handled by the transaction layer.
	respond(tx, req, 481, "Call/Transaction Does Not Exist")
}

func (p *PBX) onOptions(req *sip.Request, tx sip.ServerTransaction) {
	respond(tx, req, 200, "OK", sip.NewHeader("Allow", "INVITE, ACK, CANCEL, BYE, OPTIONS, REGISTER, INFO, UPDATE, REFER, NOTIFY"))
}

// onUpdate handles re-INVITE and UPDATE.
func (p *PBX) onUpdate(req *sip.Request, tx sip.ServerTransaction) {
	pt := p.match(req)
	if pt == nil || !pt.fromPeer(req) {
		respond(tx, req, 481, "Call/Transaction Does Not Exist")
		return
	}
	sdp := pt.sdp
	if len(req.Body()) > 0 {
		desc, err := media.ParseSDP(req.Body())
		if err != nil {
			respond(tx, req, 488, "Not Acceptable Here")
			return
		}
		switch leg := pt.leg.(type) {
		case *media.RTPLeg:
			sdp, err = leg.Answer(desc, nil, false)
		case *media.WebRTCLeg:
			sdp, err = leg.Answer(req.Body())
		}
		if err != nil {
			respond(tx, req, 488, "Not Acceptable Here")
			return
		}
		pt.sdp = sdp
		p.setHold(pt, onHold(desc))
	}
	res := sip.NewResponseFromRequest(req, 200, "OK", nil)
	if req.IsInvite() || len(req.Body()) > 0 {
		res.SetBody(sdp)
		res.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	}
	contact := p.contact(strings.ToUpper(req.Transport()), req.Source())
	res.AppendHeader(&contact)
	if err := tx.Respond(res); err != nil {
		slog.Warn("re-INVITE reply failed", "err", err)
	}
}

// onHold reports whether an SDP offer puts the call on hold.
func onHold(d media.Description) bool {
	if d.Direction == "sendonly" || d.Direction == "inactive" {
		return true
	}
	// Old phones signal hold with a zero address. Browsers send that address
	// all the time, because ICE carries the real one.
	return !d.WebRTC && d.IP == "0.0.0.0"
}

// setHold plays music to the other side while pt has the call on hold.
func (p *PBX) setHold(pt *party, held bool) {
	if pt.held.Swap(held) == held {
		return
	}
	if !held {
		pt.call.logf("%s resumed", pt.label)
		return
	}
	pt.call.logf("%s put the call on hold", pt.label)
	other := pt.peer.Load()
	if other == nil {
		return
	}
	go func() {
		music := p.holdMusic()
		ctx, cancel := context.WithCancel(other.ctx)
		defer cancel()
		go func() {
			for pt.held.Load() && ctx.Err() == nil {
				if !sleep(ctx, 100) {
					return
				}
			}
			cancel()
		}()
		for ctx.Err() == nil {
			if _, err := media.Play(ctx, other.leg, music, false); err != nil {
				return
			}
		}
	}()
}

// onInfo accepts DTMF sent as SIP INFO.
func (p *PBX) onInfo(req *sip.Request, tx sip.ServerTransaction) {
	pt := p.match(req)
	if pt == nil || !pt.fromPeer(req) {
		respond(tx, req, 481, "Call/Transaction Does Not Exist")
		return
	}
	for _, line := range strings.Split(string(req.Body()), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if ok && strings.EqualFold(strings.TrimSpace(k), "Signal") {
			if d := strings.ToUpper(strings.TrimSpace(v)); len(d) == 1 {
				pt.leg.InjectDTMF(rune(d[0]))
			}
		}
	}
	respond(tx, req, 200, "OK")
}

// onRefer performs a blind transfer asked for by an extension.
func (p *PBX) onRefer(req *sip.Request, tx sip.ServerTransaction) {
	pt := p.match(req)
	if pt == nil || !pt.fromPeer(req) {
		respond(tx, req, 481, "Call/Transaction Does Not Exist")
		return
	}
	ext, ok := p.Store.Snapshot().Extensions[pt.ext]
	h := req.GetHeader("Refer-To")
	if !ok || h == nil || req.Contact() == nil {
		respond(tx, req, 403, "Forbidden")
		return
	}
	var uri sip.Uri
	raw := strings.Trim(strings.TrimSpace(h.Value()), "<>")
	if strings.Contains(raw, "Replaces=") {
		p.attendedTransfer(req, tx, pt, raw)
		return
	}
	if err := sip.ParseUri(raw, &uri); err != nil {
		respond(tx, req, 400, "Bad Request")
		return
	}
	dest := p.resolve(uri.User, &ext, "")
	if dest == "" || pt.peer.Load() == nil {
		respond(tx, req, 404, "Not Found")
		return
	}
	switch kind, arg, _ := strings.Cut(dest, ":"); kind {
	case "slot": // transferring to a parking slot parks the call
		dest = "park:" + arg + ":" + pt.ext
	case "feature", "mailbox", "pickup":
		// These act for whoever dials them, which would be the other party.
		respond(tx, req, 403, "Cannot Transfer To A Feature Code")
		return
	}
	respond(tx, req, 202, "Accepted")
	p.acceptRefer(req, pt)
	pt.call.logf("%s transferred the call to %s", pt.label, uri.User)
	select {
	case pt.current().transfer <- transferReq{by: pt, dest: dest}:
	default:
	}
}

// acceptRefer tells the phone the transfer is under way (RFC 3515).
func (p *PBX) acceptRefer(req *sip.Request, pt *party) {
	notify := sip.NewRequest(sip.NOTIFY, req.Contact().Address)
	notify.AppendHeader(sip.NewHeader("Event", "refer"))
	notify.AppendHeader(sip.NewHeader("Subscription-State", "terminated;reason=noresource"))
	notify.AppendHeader(sip.NewHeader("Content-Type", "message/sipfrag"))
	notify.SetBody([]byte("SIP/2.0 200 OK\r\n"))
	notify.SetDestination(req.Source())
	ctx, cancel := context.WithTimeout(pt.ctx, 3*time.Second)
	defer cancel()
	var err error
	if pt.srv != nil {
		_, err = pt.srv.TransactionRequest(ctx, notify)
	} else {
		_, err = pt.cli.TransactionRequest(ctx, notify)
	}
	if err != nil {
		slog.Debug("NOTIFY", "err", err)
	}
}
