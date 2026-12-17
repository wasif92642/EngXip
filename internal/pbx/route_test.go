package pbx

import (
	"testing"

	"engxip/internal/media"
	"engxip/internal/store"
)

func TestOnHold(t *testing.T) {
	for _, c := range []struct {
		d    media.Description
		want bool
	}{
		{media.Description{Direction: "sendrecv", IP: "192.0.2.1"}, false},
		{media.Description{Direction: "sendonly", IP: "192.0.2.1"}, true},
		{media.Description{Direction: "sendrecv", IP: "0.0.0.0"}, true},
		{media.Description{Direction: "sendrecv", IP: "0.0.0.0", WebRTC: true}, false}, // resume from a browser
	} {
		if onHold(c.d) != c.want {
			t.Errorf("%+v: want %v", c.d, c.want)
		}
	}
}

func TestInboundRoutePrecedence(t *testing.T) {
	routes := map[string]store.InboundRoute{
		"any":    {Name: "any", Number: "*", Destination: "ext:1"},
		"prefix": {Name: "prefix", Number: "1555*", Destination: "ext:2"},
		"exact":  {Name: "exact", Number: "15550100", Destination: "ext:3"},
		"trunk":  {Name: "trunk", Trunk: "a", Number: "*", Destination: "ext:4"},
	}
	for _, c := range []struct{ trunk, number, want string }{
		{"b", "999", "ext:1"},
		{"b", "15559999", "ext:2"},
		{"b", "15550100", "ext:3"},
		{"a", "15550100", "ext:4"}, // a route for the trunk beats general ones
	} {
		r, ok := matchInbound(routes, c.trunk, c.number)
		if !ok || r.Destination != c.want {
			t.Errorf("%s/%s: got %q, want %q", c.trunk, c.number, r.Destination, c.want)
		}
	}
}

// Two routes that match equally well must always give the same answer.
func TestInboundRouteTie(t *testing.T) {
	routes := map[string]store.InboundRoute{
		"b": {Name: "b", Number: "1555*", Destination: "ext:2"},
		"a": {Name: "a", Number: "1555*", Destination: "ext:1"},
		"c": {Name: "c", Number: "1555*", Destination: "ext:3"},
	}
	for range 50 {
		if r, ok := matchInbound(routes, "t", "15550100"); !ok || r.Name != "a" {
			t.Fatalf("got %q", r.Name)
		}
	}
	if _, ok := matchInbound(routes, "t", "999"); ok {
		t.Fatal("matched a number no route covers")
	}
}

func TestOutboundLongestPrefix(t *testing.T) {
	routes := map[string]store.OutboundRoute{
		"all":  {Name: "all", Trunks: []string{"a"}},
		"intl": {Name: "intl", Prefix: "00", Strip: 2, Trunks: []string{"b"}},
		"uk":   {Name: "uk", Prefix: "0044", Strip: 2, Trunks: []string{"c"}},
	}
	for number, want := range map[string]string{"5551234": "all", "0012125550100": "intl", "00442079460000": "uk"} {
		if r, ok := matchOutbound(routes, number); !ok || r.Name != want {
			t.Errorf("%s: route %q, want %q", number, r.Name, want)
		}
	}
}
