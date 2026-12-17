package main

import "testing"

func TestPprofOnlyOnLoopback(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", ":0", "192.0.2.1:6060", "localhost:6060", "nonsense"} {
		if err := servePprof(addr); err == nil {
			t.Errorf("%q was accepted", addr)
		}
	}
	if err := servePprof("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
}
