package store

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Forward holds the numbers calls to an extension are sent on to.
type Forward struct {
	Always   string `json:"always,omitempty"`
	Busy     string `json:"busy,omitempty"`
	NoAnswer string `json:"no_answer,omitempty"`
}

// RingGroup rings several extensions at once.
type RingGroup struct {
	Name        string   `json:"name"`
	Number      string   `json:"number"`
	Members     []string `json:"members"`
	RingTimeout int      `json:"ring_timeout,omitempty"`
	Fallback    string   `json:"fallback,omitempty"`
}

// IVR is a menu: a prompt, then the caller's key chooses a destination.
type IVR struct {
	Name   string `json:"name"`
	Number string `json:"number,omitempty"`
	// Prompt names an uploaded recording; empty plays beeps.
	Prompt string `json:"prompt,omitempty"`
	// Options maps one key (0-9, *, #) to a destination.
	Options    map[string]string `json:"options"`
	DirectDial bool              `json:"direct_dial,omitempty"` // callers may key in an extension
	Timeout    int               `json:"timeout,omitempty"`     // seconds to wait for a key
	Retries    int               `json:"retries,omitempty"`
	Fallback   string            `json:"fallback,omitempty"`
}

// Hours routes by time of day, for example to a night service.
type Hours struct {
	Name     string   `json:"name"`
	Number   string   `json:"number,omitempty"`
	Timezone string   `json:"timezone,omitempty"` // IANA name, default UTC
	Days     []string `json:"days"`               // mon ... sun
	Start    string   `json:"start"`              // 09:00
	End      string   `json:"end"`                // 17:00; earlier than start means overnight
	Holidays []string `json:"holidays,omitempty"` // 2026-12-25
	Open     string   `json:"open"`
	Closed   string   `json:"closed"`
}

// Conference is a room several callers talk in together.
type Conference struct {
	Name       string `json:"name"`
	Number     string `json:"number"`
	PIN        string `json:"pin,omitempty"`
	MaxMembers int    `json:"max_members,omitempty"`
}

// Blocked rejects calls from a caller number arriving on a trunk.
type Blocked struct {
	Name   string `json:"name"`
	Number string `json:"number"` // exact, or a prefix ending in *
	Note   string `json:"note,omitempty"`
}

var (
	pinRe     = regexp.MustCompile(`^[0-9]{4,10}$`)
	forwardRe = regexp.MustCompile(`^[0-9+]{2,32}$`)
	days      = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}
)

func (f Forward) validate(own string) error {
	for _, n := range []string{f.Always, f.Busy, f.NoAnswer} {
		if n != "" && (!forwardRe.MatchString(n) || n == own) {
			return fmt.Errorf("forward target %q must be another number", n)
		}
	}
	return nil
}

func optionalDestination(s, field string) error {
	if s != "" && !ValidDestination(s) {
		return fmt.Errorf("%s is not a valid destination", field)
	}
	return nil
}

func (g *RingGroup) Prepare() error {
	if !nameRe.MatchString(g.Name) || !numberRe.MatchString(g.Number) || len(g.Members) == 0 {
		return errors.New("ring group needs a name, a 2-15 digit number and members")
	}
	if g.RingTimeout <= 0 {
		g.RingTimeout = 30
	}
	return optionalDestination(g.Fallback, "fallback")
}

func (v *IVR) Prepare() error {
	if !nameRe.MatchString(v.Name) || (v.Number != "" && !numberRe.MatchString(v.Number)) {
		return errors.New("menu needs a name and, if set, a 2-15 digit number")
	}
	if v.Prompt != "" && !nameRe.MatchString(v.Prompt) {
		return errors.New("prompt is the name of an uploaded recording")
	}
	if len(v.Options) == 0 && !v.DirectDial {
		return errors.New("menu needs options or direct_dial")
	}
	for k, d := range v.Options {
		if len(k) != 1 || !strings.Contains("0123456789*#", k) || !ValidDestination(d) {
			return fmt.Errorf("option %q must be one key with a valid destination", k)
		}
	}
	if v.Timeout <= 0 {
		v.Timeout = 5
	}
	if v.Retries <= 0 {
		v.Retries = 2
	}
	return optionalDestination(v.Fallback, "fallback")
}

func (h *Hours) Prepare() error {
	if !nameRe.MatchString(h.Name) || (h.Number != "" && !numberRe.MatchString(h.Number)) {
		return errors.New("hours need a name and, if set, a 2-15 digit number")
	}
	if _, err := time.LoadLocation(h.Timezone); err != nil {
		return errors.New("unknown timezone")
	}
	for i, d := range h.Days {
		h.Days[i] = strings.ToLower(d)
		if !slices.Contains(days, h.Days[i]) {
			return errors.New("days are mon, tue, wed, thu, fri, sat, sun")
		}
	}
	for _, v := range []string{h.Start, h.End} {
		if _, err := time.Parse("15:04", v); err != nil {
			return errors.New("start and end must be HH:MM")
		}
	}
	for _, v := range h.Holidays {
		if _, err := time.Parse(time.DateOnly, v); err != nil {
			return errors.New("holidays must be YYYY-MM-DD")
		}
	}
	if !ValidDestination(h.Open) || !ValidDestination(h.Closed) {
		return errors.New("open and closed must be destinations")
	}
	return nil
}

// IsOpen reports whether t falls inside the opening hours.
func (h Hours) IsOpen(t time.Time) bool {
	loc, err := time.LoadLocation(h.Timezone)
	if err != nil {
		loc = time.UTC
	}
	t = t.In(loc)
	now := t.Format("15:04")
	day := t
	overnight := h.End <= h.Start
	// The early part of an overnight period belongs to the previous day.
	if overnight && now < h.End {
		day = t.AddDate(0, 0, -1)
	}
	if slices.Contains(h.Holidays, day.Format(time.DateOnly)) || !slices.Contains(h.Days, days[day.Weekday()]) {
		return false
	}
	if overnight {
		return now >= h.Start || now < h.End
	}
	return now >= h.Start && now < h.End
}

func (c *Conference) Prepare() error {
	if !nameRe.MatchString(c.Name) || !numberRe.MatchString(c.Number) {
		return errors.New("conference needs a name and a 2-15 digit number")
	}
	if c.PIN != "" && !pinRe.MatchString(c.PIN) {
		return errors.New("pin must be 4-10 digits")
	}
	if c.MaxMembers <= 0 {
		c.MaxMembers = 20
	}
	return nil
}

func (b *Blocked) Prepare() error {
	n := strings.TrimSuffix(b.Number, "*")
	if !nameRe.MatchString(b.Name) || n == "" || !dialRe.MatchString(n) {
		return errors.New("blocked caller needs a name and a number (a trailing * matches a prefix)")
	}
	return nil
}

// Matches reports whether a caller number is covered by the entry.
func (b Blocked) Matches(caller string) bool {
	if prefix, wild := strings.CutSuffix(b.Number, "*"); wild {
		return strings.HasPrefix(caller, prefix)
	}
	return b.Number == caller
}

// Numbers maps every dialable number to its destination.
func (d Data) Numbers() map[string]string {
	out := map[string]string{}
	for n := range d.Extensions {
		out[n] = "ext:" + n
	}
	for name, q := range d.Queues {
		out[q.Number] = "queue:" + name
	}
	for name, g := range d.RingGroups {
		out[g.Number] = "group:" + name
	}
	for name, v := range d.IVRs {
		if v.Number != "" {
			out[v.Number] = "ivr:" + name
		}
	}
	for name, h := range d.Hours {
		if h.Number != "" {
			out[h.Number] = "hours:" + name
		}
	}
	for name, c := range d.Conferences {
		out[c.Number] = "conf:" + name
	}
	return out
}
