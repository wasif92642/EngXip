package pbx

import (
	"strconv"
	"testing"
	"time"
)

func TestSourceCache(t *testing.T) {
	var c sourceCache
	if got := c.to("127.0.0.1"); got != "127.0.0.1" {
		t.Fatal(got)
	}
	// A kept answer is used until it expires, then asked for again.
	c.m["127.0.0.1"] = source{"192.0.2.7", time.Now().Add(time.Minute)}
	if got := c.to("127.0.0.1"); got != "192.0.2.7" {
		t.Fatal("answer not kept: " + got)
	}
	c.m["127.0.0.1"] = source{"192.0.2.7", time.Now().Add(-time.Second)}
	if got := c.to("127.0.0.1"); got != "127.0.0.1" {
		t.Fatal("expired answer used: " + got)
	}
	// It cannot be made to grow without limit.
	for i := range maxSources {
		c.m[strconv.Itoa(i)] = source{}
	}
	c.to("127.0.0.2")
	if len(c.m) > maxSources {
		t.Fatalf("%d entries", len(c.m))
	}
}
