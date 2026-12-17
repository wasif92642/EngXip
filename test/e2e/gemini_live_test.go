package e2e

// The example voice agent against the real Gemini Live API, timed from the
// caller's side of a real call. It is skipped unless asked for: it needs a key
// and Node 22, sends audio to Google, and costs money.
//
//	ENGXIP_GEMINI_LIVE=1 GEMINI_API_KEY=... GEMINI_MODEL=... \
//	GEMINI_SPEECH_WAV=question.wav go test -run TestGeminiLive -v ./test/e2e
//
// question.wav is a short spoken question. On WSL, NODE may name node.exe.

import (
	"bufio"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"engxip/internal/media"
)

// line is a caller's phone during a timed call: it sends a frame every 20 ms,
// speech when there is some to say and silence otherwise, as a real phone does,
// and notes when the other side is audible.
type line struct {
	mu        sync.Mutex
	say       []int16
	spoke     time.Time // when the last audible frame of speech was sent
	heard     time.Time // when the last audible frame arrived
	firstBack time.Time // first audible frame since listen
}

func (l *line) run(leg media.Leg, stop <-chan struct{}) {
	go func() {
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			f := make([]int16, media.FrameSize)
			l.mu.Lock()
			l.say = l.say[copy(f, l.say):]
			if loud(f) {
				l.spoke = time.Now()
			}
			l.mu.Unlock()
			_ = leg.Send(f)
		}
	}()
	go func() {
		for {
			select {
			case <-stop:
				return
			case f := <-leg.Audio():
				if !loud(f) {
					continue
				}
				now := time.Now()
				l.mu.Lock()
				l.heard = now
				if l.firstBack.IsZero() {
					l.firstBack = now
				}
				l.mu.Unlock()
			}
		}
	}()
}

func (l *line) state() (saying bool, spoke, heard, first time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.say) > 0, l.spoke, l.heard, l.firstBack
}

// speak says pcm and forgets what was heard before.
func (l *line) speak(pcm []int16) {
	l.mu.Lock()
	l.say, l.firstBack = slices.Clone(pcm), time.Time{}
	l.mu.Unlock()
}

// quiet waits until neither side has made a sound for d.
func (l *line) quiet(t *testing.T, d time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if saying, spoke, heard, _ := l.state(); !saying && time.Since(spoke) > d && time.Since(heard) > d {
			return
		}
	}
	t.Fatal("the line never went quiet")
}

// reply waits for the first audible frame since speak or since the call began.
func (l *line) reply(t *testing.T) time.Time {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, _, _, first := l.state(); !first.IsZero() {
			return first
		}
	}
	t.Fatal("the agent did not answer within 20 s")
	return time.Time{}
}

func median(d []time.Duration) time.Duration {
	slices.Sort(d)
	if len(d) == 0 {
		return 0
	}
	return d[len(d)/2].Round(time.Millisecond)
}

func startAgent(t *testing.T, url string) {
	t.Helper()
	node, script := os.Getenv("NODE"), os.Getenv("AGENT_SCRIPT")
	if node == "" {
		node = "node"
	}
	if script == "" {
		script = "../../examples/gemini-agent/agent.mjs"
	}
	cmd := exec.Command(node, script)
	cmd.Env = append(os.Environ(), "ENGXIP_URL="+url, "ENGXIP_API_KEY="+key,
		"WSLENV=ENGXIP_URL:ENGXIP_API_KEY:GEMINI_API_KEY:GEMINI_MODEL:GEMINI_URL:GEMINI_SILENCE_MS:AGENT_INSTRUCTIONS")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		var once sync.Once
		for sc := bufio.NewScanner(out); sc.Scan(); {
			t.Log("agent:", sc.Text())
			if strings.Contains(sc.Text(), "Waiting for calls") {
				once.Do(func() { close(ready) })
			}
		}
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-done
		_ = cmd.Wait()
	})
	select {
	case <-ready:
	case <-time.After(15 * time.Second):
		t.Fatal("the agent did not start")
	}
}

func TestGeminiLiveLatency(t *testing.T) {
	if os.Getenv("ENGXIP_GEMINI_LIVE") == "" {
		t.Skip("set ENGXIP_GEMINI_LIVE=1 to call the real Gemini Live API")
	}
	question, err := media.ReadWAV(os.Getenv("GEMINI_SPEECH_WAV"))
	if err != nil {
		t.Fatal("GEMINI_SPEECH_WAV:", err)
	}
	s := start(t)
	provider := newPhone(t, "127.0.0.2", "15550100", "x", s.sip)
	s.trunk("carrier", provider, "")
	ext := s.registered("1001", false)
	s.call("POST", "/api/v1/inbound-routes", `{"name":"did","number":"*","destination":"app:assistant"}`, 201)
	s.call("POST", "/api/v1/inbound-routes", `{"name":"ext","trunk":"internal","number":"5000","destination":"app:assistant"}`, 201)
	eventually(t, "trunk", func() bool { return len(s.pbx.TrunkStatuses()) == 1 })
	startAgent(t, s.http.URL)

	for _, from := range []struct {
		name   string
		phone  *phone
		number string
	}{{"DID", provider, "2000"}, {"extension", ext, "5000"}} {
		var answer, greeting, turn []time.Duration
		for range 3 {
			began := time.Now()
			c, code := from.phone.dial(from.number)
			if code != 200 {
				t.Fatalf("%s call refused: %d", from.name, code)
			}
			answered := time.Now()
			answer = append(answer, answered.Sub(began))
			l, stop := &line{}, make(chan struct{})
			l.run(c.leg, stop)
			greeting = append(greeting, l.reply(t).Sub(answered))
			for range 3 {
				l.quiet(t, 1500*time.Millisecond)
				l.speak(question)
				first := l.reply(t)
				saying, spoke, _, _ := l.state()
				if saying || first.Before(spoke) {
					t.Log("the agent started before the question ended; turn not counted")
					continue
				}
				turn = append(turn, first.Sub(spoke))
			}
			close(stop)
			c.hangup(t)
			time.Sleep(time.Second)
		}
		t.Logf("RESULT %s: answered after %v, greeting %v after answer, reply %v after the caller stops (medians; %d replies, fastest %v, slowest %v)",
			from.name, median(answer), median(greeting), median(turn), len(turn), slices.Min(append(turn, time.Hour)).Round(time.Millisecond), slices.Max(append(turn, 0)).Round(time.Millisecond))
	}
}
