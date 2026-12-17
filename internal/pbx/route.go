package pbx

import (
	"strings"

	"engxip/internal/store"
)

const internalTrunk = "internal"

// resolve turns a dialled number into a destination, or "" if nothing matches.
// ext is set for internal callers; otherwise the call came in on trunk.
//
// Only internal callers can reach outbound routes, so a call arriving on a
// trunk can never be relayed back out (toll fraud). The one exception is an
// extension's forwarding with forward_external; see forward.
func (p *PBX) resolve(number string, ext *store.Extension, trunk string) string {
	d := p.Store.Snapshot()
	if ext == nil {
		if r, ok := matchInbound(d.Inbound, trunk, number); ok {
			return r.Destination
		}
		return ""
	}
	if dest := featureCode(number, ext.Number); dest != "" {
		return dest
	}
	if dest := internalDestination(d, number); dest != "" {
		return dest
	}
	// Routes for the reserved trunk name "internal" give extensions a number
	// for an application or another destination.
	if r, ok := matchInbound(d.Inbound, internalTrunk, number); ok && r.Trunk == internalTrunk {
		return r.Destination
	}
	if _, ok := matchOutbound(d.Outbound, number); ok && ext.AllowOutbound {
		return "trunk:" + number
	}
	return ""
}

// internalDestination is what a number inside the PBX reaches: an extension,
// queue, ring group, menu, opening hours or conference.
func internalDestination(d store.Data, number string) string {
	// Direct lookups: this runs on every call, so it builds no table.
	if _, ok := d.Extensions[number]; ok {
		return "ext:" + number
	}
	for name, q := range d.Queues {
		if q.Number == number {
			return "queue:" + name
		}
	}
	for name, g := range d.RingGroups {
		if g.Number == number {
			return "group:" + name
		}
	}
	for name, v := range d.IVRs {
		if v.Number == number && number != "" {
			return "ivr:" + name
		}
	}
	for name, h := range d.Hours {
		if h.Number == number && number != "" {
			return "hours:" + name
		}
	}
	for name, c := range d.Conferences {
		if c.Number == number {
			return "conf:" + name
		}
	}
	return ""
}

// matchInbound prefers a route for this trunk over a general one, then an
// exact number over the longest prefix.
func matchInbound(routes map[string]store.InboundRoute, trunk, number string) (store.InboundRoute, bool) {
	// One pass without sorting: with a route per direct number there are
	// thousands, and this runs for every inbound call. Equal matches go to the
	// first name in order, so the answer does not depend on map iteration.
	var best store.InboundRoute
	bestName, score := "", -1
	for n, r := range routes {
		if r.Trunk != "" && r.Trunk != trunk {
			continue
		}
		s := -1
		if prefix, wild := strings.CutSuffix(r.Number, "*"); wild {
			if strings.HasPrefix(number, prefix) {
				s = len(prefix)
			}
		} else if r.Number == number {
			s = 1000
		}
		if s >= 0 && r.Trunk != "" {
			s += 10000
		}
		if s >= 0 && (s > score || (s == score && n < bestName)) {
			best, bestName, score = r, n, s
		}
	}
	return best, score >= 0
}

func matchOutbound(routes map[string]store.OutboundRoute, number string) (store.OutboundRoute, bool) {
	var best store.OutboundRoute
	found := false
	for _, r := range routes {
		if !strings.HasPrefix(number, r.Prefix) || len(number) < r.Strip {
			continue
		}
		if !found || len(r.Prefix) > len(best.Prefix) || (len(r.Prefix) == len(best.Prefix) && r.Name < best.Name) {
			best, found = r, true
		}
	}
	return best, found
}
