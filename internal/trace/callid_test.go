package trace

import "testing"

func TestCallID(t *testing.T) {
	for msg, want := range map[string]string{
		"INVITE sip:1@pbx SIP/2.0\r\nVia: x\r\nCall-ID: abc@host\r\n\r\n": "abc@host",
		"SIP/2.0 200 OK\r\ncall-id :  xyz \r\n\r\n":                       "xyz",
		"BYE sip:1@pbx SIP/2.0\r\ni: short\r\n\r\n":                       "short",
		"BYE sip:1@pbx SIP/2.0\nCall-ID: bare-newlines\n\n":               "bare-newlines",
		"MESSAGE sip:1@pbx SIP/2.0\r\nTo: x\r\n\r\nCall-ID: in-the-body":  "",
		"INVITE sip:1@pbx SIP/2.0\r\nCall-ID:\r\nTo: x\r\n\r\n":           "",
		"\r\n\r\n": "",
		"":         "",
	} {
		if got := string(callID([]byte(msg))); got != want {
			t.Errorf("%q: got %q, want %q", msg, got, want)
		}
	}
}
