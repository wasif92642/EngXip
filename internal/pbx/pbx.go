// Package pbx is the call engine: a SIP back-to-back user agent with a
// registrar, trunks, queues, voicemail and application audio streams.
package pbx

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"

	"engxip/internal/config"
	"engxip/internal/events"
	"engxip/internal/media"
	"engxip/internal/store"
	"engxip/internal/trace"
)

const userAgent = "Engxip"

type PBX struct {
	Cfg   config.Config
	Store store.Store
	Bus   *events.Bus
	Trace *trace.Recorder

	ua      *sipgo.UserAgent
	server  *sipgo.Server
	client  *sipgo.Client
	udpAddr sip.Addr
	reg     *registrar
	trunks  *trunkManager
	sources sourceCache

	ctx context.Context

	mu      sync.Mutex
	calls   map[string]*Call
	dialogs map[string]*party // by SIP Call-ID
	// byExt indexes the dialogs of each extension.
	byExt   map[string]map[*party]struct{}
	history []CallInfo
	rr      map[string]int // queue round-robin position
	parking map[string]*parked
	ringing map[*Call][]string // calls another phone may pick up
	rooms   map[string]*room
}

func New(cfg config.Config, st store.Store, bus *events.Bus) *PBX {
	p := &PBX{
		Cfg: cfg, Store: st, Bus: bus, Trace: trace.NewRecorder(),
		calls: map[string]*Call{}, dialogs: map[string]*party{}, rr: map[string]int{},
		byExt:   map[string]map[*party]struct{}{},
		parking: map[string]*parked{}, ringing: map[*Call][]string{}, rooms: map[string]*room{},
	}
	p.reg = newRegistrar(p)
	p.trunks = newTrunkManager(p)
	return p
}

func newID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Start opens the SIP listeners and returns once they are ready. Everything
// stops when ctx ends.
func (p *PBX) Start(ctx context.Context) error {
	p.ctx = ctx
	p.loadHistory()
	sip.SIPDebug = true
	sip.SIPDebugTracer(p.Trace)

	var err error
	if p.ua, err = sipgo.NewUA(sipgo.WithUserAgent(userAgent)); err != nil {
		return err
	}
	if p.server, err = sipgo.NewServer(p.ua); err != nil {
		return err
	}
	if p.client, err = sipgo.NewClient(p.ua, sipgo.WithClientNAT()); err != nil {
		return err
	}
	p.server.OnRegister(p.reg.onRegister)
	p.server.OnInvite(p.onInvite)
	p.server.OnAck(p.onAck)
	p.server.OnBye(p.onBye)
	p.server.OnCancel(p.onCancel)
	p.server.OnOptions(p.onOptions)
	p.server.OnUpdate(p.onUpdate)
	p.server.OnInfo(p.onInfo)
	p.server.OnRefer(p.onRefer)
	p.server.OnNotify(p.onOptions)

	c := p.Cfg.SIP
	serve := func(name string, fn func() error) {
		go func() {
			if err := fn(); err != nil && ctx.Err() == nil && !errors.Is(err, net.ErrClosed) {
				slog.Error("SIP listener stopped", "transport", name, "err", err)
			}
		}()
	}
	var closers []func() error

	if c.UDP != "" {
		addr, err := net.ResolveUDPAddr("udp4", c.UDP)
		if err != nil {
			return fmt.Errorf("sip.udp: %w", err)
		}
		conn, err := net.ListenUDP("udp4", addr)
		if err != nil {
			return fmt.Errorf("sip.udp: %w", err)
		}
		// Room for a burst of calls. The kernel caps this at
		// net.core.rmem_max; see docs/performance.md.
		if err := conn.SetReadBuffer(8 << 20); err != nil {
			slog.Debug("SIP receive buffer not enlarged", "err", err)
		}
		local := conn.LocalAddr().(*net.UDPAddr)
		p.udpAddr = sip.Addr{IP: local.IP, Port: local.Port}
		closers = append(closers, conn.Close)
		serve("udp", func() error { return p.server.ServeUDP(conn) })
		// Requests sent from the listening port need it registered first.
		for range 200 {
			if _, err := p.ua.TransportLayer().GetConnection("udp", p.udpAddr.String()); err == nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	var tlsCfg *tls.Config
	if c.TLS != "" || c.WSS != "" {
		cert, err := tls.LoadX509KeyPair(c.Cert, c.Key)
		if err != nil {
			return fmt.Errorf("sip.cert/key: %w", err)
		}
		tlsCfg = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}
	for _, l := range []struct {
		name, addr string
		secure     bool
		serve      func(net.Listener) error
	}{
		{"tcp", c.TCP, false, p.server.ServeTCP},
		{"ws", c.WS, false, p.server.ServeWS},
		{"tls", c.TLS, true, p.server.ServeTLS},
		{"wss", c.WSS, true, p.server.ServeWSS},
	} {
		if l.addr == "" {
			continue
		}
		ln, err := net.Listen("tcp", l.addr)
		if err != nil {
			return fmt.Errorf("sip.%s: %w", l.name, err)
		}
		if l.secure {
			ln = tls.NewListener(ln, tlsCfg)
		}
		closers = append(closers, ln.Close)
		serve(l.name, func() error { return l.serve(ln) })
	}
	context.AfterFunc(ctx, func() {
		for _, c := range closers {
			_ = c()
		}
		_ = p.ua.Close()
	})
	go p.trunks.run(ctx)
	return nil
}

func hostOf(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return hostport
}

// localIP is the address to advertise to the given peer.
func (p *PBX) localIP(peer string) string {
	host := hostOf(peer)
	if ext := p.Cfg.SIP.ExternalIP; ext != "" {
		a, err := netip.ParseAddr(host)
		if err != nil || !(a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast()) {
			return ext
		}
	}
	return p.sources.to(host)
}

func (p *PBX) listenPort(transport string) int {
	c := p.Cfg.SIP
	addr := map[string]string{"UDP": c.UDP, "TCP": c.TCP, "TLS": c.TLS, "WS": c.WS, "WSS": c.WSS}[transport]
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return 5060
	}
	n, _ := strconv.Atoi(port)
	return n
}

func (p *PBX) contact(transport, peer string) sip.ContactHeader {
	params := sip.NewParams()
	if transport != "UDP" {
		params.Add("transport", strings.ToLower(transport))
	}
	return sip.ContactHeader{Address: sip.Uri{
		Scheme: "sip", User: "engxip", Host: p.localIP(peer), Port: p.listenPort(transport), UriParams: params,
	}}
}

// dialogUA builds the dialog context. rewrite sends later requests to the
// address the peer's packets came from, which is needed behind NAT.
func (p *PBX) dialogUA(transport, peer string, rewrite bool) *sipgo.DialogUA {
	return &sipgo.DialogUA{Client: p.client, ContactHDR: p.contact(transport, peer), RewriteContact: rewrite}
}

func (p *PBX) newRTP(peer string) (*media.RTPLeg, error) {
	return media.NewRTP(p.localIP(peer), p.Cfg.Media.PortMin, p.Cfg.Media.PortMax)
}

func (p *PBX) newWebRTC() (*media.WebRTCLeg, error) {
	return media.NewWebRTC(media.WebRTCConfig{
		PortMin: p.Cfg.Media.PortMin, PortMax: p.Cfg.Media.PortMax, ExternalIP: p.Cfg.SIP.ExternalIP,
	})
}

func (p *PBX) dataPath(parts ...string) string {
	return filepath.Join(append([]string{p.Cfg.DataDir}, parts...)...)
}

func mkdir(dir string) error { return os.MkdirAll(dir, 0o700) }

func respond(tx sip.ServerTransaction, req *sip.Request, code int, reason string, headers ...sip.Header) {
	res := sip.NewResponseFromRequest(req, code, reason, nil)
	for _, h := range headers {
		res.AppendHeader(h)
	}
	if err := tx.Respond(res); err != nil {
		slog.Debug("SIP respond failed", "code", code, "err", err)
	}
}
