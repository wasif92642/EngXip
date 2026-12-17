// Package e2e drives a running PBX with simulated phones and providers that
// speak real SIP and RTP over loopback.
package e2e

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"

	"engxip/internal/media"
)

// phone is a SIP endpoint: a user's phone, or a provider when on 127.0.0.2.
type phone struct {
	t          *testing.T
	ip         string
	port       int
	user, pass string
	pbx        string

	client   *sipgo.Client
	dialogs  sync.Map // Call-ID -> *testCall
	incoming chan *testCall

	// behaviour as a provider
	rejectWith   int
	requireAuth  bool
	ringOnly     bool // rings and never answers
	registered   chan string
	optionsCount chan struct{}
}

type testCall struct {
	leg    *media.RTPLeg
	srv    *sipgo.DialogServerSession
	cli    *sipgo.DialogClientSession
	invite *sip.Request
}

func (c *testCall) done() <-chan struct{} {
	if c.srv != nil {
		return c.srv.Context().Done()
	}
	return c.cli.Context().Done()
}

func (c *testCall) hangup(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var err error
	if c.srv != nil {
		err = c.srv.Bye(ctx)
	} else {
		err = c.cli.Bye(ctx)
	}
	if err != nil {
		t.Errorf("BYE: %v", err)
	}
}

func freePort(t *testing.T, ip string) int {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(ip)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}

func md5hex(s string) string {
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

func newPhone(t *testing.T, ip, user, pass, pbxAddr string) *phone {
	t.Helper()
	p := &phone{
		t: t, ip: ip, port: freePort(t, ip), user: user, pass: pass, pbx: pbxAddr,
		incoming: make(chan *testCall, 4), registered: make(chan string, 4), optionsCount: make(chan struct{}, 4),
	}
	ua, err := sipgo.NewUA(sipgo.WithUserAgent("test-phone"), sipgo.WithUserAgentHostname(ip))
	if err != nil {
		t.Fatal(err)
	}
	server, err := sipgo.NewServer(ua)
	if err != nil {
		t.Fatal(err)
	}
	if p.client, err = sipgo.NewClient(ua, sipgo.WithClientHostname(ip), sipgo.WithClientNAT()); err != nil {
		t.Fatal(err)
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(ip), Port: p.port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(); ua.Close() })

	server.OnInvite(p.onInvite)
	server.OnAck(func(req *sip.Request, tx sip.ServerTransaction) {
		if c := p.lookup(req); c != nil && c.srv != nil {
			_ = c.srv.ReadAck(req, tx)
		}
	})
	server.OnBye(func(req *sip.Request, tx sip.ServerTransaction) {
		c := p.lookup(req)
		if c == nil {
			_ = tx.Respond(sip.NewResponseFromRequest(req, 481, "Gone", nil))
			return
		}
		var err error
		if c.srv != nil {
			err = c.srv.ReadBye(req, tx)
		} else {
			err = c.cli.ReadBye(req, tx)
		}
		if err != nil {
			t.Errorf("read BYE: %v", err)
		}
	})
	server.OnOptions(func(req *sip.Request, tx sip.ServerTransaction) {
		_ = tx.Respond(sip.NewResponseFromRequest(req, 200, "OK", nil))
		select {
		case p.optionsCount <- struct{}{}:
		default:
		}
	})
	server.OnRegister(func(req *sip.Request, tx sip.ServerTransaction) {
		if !p.checkDigest(req, tx, 401, "WWW-Authenticate", "Authorization") {
			return
		}
		res := sip.NewResponseFromRequest(req, 200, "OK", nil)
		res.AppendHeader(sip.NewHeader("Expires", "300"))
		_ = tx.Respond(res)
		select {
		case p.registered <- req.From().Address.User:
		default:
		}
	})
	go func() { _ = server.ServeUDP(conn) }()
	for range 200 {
		if _, err := ua.TransportLayer().GetConnection("udp", conn.LocalAddr().String()); err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	return p
}

func (p *phone) checkDigest(req *sip.Request, tx sip.ServerTransaction, code int, challenge, header string) bool {
	h := req.GetHeader(header)
	if h == nil {
		res := sip.NewResponseFromRequest(req, code, "Auth", nil)
		res.AppendHeader(sip.NewHeader(challenge, `Digest realm="provider", nonce="abc123", algorithm=MD5`))
		_ = tx.Respond(res)
		return false
	}
	cred, err := digest.ParseCredentials(h.Value())
	if err == nil {
		want := md5hex(md5hex(p.user+":provider:"+p.pass) + ":abc123:" + md5hex(req.Method.String()+":"+cred.URI))
		if cred.Username == p.user && cred.Response == want {
			return true
		}
	}
	_ = tx.Respond(sip.NewResponseFromRequest(req, 403, "Forbidden", nil))
	return false
}

func (p *phone) lookup(req *sip.Request) *testCall {
	v, ok := p.dialogs.Load(req.CallID().Value())
	if !ok {
		return nil
	}
	return v.(*testCall)
}

func (p *phone) contact() sip.ContactHeader {
	return sip.ContactHeader{Address: sip.Uri{Scheme: "sip", User: p.user, Host: p.ip, Port: p.port}}
}

func (p *phone) dialogUA() *sipgo.DialogUA {
	return &sipgo.DialogUA{Client: p.client, ContactHDR: p.contact()}
}

func (p *phone) newLeg() *media.RTPLeg {
	leg, err := media.NewRTP(p.ip, 40000, 41000)
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { leg.Close() })
	return leg
}

func (p *phone) onInvite(req *sip.Request, tx sip.ServerTransaction) {
	if p.rejectWith != 0 {
		_ = tx.Respond(sip.NewResponseFromRequest(req, p.rejectWith, "Rejected", nil))
		return
	}
	if p.requireAuth && !p.checkDigest(req, tx, 407, "Proxy-Authenticate", "Proxy-Authorization") {
		return
	}
	dlg, err := p.dialogUA().ReadInvite(req, tx)
	if err != nil {
		p.t.Errorf("read INVITE: %v", err)
		return
	}
	if p.ringOnly {
		_ = dlg.Respond(180, "Ringing", nil)
		select {
		case <-tx.Done():
		case <-time.After(20 * time.Second):
		}
		return
	}
	desc, err := media.ParseSDP(req.Body())
	if err != nil {
		p.t.Errorf("SDP from PBX: %v", err)
		return
	}
	leg := p.newLeg()
	sdp, err := leg.Answer(desc, nil, false)
	if err != nil {
		p.t.Errorf("answer: %v", err)
		return
	}
	c := &testCall{leg: leg, srv: dlg, invite: req.Clone()}
	p.dialogs.Store(req.CallID().Value(), c)
	_ = dlg.Respond(180, "Ringing", nil)
	if err := dlg.RespondSDP(sdp); err != nil {
		p.t.Errorf("200 OK: %v", err)
		return
	}
	p.incoming <- c
	<-dlg.Context().Done()
}

// request builds an out-of-dialog request to the PBX from this phone's socket.
func (p *phone) request(method sip.RequestMethod, user string) *sip.Request {
	host, port, _ := net.SplitHostPort(p.pbx)
	var portN int
	fmt.Sscan(port, &portN)
	req := sip.NewRequest(method, sip.Uri{Scheme: "sip", User: user, Host: host, Port: portN})
	req.Laddr = sip.Addr{IP: net.ParseIP(p.ip).To4(), Port: p.port}
	from := &sip.FromHeader{Address: sip.Uri{Scheme: "sip", User: p.user, Host: host}, Params: sip.NewParams()}
	from.Params.Add("tag", fmt.Sprint(time.Now().UnixNano()))
	req.AppendHeader(from)
	return req
}

func (p *phone) register(pass string) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req := p.request(sip.REGISTER, "")
	req.AppendHeader(&sip.ToHeader{Address: req.From().Address, Params: sip.NewParams()})
	c := p.contact()
	req.AppendHeader(&c)
	res, err := p.client.Do(ctx, req)
	if err == nil && res.StatusCode == 401 {
		res, err = p.client.DoDigestAuth(ctx, req, res, sipgo.DigestAuth{Username: p.user, Password: pass})
	}
	if err != nil {
		return 0, err
	}
	return res.StatusCode, nil
}

// dial calls a number through the PBX and returns the answered call, or the
// SIP status that refused it.
func (p *phone) dial(number string) (*testCall, int) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	p.t.Cleanup(cancel)
	leg := p.newLeg()
	req := p.request(sip.INVITE, number)
	req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	req.SetBody(leg.Offer(nil, false))
	dlg, err := p.dialogUA().WriteInvite(ctx, req)
	if err != nil {
		p.t.Fatalf("INVITE: %v", err)
	}
	c := &testCall{leg: leg, cli: dlg}
	p.dialogs.Store(req.CallID().Value(), c)
	err = dlg.WaitAnswer(ctx, sipgo.AnswerOptions{Username: p.user, Password: p.pass})
	if err != nil {
		if res, ok := err.(*sipgo.ErrDialogResponse); ok {
			return nil, res.Res.StatusCode
		}
		if strings.Contains(err.Error(), "407") {
			return nil, 407
		}
		p.t.Fatalf("wait for answer: %v", err)
	}
	desc, err := media.ParseSDP(dlg.InviteResponse.Body())
	if err != nil {
		p.t.Fatal(err)
	}
	if err := leg.SetAnswer(desc); err != nil {
		p.t.Fatal(err)
	}
	if err := dlg.Ack(ctx); err != nil {
		p.t.Fatal(err)
	}
	return c, 200
}

func (p *phone) expectCall() *testCall {
	p.t.Helper()
	select {
	case c := <-p.incoming:
		return c
	case <-time.After(10 * time.Second):
		p.t.Fatalf("%s: no incoming call", p.user)
		return nil
	}
}

func loud(pcm []int16) bool {
	sum := 0
	for _, s := range pcm {
		if s < 0 {
			s = -s
		}
		sum += int(s)
	}
	return len(pcm) > 0 && sum/len(pcm) > 500
}

// hears checks that audible audio sent by from arrives at to.
func hears(t *testing.T, from, to media.Leg) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			_, _ = media.Play(ctx, from, media.Tone(500, 700), false)
		}
	}()
	defer func() { cancel(); <-done }()
	for {
		select {
		case f := <-to.Audio():
			if loud(f) {
				return
			}
		case <-ctx.Done():
			t.Fatalf("no audio arrived: sender %+v receiver %+v", from.Stats(), to.Stats())
		}
	}
}

func ended(t *testing.T, c *testCall) {
	t.Helper()
	select {
	case <-c.done():
	case <-time.After(5 * time.Second):
		t.Fatal("the other side was not hung up")
	}
}
