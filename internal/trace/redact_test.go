package trace

import (
	"strings"
	"testing"
)

// Traces are shown through the API, so they must never carry what would let
// someone authenticate or decrypt audio.
func TestRedact(t *testing.T) {
	msg := "INVITE sip:1@pbx SIP/2.0\r\n" +
		`Proxy-Authorization: Digest username="1001", nonce="n", response="0123456789abcdef"` + "\r\n\r\n" +
		"a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:d0RmdmcmVCspeEc3QGZiNWpVLFJhQX1cfHAwJSoj\r\n" +
		"a=crypto:2 AES_CM_128_HMAC_SHA1_80 inline:c2Vjb25kc2VjcmV0c2Vjb25kc2VjcmV0c2Vjb25k|2^20\r\n"
	out := Redact(msg)
	for _, secret := range []string{"0123456789abcdef", "d0Rmdm", "c2Vjb25k"} {
		if strings.Contains(out, secret) {
			t.Fatalf("%q left in:\n%s", secret, out)
		}
	}
	for _, kept := range []string{`username="1001"`, `response="***"`, "inline:***", "|2^20"} {
		if !strings.Contains(out, kept) {
			t.Fatalf("%q missing from:\n%s", kept, out)
		}
	}
	// Each kind on its own.
	if got := Redact(`response="abc"`); got != `response="***"` {
		t.Fatal(got)
	}
	if got := Redact("inline:QUJD"); got != "inline:***" {
		t.Fatal(got)
	}
	plain := "OPTIONS sip:pbx SIP/2.0\r\n\r\n"
	if Redact(plain) != plain {
		t.Fatal("a message without secrets was changed")
	}
}
