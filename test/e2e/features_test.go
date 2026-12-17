package e2e

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"

	"engxip/internal/media"
	"engxip/internal/pbx"
)

// refer asks the PBX, inside an answered call, to transfer it.
func refer(t *testing.T, p *phone, c *testCall, referTo string) int {
	t.Helper()
	var target sip.Uri
	if c.srv != nil {
		target = c.srv.InviteRequest.Contact().Address
	} else {
		target = c.cli.InviteResponse.Contact().Address
	}
	req := sip.NewRequest(sip.REFER, target)
	req.AppendHeader(sip.NewHeader("Refer-To", referTo))
	contact := p.contact()
	req.AppendHeader(&contact)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var tx sip.ClientTransaction
	var err error
	if c.srv != nil {
		tx, err = c.srv.TransactionRequest(ctx, req)
	} else {
		tx, err = c.cli.TransactionRequest(ctx, req)
	}
	if err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-tx.Responses():
		return res.StatusCode
	case <-ctx.Done():
		t.Fatal("no answer to REFER")
		return 0
	}
}

func press(t *testing.T, c *testCall, keys string) {
	t.Helper()
	time.Sleep(600 * time.Millisecond)
	for _, k := range keys {
		if err := c.leg.SendDTMF(k); err != nil {
			t.Fatal(err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// talk checks audio both ways after the PBX has finished joining two calls.
func talk(t *testing.T, a, b *testCall) {
	t.Helper()
	time.Sleep(300 * time.Millisecond)
	media.Drain(a.leg)
	media.Drain(b.leg)
	hears(t, a.leg, b.leg)
	hears(t, b.leg, a.leg)
}

// featureDial dials a code the PBX answers, confirms and hangs up.
func featureDial(t *testing.T, p *phone, code string) {
	t.Helper()
	c, status := p.dial(code)
	if status != 200 {
		t.Fatalf("%s: status %d", code, status)
	}
	ended(t, c)
}

func TestMenuRingGroupAndBlockList(t *testing.T) {
	s := start(t)
	a := s.registered("1001", false)
	provider := newPhone(t, "127.0.0.2", "15550100", "x", s.sip)
	s.trunk("carrier", provider, "")
	s.call("POST", "/api/v1/ring-groups", `{"name":"sales","number":"600","members":["1001"]}`, 201)
	s.call("POST", "/api/v1/ivrs", `{"name":"main","number":"700","options":{"1":"group:sales"},"direct_dial":true,"timeout":3}`, 201)
	s.call("POST", "/api/v1/inbound-routes", `{"name":"in","number":"*","destination":"ivr:main"}`, 201)
	// A number can only mean one thing.
	s.call("POST", "/api/v1/ring-groups", `{"name":"other","number":"700","members":["1001"]}`, 400)
	s.call("PUT", "/api/v1/extensions/600", `{"password":"another-long-password"}`, 400)

	for _, keys := range []string{"1", "1001"} { // a menu option, then direct dial
		c, code := provider.dial("2000")
		if code != 200 {
			t.Fatalf("status %d", code)
		}
		press(t, c, keys)
		in := a.expectCall()
		talk(t, c, in)
		c.hangup(t)
		ended(t, in)
	}

	s.call("POST", "/api/v1/blocked", `{"name":"spam","number":"1555*"}`, 201)
	if _, code := provider.dial("2000"); code != 603 {
		t.Fatalf("blocked caller: status %d", code)
	}
}

func TestForwardingAndDoNotDisturb(t *testing.T) {
	s := start(t)
	a := s.registered("1001", false)
	b := s.registered("1002", false)
	c := s.registered("1003", false)

	featureDial(t, b, "*721003")
	out, code := a.dial("1002")
	if code != 200 {
		t.Fatalf("forwarded call: %d", code)
	}
	in := c.expectCall()
	talk(t, out, in)
	out.hangup(t)
	ended(t, in)

	featureDial(t, b, "*73")
	featureDial(t, b, "*78")
	if got := string(s.call("GET", "/api/v1/extensions/1002", "", 200)); !strings.Contains(got, `"dnd":true`) || strings.Contains(got, `"forward"`) {
		t.Fatalf("settings: %s", got)
	}
	// Do not disturb sends the caller to voicemail without ringing.
	out, code = a.dial("1002")
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	out.hangup(t)
	select {
	case <-b.incoming:
		t.Fatal("phone rang with do not disturb on")
	default:
	}
}

func TestIncomingCallIsNeverForwardedToATrunk(t *testing.T) {
	s := start(t)
	a := s.registered("1001", true)
	provider := newPhone(t, "127.0.0.2", "15550100", "x", s.sip)
	other := newPhone(t, "127.0.0.3", "carrier2", "x", s.sip)
	s.trunk("carrier", provider, "")
	s.trunk("second", other, "")
	s.call("POST", "/api/v1/outbound-routes", `{"name":"all","trunks":["second"]}`, 201)
	s.call("POST", "/api/v1/inbound-routes", `{"name":"in","trunk":"carrier","number":"*","destination":"ext:1001"}`, 201)
	s.call("PUT", "/api/v1/extensions/1001", `{"allow_outbound":true,"forward":{"always":"0015550199"}}`, 200)

	c, code := provider.dial("2000")
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	in := a.expectCall() // rings the extension instead
	select {
	case <-other.incoming:
		t.Fatal("an incoming call was relayed out on a trunk")
	case <-time.After(500 * time.Millisecond):
	}
	c.hangup(t)
	ended(t, in)
}

func TestForwardExternal(t *testing.T) {
	s := start(t)
	a := s.registered("1001", true)
	b := s.registered("1002", false)
	provider := newPhone(t, "127.0.0.2", "15550100", "x", s.sip)
	other := newPhone(t, "127.0.0.3", "carrier2", "x", s.sip)
	s.trunk("carrier", provider, "")
	s.trunk("second", other, "")
	s.call("POST", "/api/v1/outbound-routes", `{"name":"all","trunks":["second"]}`, 201)
	s.call("POST", "/api/v1/inbound-routes", `{"name":"in","trunk":"carrier","number":"*","destination":"ext:1001"}`, 201)
	// The option is meaningless without permission to call out.
	s.call("PUT", "/api/v1/extensions/1001", `{"forward_external":true}`, 400)
	s.call("PUT", "/api/v1/extensions/1001", `{"allow_outbound":true,"forward_external":true,"forward":{"always":"0015550199"}}`, 200)

	c, code := provider.dial("2000")
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	mobile := other.expectCall()
	if got := mobile.invite.Recipient.User; got != "0015550199" {
		t.Fatalf("dialled %q", got)
	}
	talk(t, c, mobile)
	c.hangup(t)
	ended(t, mobile)

	// It is only for incoming calls: a colleague who may not call out cannot
	// use it to reach an outside number.
	out, code := b.dial("1001")
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	in := a.expectCall()
	select {
	case <-other.incoming:
		t.Fatal("an extension without allow_outbound reached a trunk")
	case <-time.After(500 * time.Millisecond):
	}
	out.hangup(t)
	ended(t, in)
}

func TestParkRetrieveAndPickup(t *testing.T) {
	s := start(t)
	a := s.registered("1001", false)
	b := s.registered("1002", false)
	c := s.registered("1003", false)

	out, _ := a.dial("1002")
	in := b.expectCall()
	talk(t, out, in)
	if code := refer(t, b, in, "<sip:*51@127.0.0.1>"); code != 202 {
		t.Fatalf("park: %d", code)
	}
	ended(t, in)
	eventually(t, "parked call", func() bool { return strings.Contains(string(s.call("GET", "/api/v1/parking", "", 200)), `"slot":"1"`) })
	got, code := c.dial("*51")
	if code != 200 {
		t.Fatalf("retrieve: %d", code)
	}
	talk(t, out, got)
	out.hangup(t)
	ended(t, got)

	// 1002 rings but does not answer; 1003 picks the call up.
	b.ringOnly = true
	type result struct {
		c    *testCall
		code int
	}
	done := make(chan result, 1)
	go func() {
		c, code := a.dial("1002")
		done <- result{c, code}
	}()
	// Only this call ringing 1002 counts: "180" alone also matches port
	// numbers and the events of the parked call.
	eventually(t, "ringing", func() bool {
		for _, call := range s.pbx.Calls() {
			if call.To != "1002" || call.State != "ringing" {
				continue
			}
			for _, e := range call.Events {
				if strings.Contains(e.Text, "1002: 180") {
					return true
				}
			}
		}
		return false
	})
	picked, code := c.dial("**1002")
	if code != 200 {
		t.Fatalf("pickup: %d", code)
	}
	r := <-done
	if r.code != 200 {
		t.Fatalf("caller: %d", r.code)
	}
	talk(t, r.c, picked)
	r.c.hangup(t)
	ended(t, picked)
}

func TestAttendedTransfer(t *testing.T) {
	s := start(t)
	a := s.registered("1001", false)
	b := s.registered("1002", false)
	c := s.registered("1003", false)

	first, _ := a.dial("1002")
	atB := b.expectCall()
	consult, code := b.dial("1003")
	if code != 200 {
		t.Fatalf("consult: %d", code)
	}
	atC := c.expectCall()
	talk(t, consult, atC)

	fromTag, _ := consult.cli.InviteRequest.From().Params.Get("tag")
	toTag, _ := consult.cli.InviteResponse.To().Params.Get("tag")
	replaces := consult.cli.InviteRequest.CallID().Value() + ";to-tag=" + toTag + ";from-tag=" + fromTag
	referTo := "<sip:1003@127.0.0.1?Replaces=" + url.QueryEscape(replaces) + ">"

	// Somebody else cannot take over a call that is not theirs.
	if code := refer(t, c, atC, referTo); code != 481 {
		t.Fatalf("foreign Replaces: %d", code)
	}
	if code := refer(t, b, atB, referTo); code != 202 {
		t.Fatalf("attended transfer: %d", code)
	}
	ended(t, atB)
	ended(t, consult)
	talk(t, first, atC)
	first.hangup(t)
	ended(t, atC)
	eventually(t, "both calls recorded", func() bool { return len(s.pbx.History()) == 2 })
}

func TestConference(t *testing.T) {
	s := start(t)
	a := s.registered("1001", false)
	b := s.registered("1002", false)
	c := s.registered("1003", false)
	s.call("POST", "/api/v1/conferences", `{"name":"team","number":"800","pin":"4321"}`, 201)

	join := func(p *phone, pin string) *testCall {
		call, code := p.dial("800")
		if code != 200 {
			t.Fatalf("status %d", code)
		}
		press(t, call, pin)
		return call
	}
	x, y, z := join(a, "4321"), join(b, "4321"), join(c, "4321")
	talk(t, x, y)
	talk(t, x, z)
	x.hangup(t)
	talk(t, y, z)
	y.hangup(t)
	z.hangup(t)
	eventually(t, "calls to end", func() bool { return len(s.pbx.Calls()) == 0 })
}

func TestRecordingAndPrompts(t *testing.T) {
	s := start(t)
	a := s.registered("1001", false)
	b := s.registered("1002", false)

	out, _ := a.dial("1002")
	in := b.expectCall()
	var live []pbx.CallInfo
	if err := json.Unmarshal(s.call("GET", "/api/v1/calls", "", 200), &live); err != nil || len(live) != 1 {
		t.Fatalf("live calls: %v %v", live, err)
	}
	s.call("POST", "/api/v1/calls/"+live[0].ID+"/recording", "", 204)
	talk(t, out, in)
	time.Sleep(time.Second)
	out.hangup(t)
	ended(t, in)

	var recs []pbx.Recording
	eventually(t, "recording", func() bool {
		return json.Unmarshal(s.call("GET", "/api/v1/recordings", "", 200), &recs) == nil && len(recs) == 1
	})
	wav := s.call("GET", "/api/v1/recordings/"+recs[0].ID+"/audio", "", 200)
	if len(wav) < 44+32000 || binary.LittleEndian.Uint16(wav[22:]) != 2 {
		t.Fatalf("want at least 1s of stereo, got %d bytes", len(wav))
	}
	samples := media.Samples(wav[44:])
	var side [2][]int16
	for i, v := range samples {
		side[i%2] = append(side[i%2], v)
	}
	for n, pcm := range side {
		heard := false
		for i := 0; i+800 <= len(pcm); i += 800 {
			heard = heard || loud(pcm[i:i+800])
		}
		if !heard {
			t.Errorf("channel %d is silent", n)
		}
	}
	s.call("DELETE", "/api/v1/recordings/"+recs[0].ID, "", 204)

	// Uploaded audio must be playable.
	var good bytes.Buffer
	good.Write(wav[:22])
	good.Write([]byte{1, 0}) // mono
	good.Write(wav[24:44])
	good.Write(media.Bytes(media.Tone(200, 500)))
	mono := good.Bytes()
	binary.LittleEndian.PutUint32(mono[28:], 16000)
	binary.LittleEndian.PutUint16(mono[32:], 2)
	binary.LittleEndian.PutUint32(mono[40:], uint32(len(mono)-44))
	s.call("PUT", "/api/v1/prompts/welcome", string(mono), 204)
	s.call("PUT", "/api/v1/extensions/1001/greeting", string(mono), 204)
	s.call("PUT", "/api/v1/prompts/bad", "not audio", 400)
	if got := string(s.call("GET", "/api/v1/prompts", "", 200)); strings.TrimSpace(got) != `["welcome"]` {
		t.Fatalf("prompts: %s", got)
	}
}
