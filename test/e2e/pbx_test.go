package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/emiago/sipgo/sip"

	engxipapi "engxip/api"
	"engxip/internal/api"
	"engxip/internal/config"
	"engxip/internal/events"
	"engxip/internal/media"
	"engxip/internal/pbx"
	"engxip/internal/store"
	"engxip/web"
)

const (
	key  = "test-api-key-0123456789"
	pass = "correct-horse-battery"
)

type system struct {
	t    *testing.T
	pbx  *pbx.PBX
	sip  string
	http *httptest.Server
}

func start(t *testing.T) *system {
	t.Helper()
	cfg := config.Default()
	port := freePort(t, "0.0.0.0")
	cfg.SIP.UDP = fmt.Sprintf("0.0.0.0:%d", port)
	cfg.SIP.TCP, cfg.SIP.WS = "", ""
	cfg.DataDir = t.TempDir()
	cfg.API.Key = key
	cfg.AppTimeout = 5
	st, err := store.Open(cfg.DataDir + "/state.json")
	if err != nil {
		t.Fatal(err)
	}
	p := pbx.New(cfg, st, events.New())
	ctx, cancel := context.WithCancel(context.Background())
	if err := p.Start(ctx); err != nil {
		t.Fatal(err)
	}
	site, err := fs.Sub(web.Files, "static")
	if err != nil {
		t.Fatal(err)
	}
	s := &system{t: t, pbx: p, sip: fmt.Sprintf("127.0.0.1:%d", port), http: httptest.NewServer(api.Handler(p, key, site, engxipapi.OpenAPI))}
	t.Cleanup(func() {
		for _, c := range p.Calls() {
			p.Hangup(c.ID)
		}
		time.Sleep(200 * time.Millisecond)
		s.http.Close()
		cancel()
	})
	return s
}

func (s *system) call(method, path, body string, want int) []byte {
	s.t.Helper()
	req, err := http.NewRequest(method, s.http.URL+path, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != want {
		s.t.Fatalf("%s %s: status %d, want %d: %s", method, path, res.StatusCode, want, b)
	}
	return b
}

func (s *system) extension(number string, outbound bool) *phone {
	s.t.Helper()
	s.call("PUT", "/api/v1/extensions/"+number, fmt.Sprintf(`{"password":%q,"voicemail":true,"allow_outbound":%v,"ring_timeout":5}`, pass, outbound), 200)
	return newPhone(s.t, "127.0.0.1", number, pass, s.sip)
}

func (s *system) registered(number string, outbound bool) *phone {
	s.t.Helper()
	p := s.extension(number, outbound)
	if code, err := p.register(pass); code != 200 {
		s.t.Fatalf("register %s: %d %v", number, code, err)
	}
	return p
}

func (s *system) trunk(name string, p *phone, extra string) {
	s.t.Helper()
	s.call("PUT", "/api/v1/trunks/"+name, fmt.Sprintf(`{"host":%q,"port":%d%s}`, p.ip, p.port, extra), 200)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 100 {
		if ok() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("timed out waiting for " + what)
}

func TestAPIRequiresKeyAndHidesSecrets(t *testing.T) {
	s := start(t)
	res, err := http.Get(s.http.URL + "/api/v1/extensions")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 401 {
		t.Fatalf("status %d without a key", res.StatusCode)
	}
	s.extension("1001", false)
	s.call("PUT", "/api/v1/trunks/x", `{"host":"192.0.2.1","username":"u","password":"trunk-secret"}`, 200)
	out := string(s.call("GET", "/api/v1/extensions", "", 200)) + string(s.call("GET", "/api/v1/trunks", "", 200))
	if strings.Contains(out, "ha1") || strings.Contains(out, "trunk-secret") || strings.Contains(out, pass) {
		t.Fatalf("secrets in API output: %s", out)
	}
	s.call("PUT", "/api/v1/extensions/1002", `{"password":"short"}`, 400)
	s.call("PUT", "/api/v1/trunks/x", `{"host":"192.0.2.1","regster":true}`, 400)
	s.call("POST", "/api/v1/inbound-routes", `{"name":"bad","number":"*","destination":"trunk:x"}`, 400)
}

func TestExtensionToExtension(t *testing.T) {
	s := start(t)
	a, b := s.registered("1001", false), s.registered("1002", false)

	out, code := a.dial("1002")
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	in := b.expectCall()
	hears(t, out.leg, in.leg)
	hears(t, in.leg, out.leg)

	var live []pbx.CallInfo
	if err := json.Unmarshal(s.call("GET", "/api/v1/calls", "", 200), &live); err != nil || len(live) != 1 {
		t.Fatalf("live calls: %v %v", live, err)
	}
	time.Sleep(2 * time.Second)
	out.hangup(t)
	ended(t, in)
	eventually(t, "call record", func() bool { return len(s.pbx.History()) == 1 })

	rec := s.pbx.History()[0]
	if rec.Answered == nil || len(rec.Legs) != 2 || len(rec.Diagnosis) != 0 {
		t.Fatalf("record: %+v", rec)
	}
	ladder := string(s.call("GET", "/api/v1/calls/"+rec.ID+"/ladder", "", 200))
	for _, want := range []string{"INVITE", "200 OK", "ACK", "BYE"} {
		if !strings.Contains(ladder, want) {
			t.Fatalf("ladder lacks %s:\n%s", want, ladder)
		}
	}
	trace := string(s.call("GET", "/api/v1/calls/"+rec.ID+"/trace", "", 200))
	if strings.Contains(trace, `response=\"`) && !strings.Contains(trace, `response=\"***`) {
		t.Fatal("digest response not redacted")
	}
}

func TestAuthenticationAndTollFraud(t *testing.T) {
	s := start(t)
	a := s.extension("1001", false)
	if code, _ := a.register("wrong-password-123"); code == 200 {
		t.Fatal("registered with a wrong password")
	}
	provider := newPhone(t, "127.0.0.2", "provider", "x", s.sip)
	s.trunk("carrier", provider, "")
	s.call("POST", "/api/v1/outbound-routes", `{"name":"all","trunks":["carrier"]}`, 201)

	// An extension without allow_outbound cannot call out.
	if _, code := a.dial("0015550100"); code != 404 {
		t.Fatalf("outbound without permission: %d", code)
	}
	// A stranger cannot call at all.
	stranger := newPhone(t, "127.0.0.1", "9999", "nope-nope-nope", s.sip)
	if _, code := stranger.dial("1001"); code == 200 {
		t.Fatal("unauthenticated call accepted")
	}
	// A trunk call is never relayed back out.
	eventually(t, "trunk address", func() bool { return len(s.pbx.TrunkStatuses()) == 1 })
	if _, code := provider.dial("0015550100"); code != 404 {
		t.Fatalf("trunk-to-trunk relay: %d", code)
	}
}

func TestIPTrunkInbound(t *testing.T) {
	s := start(t)
	b := s.registered("1002", false)
	provider := newPhone(t, "127.0.0.2", "15550100", "x", s.sip)
	s.trunk("carrier", provider, `,"inbound_strip_prefix":"+44"`)
	s.call("POST", "/api/v1/inbound-routes", `{"name":"main","trunk":"carrier","number":"2000","destination":"ext:1002"}`, 201)

	out, code := provider.dial("+442000")
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	in := b.expectCall()
	hears(t, out.leg, in.leg)
	in.hangup(t)
	ended(t, out)
}

func TestCredentialTrunkRegistersAndCallsOut(t *testing.T) {
	s := start(t)
	a := s.registered("1001", true)
	provider := newPhone(t, "127.0.0.2", "acct42", "s3cret-pass", s.sip)
	provider.requireAuth = true
	s.trunk("carrier", provider, `,"username":"acct42","password":"s3cret-pass","register":true,"qualify":true,"caller_id":"15550100","send_pai":true,"headers":{"X-Account":"42"}`)
	s.call("POST", "/api/v1/outbound-routes", `{"name":"intl","prefix":"00","strip":2,"prepend":"+","trunks":["carrier"]}`, 201)

	select {
	case <-provider.registered:
	case <-time.After(5 * time.Second):
		t.Fatal("trunk did not register")
	}
	eventually(t, "trunk status", func() bool {
		st := s.pbx.TrunkStatuses()
		return len(st) == 1 && st[0].Registered != nil && *st[0].Registered && st[0].Reachable != nil && *st[0].Reachable
	})

	out, code := a.dial("004420000000")
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	in := provider.expectCall()
	if got := in.invite.Recipient.User; got != "+4420000000" {
		t.Errorf("dialled %q", got)
	}
	if h := in.invite.GetHeader("P-Asserted-Identity"); h == nil || !strings.Contains(h.Value(), "15550100") {
		t.Errorf("P-Asserted-Identity: %v", h)
	}
	if h := in.invite.GetHeader("X-Account"); h == nil || h.Value() != "42" {
		t.Errorf("custom header: %v", h)
	}
	if got := in.invite.From().Address.User; got != "acct42" {
		t.Errorf("From user %q", got)
	}
	hears(t, out.leg, in.leg)
	hears(t, in.leg, out.leg)
	out.hangup(t)
	ended(t, in)
}

func TestWrongTrunkPasswordIsExplained(t *testing.T) {
	s := start(t)
	provider := newPhone(t, "127.0.0.2", "acct42", "right-password", s.sip)
	s.trunk("carrier", provider, `,"username":"acct42","password":"wrong-password","register":true`)
	eventually(t, "trunk error", func() bool {
		st := s.pbx.TrunkStatuses()
		return len(st) == 1 && st[0].LastCode == 403 && st[0].Hint != ""
	})
	ladder := string(s.call("GET", "/api/v1/status/trunks/carrier/trace?format=text", "", 200))
	if !strings.Contains(ladder, "REGISTER") || !strings.Contains(ladder, "403") {
		t.Fatalf("trunk trace:\n%s", ladder)
	}
}

func TestTrunkFailover(t *testing.T) {
	s := start(t)
	a := s.registered("1001", true)
	bad := newPhone(t, "127.0.0.2", "bad", "x", s.sip)
	bad.rejectWith = 503
	good := newPhone(t, "127.0.0.3", "good", "x", s.sip)
	s.trunk("primary", bad, "")
	s.trunk("backup", good, "")
	s.call("POST", "/api/v1/outbound-routes", `{"name":"all","trunks":["primary","backup"]}`, 201)
	out, code := a.dial("5550100")
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	in := good.expectCall()
	out.hangup(t)
	ended(t, in)
}

func TestVoicemailAndMailbox(t *testing.T) {
	s := start(t)
	a := s.registered("1001", false)
	s.extension("1002", false) // never registers

	out, code := a.dial("1002")
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	time.Sleep(1500 * time.Millisecond) // greeting and beep
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	_, _ = media.Play(ctx, out.leg, media.Tone(3000, 700), false)
	_ = out.leg.SendDTMF('#')
	ended(t, out)

	var list []pbx.Voicemail
	eventually(t, "voicemail", func() bool {
		return json.Unmarshal(s.call("GET", "/api/v1/voicemail/1002", "", 200), &list) == nil && len(list) == 1
	})
	wav := s.call("GET", "/api/v1/voicemail/1002/"+list[0].ID+"/audio", "", 200)
	if len(wav) < 8000 || string(wav[:4]) != "RIFF" {
		t.Fatalf("recording is %d bytes", len(wav))
	}

	b := newPhone(t, "127.0.0.1", "1002", pass, s.sip)
	box, code := b.dial("*97")
	if code != 200 {
		t.Fatalf("*97: %d", code)
	}
	time.Sleep(1500 * time.Millisecond)
	if err := box.leg.SendDTMF('7'); err != nil {
		t.Fatal(err)
	}
	ended(t, box)
	if n := len(s.pbx.Voicemails("1002")); n != 0 {
		t.Fatalf("%d messages left after delete", n)
	}
}

func TestQueue(t *testing.T) {
	s := start(t)
	caller, agent := s.registered("1001", false), s.extension("1002", false)
	s.call("POST", "/api/v1/queues", `{"name":"support","number":"700","members":["1002"],"max_wait":20}`, 201)

	got := make(chan *testCall, 1)
	go func() {
		c, code := caller.dial("700")
		if code != 200 {
			t.Errorf("status %d", code)
		}
		got <- c
	}()
	out := <-got
	if out == nil {
		t.FailNow()
	}
	hears(t, idle(t), out.leg) // hold music while no agent is available
	if code, err := agent.register(pass); code != 200 {
		t.Fatalf("register: %d %v", code, err)
	}
	in := agent.expectCall()
	time.Sleep(300 * time.Millisecond)
	media.Drain(in.leg)
	hears(t, out.leg, in.leg)
	out.hangup(t)
	ended(t, in)
}

func TestBlindTransferAndInternalAppNumber(t *testing.T) {
	s := start(t)
	a, b := s.registered("1001", false), s.registered("1002", false)
	c := s.registered("1003", false)

	out, code := a.dial("1002")
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	in := b.expectCall()
	hears(t, out.leg, in.leg) // the call is connected

	// 1002 transfers the caller to 1003.
	refer := sip.NewRequest(sip.REFER, in.srv.InviteRequest.Contact().Address)
	refer.AppendHeader(sip.NewHeader("Refer-To", "<sip:1003@127.0.0.1>"))
	contact := b.contact()
	refer.AppendHeader(&contact)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := in.srv.TransactionRequest(ctx, refer)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case res := <-tx.Responses():
		if res.StatusCode != 202 {
			t.Fatalf("REFER: %d", res.StatusCode)
		}
	case <-ctx.Done():
		t.Fatal("no answer to REFER")
	}
	third := c.expectCall()
	ended(t, in)
	time.Sleep(300 * time.Millisecond)
	media.Drain(third.leg)
	hears(t, out.leg, third.leg)
	out.hangup(t)
	ended(t, third)

	// An extension can dial an application through an "internal" route.
	s.call("POST", "/api/v1/inbound-routes", `{"name":"bot","trunk":"internal","number":"5000","destination":"app:assistant"}`, 201)
	got := make(chan int, 1)
	go func() { _, code := a.dial("5000"); got <- code }()
	eventually(t, "call waiting for the app", func() bool {
		calls := s.pbx.Calls()
		return len(calls) == 1 && calls[0].State == "waiting_app" && calls[0].App == "assistant"
	})
	s.pbx.Hangup(s.pbx.Calls()[0].ID)
	if code := <-got; code == 200 {
		t.Fatal("answered without an application")
	}
}

// idle is a sender that sends nothing, for checking audio the PBX generates.
func idle(t *testing.T) media.Leg {
	l, err := media.NewRTP("127.0.0.1", 42000, 42100)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func TestThirdPartyApplication(t *testing.T) {
	s := start(t)
	provider := newPhone(t, "127.0.0.2", "15550100", "x", s.sip)
	s.trunk("carrier", provider, "")
	s.call("POST", "/api/v1/inbound-routes", `{"name":"bot","number":"*","destination":"app:assistant"}`, 201)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(s.http.URL, "http")
	events, _, err := websocket.Dial(ctx, wsURL+"/api/v1/events?key="+key, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer events.CloseNow()

	type result struct {
		c    *testCall
		code int
	}
	got := make(chan result, 1)
	eventually(t, "trunk", func() bool { return len(s.pbx.TrunkStatuses()) == 1 })
	go func() {
		c, code := provider.dial("2000")
		got <- result{c, code}
	}()

	var id string
	for id == "" {
		var e struct {
			Type string
			Data map[string]any
		}
		if err := wsjson.Read(ctx, events, &e); err != nil {
			t.Fatal(err)
		}
		if e.Type == "call.app_waiting" {
			id = e.Data["call_id"].(string)
		}
	}
	app, _, err := websocket.Dial(ctx, wsURL+"/api/v1/calls/"+id+"/media?key="+key+"&send_rate=16000&recv_rate=24000", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer app.CloseNow()
	app.SetReadLimit(1 << 20)
	r := <-got
	if r.code != 200 {
		t.Fatalf("status %d", r.code)
	}

	// Caller to application, resampled to 16 kHz.
	playCtx, stopPlay := context.WithTimeout(ctx, 2*time.Second)
	defer stopPlay()
	go func() { _, _ = media.Play(playCtx, r.c.leg, media.Tone(2000, 700), false) }()
	read := func() (websocket.MessageType, []byte) {
		t.Helper()
		typ, b, err := app.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return typ, b
	}
	for {
		typ, b := read()
		if typ == websocket.MessageBinary && len(b) == 640 && loud(media.Samples(b)) {
			break
		}
	}
	// Application to caller, with a mark that reports when it was played.
	media.Drain(r.c.leg)
	tone := make([]int16, 24000) // 1 s at 24 kHz
	for i := range tone {
		if i/20%2 == 0 {
			tone[i] = 8000
		} else {
			tone[i] = -8000
		}
	}
	if err := app.Write(ctx, websocket.MessageBinary, media.Bytes(tone)); err != nil {
		t.Fatal(err)
	}
	sent := time.Now()
	if err := wsjson.Write(ctx, app, map[string]string{"type": "mark", "name": "greeting"}); err != nil {
		t.Fatal(err)
	}
	heard := false
	for !heard {
		select {
		case f := <-r.c.leg.Audio():
			heard = loud(f)
		case <-ctx.Done():
			t.Fatal("caller heard nothing from the application")
		}
	}
	for {
		typ, b := read()
		if typ == websocket.MessageText && strings.Contains(string(b), `"mark"`) {
			break
		}
	}
	if d := time.Since(sent); d < 800*time.Millisecond {
		t.Fatalf("mark reported after %v, before the audio was played", d)
	}
	if err := wsjson.Write(ctx, app, map[string]string{"type": "hangup"}); err != nil {
		t.Fatal(err)
	}
	ended(t, r.c)
}
