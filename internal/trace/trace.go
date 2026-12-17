// Package trace keeps the raw SIP messages of recent dialogs and explains
// failures in plain words. It is what makes trunk and call problems debuggable
// through the API, without tcpdump.
package trace

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

type Message struct {
	Time      time.Time `json:"time"`
	Direction string    `json:"direction"` // in or out
	Transport string    `json:"transport"`
	Local     string    `json:"local"`
	Remote    string    `json:"remote"`
	CallID    string    `json:"call_id"`
	Summary   string    `json:"summary"`
	Raw       string    `json:"raw"`
}

const (
	maxDialogs  = 1000
	maxMessages = 200
)

type Recorder struct {
	mu    sync.Mutex
	byID  map[string][]Message
	order []string
}

func NewRecorder() *Recorder { return &Recorder{byID: map[string][]Message{}} }

// SIPTraceRead and SIPTraceWrite implement sip.SIPTracer.
func (r *Recorder) SIPTraceRead(transport, laddr, raddr string, msg []byte) {
	r.add("in", transport, laddr, raddr, msg)
}

func (r *Recorder) SIPTraceWrite(transport, laddr, raddr string, msg []byte) {
	r.add("out", transport, laddr, raddr, msg)
}

var (
	secretRe = regexp.MustCompile(`(response=")[^"]*(")`)
	cryptoRe = regexp.MustCompile(`(inline:)[A-Za-z0-9+/=]+`)
)

// Redact removes authentication responses and SRTP keys from a message.
func Redact(s string) string {
	// Every SIP message passes through here and most hold no secret, so look
	// before running the expressions, which rebuild the whole message.
	if strings.Contains(s, `response="`) {
		s = secretRe.ReplaceAllString(s, `${1}***${2}`)
	}
	if strings.Contains(s, "inline:") {
		s = cryptoRe.ReplaceAllString(s, `${1}***`)
	}
	return s
}

// callID returns the Call-ID header (short form "i") of a message, or nil.
// It is not a regular expression because it runs for every message on the
// goroutine that reads the SIP socket.
func callID(raw []byte) []byte {
	for len(raw) > 0 {
		var line []byte
		line, raw, _ = bytes.Cut(raw, []byte("\n"))
		if len(bytes.TrimRight(line, "\r")) == 0 {
			return nil // end of the headers
		}
		name, value, ok := bytes.Cut(line, []byte(":"))
		if !ok {
			continue
		}
		name = bytes.TrimRight(name, " \t")
		if bytes.EqualFold(name, []byte("Call-ID")) || bytes.EqualFold(name, []byte("i")) {
			if value = bytes.TrimSpace(value); len(value) > 0 {
				return value
			}
		}
	}
	return nil
}

func (r *Recorder) add(dir, transport, laddr, raddr string, raw []byte) {
	id := callID(raw)
	if id == nil {
		return // keep-alives
	}
	line, _, _ := bytes.Cut(raw, []byte("\r\n"))
	msg := Message{
		Time: time.Now().UTC(), Direction: dir, Transport: strings.ToUpper(transport),
		Local: laddr, Remote: raddr, CallID: string(id),
		Summary: string(line), Raw: Redact(string(raw)),
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	list, ok := r.byID[msg.CallID]
	if !ok {
		r.order = append(r.order, msg.CallID)
		if len(r.order) > maxDialogs {
			delete(r.byID, r.order[0])
			r.order = r.order[1:]
		}
	}
	if len(list) < maxMessages {
		r.byID[msg.CallID] = append(list, msg)
	}
}

// Messages returns the messages of the given Call-IDs in time order.
func (r *Recorder) Messages(callIDs ...string) []Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Message
	for _, id := range callIDs {
		out = append(out, r.byID[id]...)
	}
	slices.SortStableFunc(out, func(a, b Message) int { return a.Time.Compare(b.Time) })
	return out
}

// Search returns the latest messages whose peer address or content contains q.
func (r *Recorder) Search(q string, limit int) []Message {
	r.mu.Lock()
	var out []Message
	for _, list := range r.byID {
		for _, m := range list {
			if q == "" || strings.Contains(m.Remote, q) || strings.Contains(m.Raw, q) {
				out = append(out, m)
			}
		}
	}
	r.mu.Unlock()
	slices.SortStableFunc(out, func(a, b Message) int { return a.Time.Compare(b.Time) })
	if len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

// Ladder renders messages as a text sequence diagram.
func Ladder(msgs []Message) string {
	var b strings.Builder
	for _, m := range msgs {
		arrow := "<--"
		if m.Direction == "out" {
			arrow = "-->"
		}
		fmt.Fprintf(&b, "%s  PBX %s %-22s %-4s %s\n", m.Time.Format("15:04:05.000"), arrow, m.Remote, m.Transport, m.Summary)
	}
	return b.String()
}

// Explain turns a SIP failure status into a likely cause and what to check.
func Explain(code int) string {
	switch code {
	case 401, 407:
		return "Authentication failed: check username, auth_username and password; some providers also need from_user or from_domain set to the account."
	case 403:
		return "Forbidden: the provider refused this identity or IP. Check that our public IP is whitelisted, and that caller_id is a number the account owns."
	case 404:
		return "Number not found: check the number format the provider expects (strip/prepend on the outbound route)."
	case 408:
		return "Request timeout: no answer from the far end. Check host, port, transport and firewall."
	case 480:
		return "Temporarily unavailable: the far end is not registered or did not answer."
	case 486, 600:
		return "Busy."
	case 487:
		return "The caller cancelled before anyone answered."
	case 488, 606:
		return "Media rejected: codec or SRTP mismatch. Check the trunk's codecs and srtp settings."
	case 500, 502, 503:
		return "The far end failed or is overloaded. Add a second trunk to the outbound route for failover."
	case 603:
		return "Declined by the called party."
	}
	if code >= 400 {
		return fmt.Sprintf("Call failed with SIP status %d.", code)
	}
	return ""
}
