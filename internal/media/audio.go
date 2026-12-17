// Package media carries audio. Inside the PBX every leg speaks the same
// format: 20 ms frames of 16-bit mono PCM at 8 kHz.
package media

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"math/bits"
	"os"
)

const (
	SampleRate = 8000
	FrameSize  = 160 // samples in 20 ms
)

// G.711 (ITU-T) companding.

func ulawEncode(s int16) byte {
	const bias, clip = 0x84, 32635
	v := int(s)
	sign := 0
	if v < 0 {
		v, sign = -v, 0x80
	}
	v = min(v, clip) + bias
	// The segment is given by the highest set bit, from bit 7 (0) to bit 14 (7).
	// This runs for every sample sent, so no loop.
	exp := bits.Len(uint(v)) - 8
	return ^byte(sign | exp<<4 | (v>>(exp+3))&0x0f)
}

func ulawDecode(b byte) int16 {
	b = ^b
	v := (int(b&0x0f)<<3 + 0x84) << (b >> 4 & 7)
	v -= 0x84
	if b&0x80 != 0 {
		return int16(-v)
	}
	return int16(v)
}

func alawEncode(s int16) byte {
	v := int(s) >> 3
	mask := byte(0xD5)
	if v < 0 {
		mask, v = 0x55, -v-1
	}
	seg := max(0, bits.Len(uint(v))-5) // v is at most 4095, so seg is at most 7
	a := byte(seg << 4)
	if seg < 2 {
		a |= byte(v>>1) & 0x0f
	} else {
		a |= byte(v>>seg) & 0x0f
	}
	return a ^ mask
}

func alawDecode(a byte) int16 {
	a ^= 0x55
	v := int(a&0x0f) << 4
	switch seg := int(a&0x70) >> 4; seg {
	case 0:
		v += 8
	case 1:
		v += 0x108
	default:
		v = (v + 0x108) << (seg - 1)
	}
	if a&0x80 != 0 {
		return int16(v)
	}
	return int16(-v)
}

func encodeG711(codec string, pcm []int16) []byte {
	return appendG711(make([]byte, 0, len(pcm)), codec, pcm)
}

// appendG711 encodes into dst, so the send path can reuse one buffer.
func appendG711(dst []byte, codec string, pcm []int16) []byte {
	if codec == "PCMA" {
		for _, s := range pcm {
			dst = append(dst, alawEncode(s))
		}
		return dst
	}
	for _, s := range pcm {
		dst = append(dst, ulawEncode(s))
	}
	return dst
}

func decodeG711(codec string, b []byte) []int16 {
	return appendDecoded(make([]int16, 0, len(b)), codec, b)
}

// appendDecoded decodes into dst.
func appendDecoded(dst []int16, codec string, b []byte) []int16 {
	if codec == "PCMA" {
		for _, v := range b {
			dst = append(dst, alawDecode(v))
		}
		return dst
	}
	for _, v := range b {
		dst = append(dst, ulawDecode(v))
	}
	return dst
}

// Resample converts between sample rates by averaging (down) or linear
// interpolation (up). That is adequate for speech.
func Resample(in []int16, from, to int) []int16 {
	if from == to || len(in) == 0 {
		return in
	}
	n := len(in) * to / from
	out := make([]int16, n)
	step := float64(from) / float64(to)
	for i := range out {
		pos := float64(i) * step
		j := int(pos)
		if from > to {
			end := min(int(pos+step), len(in))
			sum := 0
			for k := j; k < end; k++ {
				sum += int(in[k])
			}
			out[i] = int16(sum / max(end-j, 1))
			continue
		}
		next := min(j+1, len(in)-1)
		f := pos - float64(j)
		out[i] = int16(float64(in[j])*(1-f) + float64(in[next])*f)
	}
	return out
}

// Bytes converts samples to little-endian PCM.
func Bytes(pcm []int16) []byte {
	b := make([]byte, len(pcm)*2)
	for i, s := range pcm {
		binary.LittleEndian.PutUint16(b[i*2:], uint16(s))
	}
	return b
}

// Samples converts little-endian PCM to samples.
func Samples(b []byte) []int16 {
	s := make([]int16, len(b)/2)
	for i := range s {
		s[i] = int16(binary.LittleEndian.Uint16(b[i*2:]))
	}
	return s
}

// Tone returns ms milliseconds of the mixed frequencies, with short fades.
func Tone(ms int, freqs ...float64) []int16 {
	n := SampleRate * ms / 1000
	out := make([]int16, n)
	for i := range out {
		v := 0.0
		for _, f := range freqs {
			v += math.Sin(2 * math.Pi * f * float64(i) / SampleRate)
		}
		fade := min(1.0, float64(min(i, n-i))/80)
		if len(freqs) > 0 {
			out[i] = int16(v / float64(len(freqs)) * 6000 * fade)
		}
	}
	return out
}

// Silence returns ms milliseconds of silence.
func Silence(ms int) []int16 { return make([]int16, SampleRate*ms/1000) }

// HoldMusic is a generated loop, so no audio files need to be shipped.
func HoldMusic() []int16 {
	var out []int16
	for _, f := range []float64{392, 494, 587, 494, 440, 523, 659, 523} {
		t := Tone(450, f, f/2)
		for i := range t {
			t[i] /= 3
		}
		out = append(append(out, t...), Silence(150)...)
	}
	return append(out, Silence(800)...)
}

// WriteWAV stores 8 kHz mono PCM.
func WriteWAV(path string, pcm []int16) error {
	data := Bytes(pcm)
	h := make([]byte, 44)
	copy(h, "RIFF")
	binary.LittleEndian.PutUint32(h[4:], uint32(36+len(data)))
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:], 16)
	binary.LittleEndian.PutUint16(h[20:], 1) // PCM
	binary.LittleEndian.PutUint16(h[22:], 1) // mono
	binary.LittleEndian.PutUint32(h[24:], SampleRate)
	binary.LittleEndian.PutUint32(h[28:], SampleRate*2)
	binary.LittleEndian.PutUint16(h[32:], 2)
	binary.LittleEndian.PutUint16(h[34:], 16)
	copy(h[36:], "data")
	binary.LittleEndian.PutUint32(h[40:], uint32(len(data)))
	return os.WriteFile(path, append(h, data...), 0o600)
}

// ReadWAV loads a 16-bit mono WAV file and resamples it to 8 kHz.
func ReadWAV(path string) ([]int16, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 50<<20))
	if err != nil {
		return nil, err
	}
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, errors.New("not a WAV file")
	}
	rate := 0
	for off := 12; off+8 <= len(b); {
		id := string(b[off : off+4])
		size := int(binary.LittleEndian.Uint32(b[off+4:]))
		body := b[off+8 : min(off+8+size, len(b))]
		switch id {
		case "fmt ":
			if len(body) < 16 || binary.LittleEndian.Uint16(body) != 1 ||
				binary.LittleEndian.Uint16(body[2:]) != 1 || binary.LittleEndian.Uint16(body[14:]) != 16 {
				return nil, errors.New("WAV must be 16-bit mono PCM")
			}
			rate = int(binary.LittleEndian.Uint32(body[4:]))
			if rate < 4000 || rate > 192000 {
				return nil, errors.New("WAV sample rate must be 4000-192000 Hz")
			}
		case "data":
			if rate == 0 {
				return nil, errors.New("WAV has no format chunk")
			}
			return Resample(Samples(body), rate, SampleRate), nil
		}
		off += 8 + size + size%2
	}
	return nil, errors.New("WAV has no data chunk")
}
