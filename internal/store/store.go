// Package store holds the PBX objects. The file backend keeps them in one JSON
// file; a database backend only has to implement Store.
package store

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

type Extension struct {
	Number string `json:"number"`
	Name   string `json:"name,omitempty"`
	// Password is write-only; only the digest hash HA1 is kept.
	Password      string `json:"password,omitempty"`
	HA1           string `json:"ha1,omitempty"`
	Voicemail     bool   `json:"voicemail"`
	AllowOutbound bool   `json:"allow_outbound"`
	RingTimeout   int    `json:"ring_timeout,omitempty"`
	// DND, Forward and Record are call handling preferences.
	DND     bool    `json:"dnd,omitempty"`
	Forward Forward `json:"forward,omitzero"`
	Record  bool    `json:"record,omitempty"`
	// ForwardExternal lets this extension's forwarding send incoming trunk
	// calls to outside numbers, such as a mobile. It is the one exception to
	// "a trunk call never leaves on a trunk", so it is off unless an
	// administrator sets it, and no star code can change it.
	ForwardExternal bool `json:"forward_external,omitempty"`
}

// Trunk describes a connection to a SIP provider or gateway. Every setting
// that differs between providers is a field here, so no provider needs code.
type Trunk struct {
	Name      string `json:"name"`
	Disabled  bool   `json:"disabled,omitempty"`
	Host      string `json:"host"`
	Port      int    `json:"port,omitempty"`
	Transport string `json:"transport,omitempty"` // udp, tcp, tls

	// Credentials. Leave empty for IP-authenticated trunks.
	Username     string `json:"username,omitempty"`
	AuthUsername string `json:"auth_username,omitempty"`
	Password     string `json:"password,omitempty"`

	Register       bool   `json:"register,omitempty"`
	RegisterExpiry int    `json:"register_expiry,omitempty"`
	OutboundProxy  string `json:"outbound_proxy,omitempty"` // host:port

	FromUser   string            `json:"from_user,omitempty"`
	FromDomain string            `json:"from_domain,omitempty"`
	CallerID   string            `json:"caller_id,omitempty"`
	SendPAI    bool              `json:"send_pai,omitempty"`
	SendRPID   bool              `json:"send_rpid,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`

	// AllowedIPs lists the addresses or CIDR ranges inbound calls may come
	// from, in addition to the addresses Host resolves to.
	AllowedIPs []string `json:"allowed_ips,omitempty"`

	Codecs      []string `json:"codecs,omitempty"` // PCMU, PCMA
	SRTP        bool     `json:"srtp,omitempty"`   // SDES-SRTP
	DTMF        string   `json:"dtmf,omitempty"`   // rfc4733 (default) or info
	NAT         bool     `json:"nat,omitempty"`    // reply to the source address, not Contact
	Qualify     bool     `json:"qualify,omitempty"`
	Record      bool     `json:"record,omitempty"` // record every call
	MaxChannels int      `json:"max_channels,omitempty"`

	// Rewrites applied to the number received from this trunk.
	InboundStripPrefix string `json:"inbound_strip_prefix,omitempty"`
	InboundAddPrefix   string `json:"inbound_add_prefix,omitempty"`
}

type InboundRoute struct {
	Name        string `json:"name"`
	Trunk       string `json:"trunk,omitempty"` // empty matches any trunk
	Number      string `json:"number"`          // exact, prefix ending in *, or * alone
	Destination string `json:"destination"`     // ext:, queue:, voicemail:, app:
}

type OutboundRoute struct {
	Name    string   `json:"name"`
	Prefix  string   `json:"prefix"` // longest matching prefix wins; empty matches all
	Strip   int      `json:"strip,omitempty"`
	Prepend string   `json:"prepend,omitempty"`
	Trunks  []string `json:"trunks"` // tried in order (failover)
}

type Queue struct {
	Name        string   `json:"name"`
	Number      string   `json:"number"`
	Members     []string `json:"members"`
	Strategy    string   `json:"strategy,omitempty"` // ringall (default) or roundrobin
	RingTimeout int      `json:"ring_timeout,omitempty"`
	MaxWait     int      `json:"max_wait,omitempty"`
	Fallback    string   `json:"fallback,omitempty"`
}

type Data struct {
	Extensions map[string]Extension     `json:"extensions"`
	Trunks     map[string]Trunk         `json:"trunks"`
	Inbound    map[string]InboundRoute  `json:"inbound_routes"`
	Outbound   map[string]OutboundRoute `json:"outbound_routes"`
	Queues     map[string]Queue         `json:"queues"`

	RingGroups  map[string]RingGroup  `json:"ring_groups"`
	IVRs        map[string]IVR        `json:"ivrs"`
	Hours       map[string]Hours      `json:"hours"`
	Conferences map[string]Conference `json:"conferences"`
	Blocked     map[string]Blocked    `json:"blocked"`
}

// Store is the contract every backend implements.
type Store interface {
	// Snapshot returns the objects as they are now. It is safe to read without
	// locks. It is shared between callers, so it must not be modified: changes
	// go through Update.
	Snapshot() Data
	// Update applies fn atomically; returning an error discards the change.
	Update(fn func(*Data) error) error
}

type File struct {
	mu   sync.Mutex // serialises Update
	path string
	raw  []byte
	// cur is raw decoded. Every call reads the store several times, so decoding
	// happens once per change, not once per read: with thousands of objects a
	// decode takes milliseconds.
	cur atomic.Pointer[Data]
}

func Open(path string) (*File, error) {
	f := &File{path: path}
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var d Data
	if len(b) > 0 {
		if err := json.Unmarshal(b, &d); err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
	}
	d.init()
	if f.raw, err = json.Marshal(d); err != nil {
		return nil, err
	}
	next, err := decode(f.raw)
	if err != nil {
		return nil, err
	}
	f.cur.Store(next)
	return f, nil
}

func decode(raw []byte) (*Data, error) {
	d := new(Data)
	if err := json.Unmarshal(raw, d); err != nil {
		return nil, err
	}
	d.init()
	return d, nil
}

func (d *Data) init() {
	if d.Extensions == nil {
		d.Extensions = map[string]Extension{}
	}
	if d.Trunks == nil {
		d.Trunks = map[string]Trunk{}
	}
	if d.Inbound == nil {
		d.Inbound = map[string]InboundRoute{}
	}
	if d.Outbound == nil {
		d.Outbound = map[string]OutboundRoute{}
	}
	if d.Queues == nil {
		d.Queues = map[string]Queue{}
	}
	if d.RingGroups == nil {
		d.RingGroups = map[string]RingGroup{}
	}
	if d.IVRs == nil {
		d.IVRs = map[string]IVR{}
	}
	if d.Hours == nil {
		d.Hours = map[string]Hours{}
	}
	if d.Conferences == nil {
		d.Conferences = map[string]Conference{}
	}
	if d.Blocked == nil {
		d.Blocked = map[string]Blocked{}
	}
}

func (f *File) Snapshot() Data { return *f.cur.Load() }

func (f *File) Update(fn func(*Data) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, err := decode(f.raw) // a private copy for fn to change
	if err != nil {
		return err
	}
	if err := fn(d); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	// Decode again rather than publishing d: fn may still hold parts of it.
	next, err := decode(raw)
	if err != nil {
		return err
	}
	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, f.path); err != nil {
		return err
	}
	f.raw = raw
	f.cur.Store(next)
	return nil
}

// HA1 returns the MD5 digest hash used by SIP authentication.
func HA1(user, realm, password string) string {
	s := md5.Sum([]byte(user + ":" + realm + ":" + password))
	return hex.EncodeToString(s[:])
}

var (
	numberRe = regexp.MustCompile(`^[0-9]{2,15}$`)
	nameRe   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	dialRe   = regexp.MustCompile(`^[0-9+*#]{0,32}$`)
)

// ValidDestination reports whether s is a destination a route may point at.
// Routes can never point at an outbound trunk: that prevents toll fraud.
func ValidDestination(s string) bool {
	kind, arg, ok := strings.Cut(s, ":")
	return ok && slices.Contains([]string{"ext", "queue", "voicemail", "app", "group", "ivr", "hours", "conf"}, kind) && nameRe.MatchString(arg)
}

// Prepare validates e, applies defaults and hashes a new password. old is the
// stored version, if any.
func (e *Extension) Prepare(realm string, old *Extension) error {
	if !numberRe.MatchString(e.Number) {
		return errors.New("number must be 2-15 digits")
	}
	switch {
	case e.Password != "":
		if len(e.Password) < 10 {
			return errors.New("password must be at least 10 characters")
		}
		e.HA1 = HA1(e.Number, realm, e.Password)
		e.Password = ""
	case old != nil:
		e.HA1 = old.HA1
	default:
		return errors.New("password is required")
	}
	if e.RingTimeout <= 0 {
		e.RingTimeout = 25
	}
	if e.ForwardExternal && !e.AllowOutbound {
		return errors.New("forward_external needs allow_outbound")
	}
	return e.Forward.validate(e.Number)
}

func (t *Trunk) Prepare(old *Trunk) error {
	if !nameRe.MatchString(t.Name) || t.Name == "internal" {
		return errors.New(`name may contain letters, digits, - and _ (not "internal")`)
	}
	if t.Host == "" || strings.ContainsAny(t.Host, " \r\n@;<>") {
		return errors.New("host is required and must be a hostname or IP")
	}
	if t.Transport == "" {
		t.Transport = "udp"
	}
	if !slices.Contains([]string{"udp", "tcp", "tls"}, t.Transport) {
		return errors.New("transport must be udp, tcp or tls")
	}
	if t.Port == 0 {
		t.Port = 5060
		if t.Transport == "tls" {
			t.Port = 5061
		}
	}
	if t.Password == "" && old != nil && t.Username != "" {
		t.Password = old.Password
	}
	if t.Register && (t.Username == "" || t.Password == "") {
		return errors.New("register needs username and password")
	}
	if t.RegisterExpiry <= 0 {
		t.RegisterExpiry = 300
	}
	if len(t.Codecs) == 0 {
		t.Codecs = []string{"PCMU", "PCMA"}
	}
	for i, c := range t.Codecs {
		t.Codecs[i] = strings.ToUpper(c)
		if t.Codecs[i] != "PCMU" && t.Codecs[i] != "PCMA" {
			return errors.New("supported codecs are PCMU and PCMA")
		}
	}
	if t.DTMF != "" && t.DTMF != "rfc4733" && t.DTMF != "info" {
		return errors.New("dtmf must be rfc4733 or info")
	}
	for k, v := range t.Headers {
		if !nameRe.MatchString(k) || strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("invalid header %q", k)
		}
	}
	for _, a := range t.AllowedIPs {
		if _, err := netip.ParsePrefix(a); err != nil {
			if _, err := netip.ParseAddr(a); err != nil {
				return fmt.Errorf("allowed_ips: %q is not an IP or CIDR", a)
			}
		}
	}
	for _, v := range []string{t.Username, t.AuthUsername, t.FromUser, t.FromDomain, t.CallerID, t.OutboundProxy} {
		if strings.ContainsAny(v, " \r\n<>;\"") {
			return errors.New("identity fields must not contain spaces or <>;\"")
		}
	}
	return nil
}

func (r *InboundRoute) Prepare() error {
	if !nameRe.MatchString(r.Name) {
		return errors.New("name may contain letters, digits, - and _")
	}
	if r.Number == "" {
		return errors.New("number is required (use * for any)")
	}
	if !ValidDestination(r.Destination) {
		return errors.New("destination must be ext:, group:, queue:, ivr:, hours:, conf:, voicemail: or app:")
	}
	return nil
}

func (r *OutboundRoute) Prepare() error {
	if !nameRe.MatchString(r.Name) {
		return errors.New("name may contain letters, digits, - and _")
	}
	if !dialRe.MatchString(r.Prefix) || !dialRe.MatchString(r.Prepend) || r.Strip < 0 {
		return errors.New("invalid prefix, prepend or strip")
	}
	if len(r.Trunks) == 0 {
		return errors.New("trunks is required")
	}
	return nil
}

func (q *Queue) Prepare() error {
	if !nameRe.MatchString(q.Name) || !numberRe.MatchString(q.Number) {
		return errors.New("queue needs a name and a 2-15 digit number")
	}
	if q.Strategy == "" {
		q.Strategy = "ringall"
	}
	if q.Strategy != "ringall" && q.Strategy != "roundrobin" {
		return errors.New("strategy must be ringall or roundrobin")
	}
	if q.RingTimeout <= 0 {
		q.RingTimeout = 15
	}
	if q.MaxWait <= 0 {
		q.MaxWait = 120
	}
	if q.Fallback != "" && (!ValidDestination(q.Fallback) || strings.HasPrefix(q.Fallback, "queue:")) {
		return errors.New("fallback must be ext:, voicemail: or app:")
	}
	return nil
}
