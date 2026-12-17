package pbx

import (
	"crypto/hmac"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/icholy/digest"

	"engxip/internal/store"
)

// Binding is one registered device of an extension.
type Binding struct {
	Extension string    `json:"extension"`
	Contact   string    `json:"contact"`
	Source    string    `json:"source"`
	Transport string    `json:"transport"`
	UserAgent string    `json:"user_agent,omitempty"`
	Expires   time.Time `json:"expires"`
	uri       sip.Uri
}

type failures struct {
	n            int
	since, until time.Time
}

type registrar struct {
	p      *PBX
	secret []byte

	mu     sync.Mutex
	binds  map[string]map[string]Binding // extension -> contact
	failed map[string]*failures          // by source IP
}

const (
	nonceLife   = 5 * time.Minute
	maxFailures = 10
	banTime     = 10 * time.Minute
	maxBindings = 5
)

func newRegistrar(p *PBX) *registrar {
	r := &registrar{p: p, secret: make([]byte, 32), binds: map[string]map[string]Binding{}, failed: map[string]*failures{}}
	_, _ = rand.Read(r.secret)
	return r
}

func (r *registrar) nonce(t time.Time) string {
	ts := strconv.FormatInt(t.Unix(), 16)
	m := hmac.New(sha256.New, r.secret)
	m.Write([]byte(ts))
	return ts + "-" + hex.EncodeToString(m.Sum(nil)[:16])
}

func (r *registrar) nonceValid(n string) bool {
	ts, _, _ := strings.Cut(n, "-")
	sec, err := strconv.ParseInt(ts, 16, 64)
	if err != nil {
		return false
	}
	t := time.Unix(sec, 0)
	return time.Since(t) < nonceLife && hmac.Equal([]byte(n), []byte(r.nonce(t)))
}

func (r *registrar) banned(ip string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	f := r.failed[ip]
	return f != nil && time.Now().Before(f.until)
}

func (r *registrar) fail(ip, user string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f := r.failed[ip]
	if f == nil || time.Since(f.since) > time.Minute {
		f = &failures{since: time.Now()}
		r.failed[ip] = f
	}
	f.n++
	slog.Warn("SIP authentication failed", "ip", ip, "user", user, "count", f.n)
	if f.n >= maxFailures {
		f.until = time.Now().Add(banTime)
		r.p.Bus.Publish("security.banned", map[string]any{"ip": ip, "until": f.until})
	}
}

func md5hex(s string) string {
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

// authenticate checks digest credentials and answers the request itself when
// they are missing or wrong. proxy selects 407 (for INVITE) over 401.
func (r *registrar) authenticate(req *sip.Request, tx sip.ServerTransaction, proxy bool) (store.Extension, bool) {
	var none store.Extension
	ip := hostOf(req.Source())
	if r.banned(ip) {
		respond(tx, req, 403, "Forbidden")
		return none, false
	}
	code, reason, challenge, header := 401, "Unauthorized", "WWW-Authenticate", "Authorization"
	if proxy {
		code, reason, challenge, header = 407, "Proxy Authentication Required", "Proxy-Authenticate", "Proxy-Authorization"
	}
	ask := func(stale bool) {
		v := fmt.Sprintf(`Digest realm="%s", nonce="%s", algorithm=MD5, qop="auth"`, r.p.Cfg.SIP.Realm, r.nonce(time.Now()))
		if stale {
			v += ", stale=true"
		}
		respond(tx, req, code, reason, sip.NewHeader(challenge, v))
	}
	h := req.GetHeader(header)
	if h == nil {
		ask(false)
		return none, false
	}
	cred, err := digest.ParseCredentials(h.Value())
	if err != nil {
		respond(tx, req, 400, "Bad Request")
		return none, false
	}
	if !r.nonceValid(cred.Nonce) {
		ask(true)
		return none, false
	}
	from := req.From()
	ext, ok := r.p.Store.Snapshot().Extensions[cred.Username]
	// A device may only act as its own extension.
	if !ok || from == nil || from.Address.User != cred.Username {
		r.fail(ip, cred.Username)
		respond(tx, req, 403, "Forbidden")
		return none, false
	}
	ha2 := md5hex(req.Method.String() + ":" + cred.URI)
	want := md5hex(ext.HA1 + ":" + cred.Nonce + ":" + ha2)
	if cred.QOP != "" {
		want = md5hex(fmt.Sprintf("%s:%s:%08x:%s:%s:%s", ext.HA1, cred.Nonce, cred.Nc, cred.Cnonce, cred.QOP, ha2))
	}
	if subtle.ConstantTimeCompare([]byte(want), []byte(cred.Response)) != 1 {
		r.fail(ip, cred.Username)
		ask(false)
		return none, false
	}
	return ext, true
}

func (r *registrar) onRegister(req *sip.Request, tx sip.ServerTransaction) {
	ext, ok := r.authenticate(req, tx, false)
	if !ok {
		return
	}
	if to := req.To(); to == nil || to.Address.User != ext.Number {
		respond(tx, req, 403, "Forbidden")
		return
	}
	defExpires := 3600
	if h := req.GetHeader("Expires"); h != nil {
		if n, err := strconv.Atoi(strings.TrimSpace(h.Value())); err == nil {
			defExpires = n
		}
	}
	ua := ""
	if h := req.GetHeader("User-Agent"); h != nil {
		ua = h.Value()
	}

	var expiresOut int
	r.mu.Lock()
	m := r.binds[ext.Number]
	if m == nil {
		m = map[string]Binding{}
		r.binds[ext.Number] = m
	}
	for _, h := range req.GetHeaders("Contact") {
		c, ok := h.(*sip.ContactHeader)
		if !ok {
			continue
		}
		if c.Address.Wildcard {
			if defExpires == 0 {
				clear(m)
			}
			continue
		}
		expires := defExpires
		if v, ok := c.Params.Get("expires"); ok {
			if n, err := strconv.Atoi(v); err == nil {
				expires = n
			}
		}
		key := c.Address.String()
		if expires <= 0 {
			delete(m, key)
			continue
		}
		expires = min(max(expires, 60), 3600)
		// A reconnecting WebSocket or NAT rebinding replaces the old entry.
		for k, b := range m {
			if b.Source == req.Source() || time.Now().After(b.Expires) {
				delete(m, k)
			}
		}
		if len(m) >= maxBindings {
			continue
		}
		expiresOut = expires
		m[key] = Binding{
			Extension: ext.Number, Contact: key, Source: req.Source(), Transport: strings.ToUpper(req.Transport()),
			UserAgent: ua, Expires: time.Now().Add(time.Duration(expires) * time.Second), uri: c.Address,
		}
	}
	list := make([]Binding, 0, len(m))
	for _, b := range m {
		list = append(list, b)
	}
	r.mu.Unlock()

	res := sip.NewResponseFromRequest(req, 200, "OK", nil)
	for _, b := range list {
		params := sip.NewParams()
		params.Add("expires", strconv.Itoa(int(time.Until(b.Expires).Seconds())))
		res.AppendHeader(&sip.ContactHeader{Address: b.uri, Params: params})
	}
	res.AppendHeader(sip.NewHeader("Expires", strconv.Itoa(expiresOut)))
	if err := tx.Respond(res); err != nil {
		slog.Warn("REGISTER reply failed", "err", err)
		return
	}
	r.p.Bus.Publish("extension.registration", map[string]any{"extension": ext.Number, "devices": len(list)})
}

// bindings returns the live devices of an extension.
func (r *registrar) bindings(ext string) []Binding {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Binding
	for k, b := range r.binds[ext] {
		if time.Now().After(b.Expires) {
			delete(r.binds[ext], k)
			continue
		}
		out = append(out, b)
	}
	return out
}

// Registrations lists every registered device.
func (p *PBX) Registrations() []Binding {
	out := []Binding{}
	for n := range p.Store.Snapshot().Extensions {
		out = append(out, p.reg.bindings(n)...)
	}
	return out
}
