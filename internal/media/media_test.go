package media

import (
	"bytes"
	"path/filepath"
	"testing"
)

// Encoding a decoded G.711 byte must give the same sound back.
func TestG711RoundTrip(t *testing.T) {
	for _, codec := range []string{"PCMU", "PCMA"} {
		for i := range 256 {
			want := decodeG711(codec, []byte{byte(i)})
			got := decodeG711(codec, encodeG711(codec, want))
			if got[0] != want[0] {
				t.Fatalf("%s byte %d: %d became %d", codec, i, want[0], got[0])
			}
		}
	}
}

func TestResampleLength(t *testing.T) {
	in := Tone(100, 440)
	for _, rate := range []int{16000, 24000, 48000} {
		up := Resample(in, SampleRate, rate)
		if len(up) != len(in)*rate/SampleRate {
			t.Fatalf("%d Hz: %d samples", rate, len(up))
		}
		if back := Resample(up, rate, SampleRate); len(back) != len(in) {
			t.Fatalf("back from %d Hz: %d samples", rate, len(back))
		}
	}
}

func TestWAVRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.wav")
	in := Tone(50, 440)
	if err := WriteWAV(path, in); err != nil {
		t.Fatal(err)
	}
	out, err := ReadWAV(path)
	if err != nil || len(out) != len(in) || out[100] != in[100] {
		t.Fatalf("read back %d samples, err %v", len(out), err)
	}
}

// A browser putting a call on hold offers sendonly and must get recvonly.
func TestWebRTCHoldDirection(t *testing.T) {
	cfg := WebRTCConfig{PortMin: 43000, PortMax: 43100}
	browser, err := NewWebRTC(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close()
	pbx, err := NewWebRTC(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pbx.Close()
	offer, err := browser.Offer()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ offered, want string }{
		{"sendrecv", "sendrecv"}, {"sendonly", "recvonly"}, {"sendrecv", "sendrecv"},
	} { // talk, hold, resume
		answer, err := pbx.Answer(bytes.Replace(offer, []byte("a=sendrecv"), []byte("a="+c.offered), 1))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(answer, []byte("a="+c.want+"\r\n")) {
			t.Fatalf("offer %s: answer lacks %s:\n%s", c.offered, c.want, answer)
		}
	}
}

func TestParseSDPWithSRTP(t *testing.T) {
	d, err := ParseSDP([]byte("v=0\r\no=- 1 1 IN IP4 192.0.2.9\r\ns=-\r\nc=IN IP4 192.0.2.9\r\nt=0 0\r\n" +
		"m=audio 4000 RTP/SAVP 18 8 101\r\na=rtpmap:101 telephone-event/8000\r\n" +
		"a=crypto:2 AES_CM_128_HMAC_SHA1_80 inline:d0RmdmcmVCspeEc3QGZiNWpVLFJhQX1cfHAwJSoj|2^20\r\na=sendonly\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	c, ok := d.Pick([]string{"PCMU", "PCMA"})
	if !ok || c.Name != "PCMA" || d.DTMFPT != 101 || d.CryptoTag != "2" || len(d.Crypto) != 30 || d.Direction != "sendonly" || d.Port != 4000 {
		t.Fatalf("parsed %+v", d)
	}
}
