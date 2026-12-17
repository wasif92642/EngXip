package main

// The simulated provider and extensions. They follow test/e2e, but many
// extensions share a few sockets and failures are counted, not fatal.

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"

	"engxip/internal/media"
)

// providerPort is the port written into the trunk before the PBX starts.
var providerPort int

// endpoint is one SIP socket or connection, used by the provider or by many
// extensions.
type endpoint struct {
	g        *generator
	tp       string // UDP, TCP, TLS, WS or WSS
	audio    string // mediaRTP, mediaSRTP or mediaWeb
	ip       string
	port     int
	client   *sipgo.Client
	conn     *net.UDPConn
	ua       *sipgo.UserAgent
	incoming sync.Map // Call-ID -> *leg, calls the PBX made to us
	outgoing sync.Map // Call-ID -> *leg, calls we made
}

// leg is one dialog of the generator.
type leg struct {
	srv    *sipgo.DialogServerSession
	cli    *sipgo.DialogClientSession
	stream *stream
}

var tags atomic.Uint64

func newEndpoint(g *generator, ip string, port int, tp, audio string) (*endpoint, error) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(ip), Port: port})
	if err != nil {
		return nil, err
	}
	// Bursts of answers must not be lost on the generator's side.
	_ = conn.SetReadBuffer(4 << 20)
	e := &endpoint{g: g, tp: tp, audio: audio, ip: ip, port: conn.LocalAddr().(*net.UDPAddr).Port, conn: conn}
	// Only loopback, with a certificate made for this run.
	insecure := &tls.Config{InsecureSkipVerify: true}
	// Asterisk serves SIP over WebSocket at /ws; Engxip takes any path.
	websockets := sip.WithTransportLayerTransports(sip.TransportsConfig{
		WS: &sip.TransportWS{DialURI: func(host string) string { return "ws://" + host + "/ws" }},
	})
	if e.ua, err = sipgo.NewUA(sipgo.WithUserAgent("load"), sipgo.WithUserAgentHostname(ip),
		sipgo.WithUserAgenTLSConfig(insecure), sipgo.WithUserAgentTransportLayerOptions(websockets)); err != nil {
		return nil, err
	}
	server, err := sipgo.NewServer(e.ua)
	if err != nil {
		return nil, err
	}
	if e.client, err = sipgo.NewClient(e.ua, sipgo.WithClientHostname(ip), sipgo.WithClientNAT()); err != nil {
		return nil, err
	}
	server.OnInvite(e.onInvite)
	server.OnAck(e.onAck)
	server.OnBye(e.onBye)
	server.OnOptions(func(req *sip.Request, tx sip.ServerTransaction) {
		_ = tx.Respond(sip.NewResponseFromRequest(req, 200, "OK", nil))
	})
	if tp != "UDP" {
		return e, nil // requests arrive on the connection we open
	}
	go func() { _ = server.ServeUDP(conn) }()
	for range 200 {
		if _, err := e.ua.TransportLayer().GetConnection("udp", conn.LocalAddr().String()); err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	return e, nil
}

func (e *endpoint) close() {
	_ = e.conn.Close()
	_ = e.ua.Close()
}

func (e *endpoint) address(user string) sip.Uri {
	u := sip.Uri{Scheme: "sip", User: user, Host: e.ip, Port: e.port}
	if e.tp != "UDP" {
		u.UriParams = sip.NewParams()
		u.UriParams.Add("transport", strings.ToLower(e.tp))
	}
	return u
}

func (e *endpoint) dialogUA(user string) *sipgo.DialogUA {
	return &sipgo.DialogUA{Client: e.client, ContactHDR: sip.ContactHeader{Address: e.address(user)}}
}

// onInvite answers every call at once.
func (e *endpoint) onInvite(req *sip.Request, tx sip.ServerTransaction) {
	refuse := func(why string) {
		e.g.note("callee: " + why)
		_ = tx.Respond(sip.NewResponseFromRequest(req, 500, "Load Generator Error", nil))
	}
	dlg, err := e.dialogUA(req.Recipient.User).ReadInvite(req, tx)
	if err != nil {
		refuse("read INVITE: " + err.Error())
		return
	}
	d, err := e.g.media.side(e.audio, e.ip)
	if err != nil {
		refuse("media: " + err.Error())
		return
	}
	id := req.CallID().Value()
	l := &leg{srv: dlg, stream: d.s}
	e.incoming.Store(id, l)
	e.g.callees.Add(1)
	defer func() {
		d.s.close()
		e.incoming.Delete(id)
		e.g.callees.Add(-1)
	}()
	sdp, err := d.answer(e.ip, req.Body())
	if err != nil {
		refuse("SDP: " + err.Error())
		return
	}
	_ = dlg.Respond(180, "Ringing", nil)
	if err := dlg.RespondSDP(sdp); err != nil {
		return // the PBX cancelled or never sent ACK; the caller reports it
	}
	d.begin()
	<-dlg.Context().Done()
}

func (e *endpoint) onAck(req *sip.Request, tx sip.ServerTransaction) {
	if v, ok := e.incoming.Load(req.CallID().Value()); ok {
		_ = v.(*leg).srv.ReadAck(req, tx)
	}
}

func (e *endpoint) onBye(req *sip.Request, tx sip.ServerTransaction) {
	id := req.CallID().Value()
	if v, ok := e.incoming.Load(id); ok {
		l := v.(*leg)
		l.stream.close()
		_ = l.srv.ReadBye(req, tx)
		return
	}
	if v, ok := e.outgoing.LoadAndDelete(id); ok {
		l := v.(*leg)
		l.stream.close()
		e.g.note("the PBX hung up a call")
		_ = l.cli.ReadBye(req, tx)
		return
	}
	_ = tx.Respond(sip.NewResponseFromRequest(req, 481, "Gone", nil))
}

// request builds an out-of-dialog request to the PBX from this socket.
func (e *endpoint) request(method sip.RequestMethod, from, to string) *sip.Request {
	host, port, _ := net.SplitHostPort(e.g.sys.sipAddr)
	portN, _ := strconv.Atoi(port)
	if e.tp != "UDP" {
		portN = e.g.sys.ports[e.tp]
	}
	uri := sip.Uri{Scheme: "sip", User: to, Host: host, Port: portN}
	if e.tp != "UDP" {
		uri.UriParams = sip.NewParams()
		uri.UriParams.Add("transport", strings.ToLower(e.tp))
	}
	req := sip.NewRequest(method, uri)
	req.SetTransport(e.tp)
	if e.tp == "UDP" {
		req.Laddr = sip.Addr{IP: net.ParseIP(e.ip).To4(), Port: e.port}
	}
	f := &sip.FromHeader{Address: sip.Uri{Scheme: "sip", User: from, Host: host}, Params: sip.NewParams()}
	f.Params.Add("tag", strconv.FormatUint(tags.Add(1), 36)+strconv.FormatInt(time.Now().UnixNano(), 36))
	req.AppendHeader(f)
	return req
}

func (e *endpoint) register(number string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req := e.request(sip.REGISTER, number, "")
	req.AppendHeader(&sip.ToHeader{Address: req.From().Address, Params: sip.NewParams()})
	req.AppendHeader(&sip.ContactHeader{Address: e.address(number)})
	req.AppendHeader(sip.NewHeader("Expires", "3600"))
	res, err := e.client.Do(ctx, req)
	if err == nil && res.StatusCode == 401 {
		res, err = e.client.DoDigestAuth(ctx, req, res, sipgo.DigestAuth{Username: number, Password: password})
	}
	if err != nil {
		return err
	}
	if res.StatusCode != 200 {
		return fmt.Errorf("status %d", res.StatusCode)
	}
	return nil
}

// options of one outgoing call.
type dialling struct {
	queued bool   // it will wait in a queue
	silent bool   // it only listens, in a conference
	weight uint64 // how many ends hear it, when more than one
	keys   string // digits to press once answered, for a menu
}

// dial places a call through the PBX. user is empty for the trunk, which does
// not authenticate. It returns once the call is answered and audio flows.
func (e *endpoint) dial(from, user, to string, o dialling) (*leg, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	d, err := e.g.media.side(e.audio, e.ip)
	if err != nil {
		return nil, fmt.Errorf("media: %w", err)
	}
	s := d.s
	s.queue.Store(o.queued)
	s.silent = o.silent
	s.weight = max(o.weight, 1)
	offer, err := d.offer(e.audio, e.ip)
	if err != nil {
		s.close()
		return nil, fmt.Errorf("offer: %w", err)
	}
	req := e.request(sip.INVITE, from, to)
	req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	req.SetBody(offer)
	dlg, err := e.dialogUA(from).WriteInvite(ctx, req)
	if err != nil {
		s.close()
		return nil, fmt.Errorf("send INVITE: %w", err)
	}
	fail := func(err error) (*leg, error) {
		s.close()
		dlg.Close()
		var res *sipgo.ErrDialogResponse
		if errors.As(err, &res) {
			return nil, fmt.Errorf("status %d", res.Res.StatusCode)
		}
		if ctx.Err() != nil {
			return nil, errors.New("no answer within 30 s")
		}
		return nil, err
	}
	opts := sipgo.AnswerOptions{}
	if user != "" {
		opts.Username, opts.Password = user, password
	}
	if err := dlg.WaitAnswer(ctx, opts); err != nil {
		return fail(err)
	}
	if err := d.accept(dlg.InviteResponse.Body()); err != nil {
		return fail(err)
	}
	l := &leg{cli: dlg, stream: s}
	id := dlg.InviteRequest.CallID().Value()
	e.outgoing.Store(id, l)
	if err := dlg.Ack(ctx); err != nil {
		e.outgoing.Delete(id)
		return fail(err)
	}
	if o.keys != "" {
		desc, err := media.ParseSDP(dlg.InviteResponse.Body())
		if err != nil {
			return fail(err)
		}
		peer, err := audioAddr(desc)
		if err != nil {
			return fail(err)
		}
		if err := s.keys(peer, o.keys); err != nil {
			return fail(err)
		}
	}
	d.begin()
	return l, nil
}

// hangup ends a call we made.
func (e *endpoint) hangup(l *leg) error {
	id := l.cli.InviteRequest.CallID().Value()
	if _, ok := e.outgoing.LoadAndDelete(id); !ok {
		return nil // the PBX ended it first
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	l.stream.close()
	err := l.cli.Bye(ctx)
	l.cli.Close()
	if err != nil && !strings.Contains(err.Error(), "canceled") {
		return err
	}
	return nil
}
