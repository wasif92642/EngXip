package pbx

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"

	"engxip/internal/store"
	"engxip/internal/trace"
)

// TrunkStatus is the live health of a trunk.
type TrunkStatus struct {
	Name        string    `json:"name"`
	Registered  *bool     `json:"registered,omitempty"`
	Reachable   *bool     `json:"reachable,omitempty"`
	RTTMS       int64     `json:"rtt_ms,omitempty"`
	LastCode    int       `json:"last_code,omitempty"`
	LastError   string    `json:"last_error,omitempty"`
	Hint        string    `json:"hint,omitempty"`
	ActiveCalls int       `json:"active_calls"`
	Addresses   []string  `json:"addresses,omitempty"` // what Host resolves to
	Updated     time.Time `json:"updated"`
	callIDs     []string
}

type trunkManager struct {
	p *PBX

	mu       sync.Mutex
	status   map[string]*TrunkStatus
	running  map[string]context.CancelFunc
	config   map[string]string
	resolved map[string]time.Time
}

func newTrunkManager(p *PBX) *trunkManager {
	return &trunkManager{
		p: p, status: map[string]*TrunkStatus{}, running: map[string]context.CancelFunc{},
		config: map[string]string{}, resolved: map[string]time.Time{},
	}
}

// run keeps one worker per enabled trunk and restarts it when settings change.
func (m *trunkManager) run(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		trunks := m.p.Store.Snapshot().Trunks
		m.mu.Lock()
		for name, cancel := range m.running {
			t, ok := trunks[name]
			b, _ := json.Marshal(t)
			if !ok || t.Disabled || string(b) != m.config[name] {
				cancel()
				delete(m.running, name)
				delete(m.status, name)
				delete(m.resolved, name)
			}
		}
		for name, t := range trunks {
			if t.Disabled {
				continue
			}
			if m.status[name] == nil {
				m.status[name] = &TrunkStatus{Name: name}
			}
			if time.Since(m.resolved[name]) > time.Minute {
				m.resolved[name] = time.Now()
				go m.resolve(ctx, t)
			}
			if m.running[name] == nil {
				wctx, cancel := context.WithCancel(ctx)
				b, _ := json.Marshal(t)
				m.running[name], m.config[name] = cancel, string(b)
				if t.Register {
					go m.register(wctx, t)
				}
				if t.Qualify {
					go m.qualify(wctx, t)
				}
			}
		}
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (m *trunkManager) resolve(ctx context.Context, t store.Trunk) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var out []string
	add := func(host string) {
		if addrs, err := net.DefaultResolver.LookupHost(ctx, host); err == nil {
			out = append(out, addrs...)
		}
	}
	add(t.Host)
	// Providers that publish SRV records often send from those hosts.
	if _, err := netip.ParseAddr(t.Host); err != nil {
		proto := "udp"
		if t.Transport != "udp" {
			proto = "tcp"
		}
		if _, srv, err := net.DefaultResolver.LookupSRV(ctx, "sip", proto, t.Host); err == nil {
			for _, s := range srv {
				add(s.Target)
			}
		}
	}
	m.update(t.Name, func(s *TrunkStatus) {
		s.Addresses = slices.Compact(slices.Sorted(slices.Values(out)))
	})
}

func (m *trunkManager) update(name string, fn func(*TrunkStatus)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.status[name]; s != nil {
		fn(s)
	}
}

// match finds the trunk an inbound call from ip belongs to. toUser breaks the
// tie between several accounts at the same provider.
func (m *trunkManager) match(ip, toUser string) (store.Trunk, bool) {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return store.Trunk{}, false
	}
	addr = addr.Unmap()
	trunks := m.p.Store.Snapshot().Trunks
	names := make([]string, 0, len(trunks))
	for n := range trunks {
		names = append(names, n)
	}
	slices.Sort(names)
	var found []store.Trunk
	for _, n := range names {
		t := trunks[n]
		if t.Disabled {
			continue
		}
		var resolved []string
		m.update(n, func(s *TrunkStatus) { resolved = s.Addresses })
		for _, a := range append(append([]string{t.Host}, t.AllowedIPs...), resolved...) {
			if pre, err := netip.ParsePrefix(a); err == nil {
				if pre.Contains(addr) {
					found = append(found, t)
					break
				}
			} else if x, err := netip.ParseAddr(a); err == nil && x.Unmap() == addr {
				found = append(found, t)
				break
			}
		}
	}
	if len(found) == 0 {
		return store.Trunk{}, false
	}
	for _, t := range found {
		if t.Username != "" && t.Username == toUser {
			return t, true
		}
	}
	return found[0], true
}

// request prepares an out-of-dialog request toward a trunk.
func (m *trunkManager) request(method sip.RequestMethod, t store.Trunk, uri sip.Uri) *sip.Request {
	req := sip.NewRequest(method, uri)
	transport := strings.ToUpper(t.Transport)
	req.SetTransport(transport)
	dest := net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
	if t.OutboundProxy != "" {
		dest = t.OutboundProxy
	}
	req.SetDestination(dest)
	if transport == "UDP" {
		req.Laddr = m.p.udpAddr // send from the listening port, as NATs expect
	}
	return req
}

func trunkURI(t store.Trunk, user string) sip.Uri {
	params := sip.NewParams()
	if t.Transport != "udp" {
		params.Add("transport", t.Transport)
	}
	u := sip.Uri{Scheme: "sip", User: user, Host: t.Host, UriParams: params}
	if t.Port != 5060 && t.Port != 5061 {
		u.Port = t.Port
	}
	return u
}

func (m *trunkManager) fail(t store.Trunk, registration bool, code int, msg string) {
	no := false
	m.update(t.Name, func(s *TrunkStatus) {
		if registration {
			s.Registered = &no
		} else {
			s.Reachable = &no
		}
		s.LastCode, s.LastError, s.Updated = code, msg, time.Now()
		s.Hint = trace.Explain(code)
		if code == 0 {
			s.Hint = "No reply from the provider. Check host, port, transport, DNS and firewall."
		}
	})
	m.p.Bus.Publish("trunk.error", map[string]any{"trunk": t.Name, "code": code, "error": msg})
}

func (m *trunkManager) register(ctx context.Context, t store.Trunk) {
	domain := t.FromDomain
	if domain == "" {
		domain = t.Host
	}
	authUser := t.AuthUsername
	if authUser == "" {
		authUser = t.Username
	}
	callID := sip.CallIDHeader(newID() + "@engxip")
	seq := uint32(1)
	tag := newID()
	m.update(t.Name, func(s *TrunkStatus) { s.callIDs = []string{string(callID)} })
	transport := strings.ToUpper(t.Transport)

	send := func(ctx context.Context, expires int) (*sip.Response, error) {
		req := m.request(sip.REGISTER, t, trunkURI(t, ""))
		from := &sip.FromHeader{Address: sip.Uri{Scheme: "sip", User: t.Username, Host: domain}, Params: sip.NewParams()}
		from.Params.Add("tag", tag)
		to := &sip.ToHeader{Address: from.Address, Params: sip.NewParams()}
		contact := m.p.contact(transport, t.Host)
		contact.Address.User = t.Username
		id := callID
		req.AppendHeader(from)
		req.AppendHeader(to)
		req.AppendHeader(&id)
		req.AppendHeader(&sip.CSeqHeader{SeqNo: seq, MethodName: sip.REGISTER})
		req.AppendHeader(&contact)
		req.AppendHeader(sip.NewHeader("Expires", strconv.Itoa(expires)))
		res, err := m.p.client.Do(ctx, req, sipgo.ClientRequestRegisterBuild)
		if err == nil && (res.StatusCode == 401 || res.StatusCode == 407) {
			res, err = m.p.client.DoDigestAuth(ctx, req, res, sipgo.DigestAuth{Username: authUser, Password: t.Password})
		}
		if h := req.CSeq(); h != nil {
			seq = h.SeqNo
		}
		seq++
		return res, err
	}

	defer func() { // unregister on shutdown or reconfiguration
		c, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, _ = send(c, 0)
	}()

	retry := 5 * time.Second
	for {
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		res, err := send(c, t.RegisterExpiry)
		cancel()
		var wait time.Duration
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			m.fail(t, true, 0, err.Error())
			wait, retry = retry, min(retry*2, 5*time.Minute)
		case !res.IsSuccess():
			m.fail(t, true, res.StatusCode, res.Reason)
			wait, retry = retry, min(retry*2, 5*time.Minute)
		default:
			granted := t.RegisterExpiry
			if h := res.GetHeader("Expires"); h != nil {
				if n, err := strconv.Atoi(strings.TrimSpace(h.Value())); err == nil && n > 0 {
					granted = n
				}
			}
			yes := true
			m.update(t.Name, func(s *TrunkStatus) {
				s.Registered, s.LastCode, s.LastError, s.Hint, s.Updated = &yes, 200, "", "", time.Now()
			})
			wait, retry = time.Duration(max(granted*8/10, 30))*time.Second, 5*time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// qualify sends OPTIONS to watch reachability and keep NAT mappings open.
func (m *trunkManager) qualify(ctx context.Context, t store.Trunk) {
	for {
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		start := time.Now()
		req := m.request(sip.OPTIONS, t, trunkURI(t, ""))
		res, err := m.p.client.Do(c, req)
		cancel()
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			if errors.Is(err, context.DeadlineExceeded) {
				err = errors.New("OPTIONS timed out")
			}
			m.fail(t, false, 0, err.Error())
		default: // any answer proves the path works
			yes := true
			m.update(t.Name, func(s *TrunkStatus) {
				s.Reachable, s.RTTMS, s.Updated = &yes, time.Since(start).Milliseconds(), time.Now()
				if s.LastCode == 0 {
					s.LastError, s.Hint, s.LastCode = "", "", res.StatusCode
				}
			})
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
}

// TrunkStatuses reports every enabled trunk.
func (p *PBX) TrunkStatuses() []TrunkStatus {
	active := p.activeByTrunk()
	m := p.trunks
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []TrunkStatus{}
	for name, s := range m.status {
		c := *s
		c.ActiveCalls = active[name]
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b TrunkStatus) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// TrunkTrace returns the registration and recent call messages of a trunk.
func (p *PBX) TrunkTrace(name string) []trace.Message {
	m := p.trunks
	m.mu.Lock()
	var ids, addrs []string
	if s := m.status[name]; s != nil {
		ids, addrs = s.callIDs, s.Addresses
	}
	m.mu.Unlock()
	out := p.Trace.Messages(ids...)
	for _, msg := range p.Trace.Search("", 2000) {
		if slices.Contains(addrs, hostOf(msg.Remote)) && !slices.Contains(ids, msg.CallID) {
			out = append(out, msg)
		}
	}
	slices.SortStableFunc(out, func(a, b trace.Message) int { return a.Time.Compare(b.Time) })
	if len(out) > 300 {
		out = out[len(out)-300:]
	}
	return out
}
