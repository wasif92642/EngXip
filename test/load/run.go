package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

type generator struct {
	o     options
	sys   *system
	media *mediaEngine

	exts      []*endpoint
	providers []*endpoint
	callees   atomic.Int64 // calls the PBX made to us that are still up

	stats  *apiStats
	events feed // as seen by one subscriber
	placed atomic.Int64
	cancel context.CancelFunc

	mu       sync.Mutex
	failures map[string]int
	setup    []time.Duration
	answered int
	attempts int
	seq      int // picks the type and the parties of the next call
}

type call struct {
	from *endpoint
	leg  *leg
}

func newGenerator(o options, sys *system) (*generator, error) {
	g := &generator{o: o, sys: sys, media: newMediaEngine(o.pacers), failures: map[string]int{}}
	for i := range o.sockets {
		e, err := newEndpoint(g, "127.0.0.1", 0, o.transport, o.media)
		if err != nil {
			return nil, err
		}
		g.exts = append(g.exts, e)
		port := 0
		if i == 0 {
			port = providerPort // where the trunk points
		}
		trunkAudio := mediaRTP
		if o.media == mediaSRTP {
			trunkAudio = mediaSRTP
		}
		p, err := newEndpoint(g, "127.0.0.2", port, "UDP", trunkAudio)
		if err != nil {
			return nil, err
		}
		g.providers = append(g.providers, p)
	}
	ctx, cancel := context.WithCancel(context.Background())
	g.cancel = cancel
	if o.api > 0 {
		g.stats = newAPIStats()
		if err := sys.subscribe(ctx, &g.events, nil); err != nil {
			return nil, err
		}
	}
	if o.feature == "app" {
		var own feed
		err := sys.subscribe(ctx, &own, func(typ, callID string) {
			if typ == "call.app_waiting" {
				go sys.echo(ctx, callID, g.note)
			}
		})
		if err != nil {
			return nil, err
		}
	}
	return g, nil
}

func (g *generator) close() {
	g.cancel()
	close(g.media.stop)
	for _, e := range append(g.exts, g.providers...) {
		e.close()
	}
}

func (g *generator) note(problem string) {
	g.mu.Lock()
	g.failures[problem]++
	g.mu.Unlock()
}

// extension returns the socket an extension lives on.
func (g *generator) extension(i int) *endpoint { return g.exts[i%len(g.exts)] }

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func quantile(d []time.Duration, q float64) float64 {
	if len(d) == 0 {
		return 0
	}
	slices.Sort(d)
	return ms(d[min(int(q*float64(len(d))), len(d)-1)])
}

func (g *generator) registerAll() registration {
	start := time.Now()
	cpu := cpuSeconds(g.sys.cmd.Process.Pid)
	var (
		mu     sync.Mutex
		times  []time.Duration
		failed int
		wg     sync.WaitGroup
	)
	limit := make(chan struct{}, 32)
	for i := range g.o.extensions {
		limit <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-limit }()
			t := time.Now()
			err := g.extension(i).register(extensionNumber(i))
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if failed++; failed == 1 {
					fmt.Fprintln(os.Stderr, "first registration failure:", err)
				}
				return
			}
			times = append(times, time.Since(t))
		}()
	}
	wg.Wait()
	took := time.Since(start).Seconds()
	return registration{
		Count: len(times), Failed: failed, Seconds: took, PerSec: float64(len(times)) / took,
		P50: quantile(times, 0.5), P99: quantile(times, 0.99),
		Cores: (cpuSeconds(g.sys.cmd.Process.Pid) - cpu) / took,
	}
}

// place makes one call of the next type. Callees are taken in turn, so that a
// phone only gets a second call once every phone has one.
func (g *generator) place() (call, error) {
	g.mu.Lock()
	n := g.seq
	g.seq++
	g.attempts++
	g.mu.Unlock()

	// Queue agents are the first extensions and are kept for the queue.
	first, count := 0, g.o.extensions
	if g.o.queued > 0 {
		first, count = g.o.agents, g.o.extensions-g.o.agents
	}
	i := first + n%count
	number := extensionNumber(i)

	var c call
	var err error
	g.placed.Add(1)
	start := time.Now()
	kind := g.o.kinds[n%len(g.o.kinds)]
	if f := g.o.feature; f != "" && f != "record" {
		kind = f
	}
	provider := g.providers[n%len(g.providers)]
	switch kind {
	case "inbound":
		c.from = g.providers[n%len(g.providers)]
		c.leg, err = c.from.dial("441632960000", "", didPrefix+number, dialling{})
	case "outbound":
		c.from = g.extension(i)
		c.leg, err = c.from.dial(number, number, outPrefix+"4416329"+number, dialling{})
	case "internal":
		other := first + (n+count/2)%count
		if other == i {
			other = first + (i-first+1)%count
		}
		caller := extensionNumber(other)
		c.from = g.extension(other)
		c.leg, err = c.from.dial(caller, caller, number, dialling{})
	case "conference":
		// The first caller of a room speaks and the others listen: mixed speech
		// could not be measured.
		o := dialling{silent: n%g.o.room != 0, weight: uint64(g.o.room - 1)}
		c.from = provider
		c.leg, err = c.from.dial("441632960000", "", fmt.Sprintf("%s%03d", confDID, n/g.o.room), o)
	case "menu":
		c.from = provider
		c.leg, err = c.from.dial("441632960000", "", menuDID, dialling{keys: number})
	case "app":
		c.from = provider
		c.leg, err = c.from.dial("441632960000", "", appDID, dialling{})
	}
	g.finish(start, err)
	return c, err
}

func (g *generator) finish(start time.Time, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err != nil {
		g.failures[err.Error()]++
		return
	}
	g.answered++
	g.setup = append(g.setup, time.Since(start))
}

// paced starts n jobs at rate per second and returns once all have finished.
func paced(n, rate int, job func(i int)) {
	var wg sync.WaitGroup
	start := time.Now()
	for i := range n {
		time.Sleep(time.Until(start.Add(time.Duration(i) * time.Second / time.Duration(rate))))
		wg.Add(1)
		go func() {
			defer wg.Done()
			job(i)
		}()
	}
	wg.Wait()
}

// reset forgets the counters of the previous step.
func (g *generator) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failures, g.setup, g.answered, g.attempts = map[string]int{}, nil, 0, 0
}

// measure runs load while taking the numbers of one window of length d.
func (g *generator) measure(res *Result, d time.Duration, tag string, load func()) error {
	pid, self := g.sys.cmd.Process.Pid, os.Getpid()
	w := &window{from: clock(), to: clock() + int64(d)}
	pbx, gen, drops := cpuSeconds(pid), cpuSeconds(self), udpDrops()
	sipDrops := socketDrops(g.o.sipPort)
	busy, total := hostCPU()
	g.media.win.Store(w)

	profiled := make(chan error, 1)
	go func() {
		if g.o.profileDir == "" {
			profiled <- nil
			return
		}
		seconds := max(1, int(d.Seconds())-2)
		profiled <- g.sys.profile(fmt.Sprintf("profile?seconds=%d", seconds), filepath.Join(g.o.profileDir, "cpu-"+tag+".pb.gz"))
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		// The API clients work while the calls do, not after them.
		var wg sync.WaitGroup
		if g.stats != nil {
			wg.Add(1)
			go func() {
				defer wg.Done()
				g.stats.run(g.sys, g.o.api, g.o.extensions, d)
			}()
		}
		if load != nil {
			load()
		}
		wg.Wait()
	}()
	time.Sleep(time.Duration(w.to - clock()))

	took := d.Seconds()
	res.PBXCores = (cpuSeconds(pid) - pbx) / took
	res.GenCores = (cpuSeconds(self) - gen) / took
	res.UDPDrops = udpDrops() - drops
	res.SIPDrops = socketDrops(g.o.sipPort) - sipDrops
	if b, t := hostCPU(); t > total {
		res.SystemBusy = 100 * (b - busy) / (t - total)
	}
	res.PBXRSSMiB = rssMiB(pid)
	<-done
	if g.stats != nil {
		res.Notes = append(res.Notes, g.stats.lines(d)...)
	}
	if g.o.media == mediaWeb {
		res.Notes = append(res.Notes, fmt.Sprintf("browser legs connected: %d of %d", g.media.webConnected.Load(), g.media.webOpened.Load()))
	}

	time.Sleep(time.Second) // let the last packets arrive
	g.media.win.Store(nil)
	sent, received := w.sent.Load(), w.received.Load()
	res.PacketsSent = sent
	// Short calls are torn down while audio is in flight, so loss means nothing
	// in rate mode.
	if res.Mode != "rate" && sent > received {
		res.PacketsLost = sent - received
		res.LossPct = 100 * float64(res.PacketsLost) / float64(sent)
	}
	res.AudioP50, res.AudioP99 = w.delay.quantile(0.5), w.delay.quantile(0.99)
	res.AudioMax = float64(w.delay.max.Load()) / float64(time.Millisecond)
	res.PacerLate = w.late.quantile(0.99)
	if g.o.queued > 0 && g.o.mode == "calls" {
		res.QueuePct = 100 * float64(w.queueRx.Load()) / (float64(g.o.queued) * took / interval.Seconds())
	}
	if err := <-profiled; err != nil {
		return fmt.Errorf("CPU profile: %w", err)
	}
	return nil
}

func (g *generator) fill(res *Result) {
	g.mu.Lock()
	defer g.mu.Unlock()
	res.Attempted, res.Answered = g.attempts, g.answered
	if len(g.failures) > 0 {
		res.Failures = g.failures
	}
	res.SetupP50, res.SetupP95, res.SetupP99 = quantile(g.setup, 0.5), quantile(g.setup, 0.95), quantile(g.setup, 0.99)
}

// snapshots saves the profiles that describe a moment rather than a period.
func (g *generator) snapshots(tag string) error {
	if g.o.profileDir == "" {
		return nil
	}
	for _, p := range []string{"heap", "allocs", "goroutine", "mutex"} {
		if err := g.sys.profile(p, filepath.Join(g.o.profileDir, p+"-"+tag+".pb.gz")); err != nil {
			return fmt.Errorf("%s profile: %w", p, err)
		}
	}
	return nil
}

// hangupAll ends the calls and reports how many the PBX still holds.
func (g *generator) hangupAll(calls []call) int {
	// Queued callers go first: a freed agent would otherwise be rung for every
	// caller still waiting.
	for _, queued := range []bool{true, false} {
		var group []call
		for _, c := range calls {
			if c.leg.stream.queue.Load() == queued {
				group = append(group, c)
			}
		}
		paced(len(group), 200, func(i int) {
			if err := group[i].from.hangup(group[i].leg); err != nil {
				g.note("BYE: " + err.Error())
			}
		})
	}
	left := 0
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		n, err := g.sys.remaining()
		if err == nil {
			left = n + int(g.callees.Load())
			if left == 0 {
				return 0
			}
		}
		if time.Now().After(deadline) {
			return left
		}
	}
}

// summary reports what only the whole run can tell.
func (g *generator) summary() []string {
	var out []string
	if g.o.feature == "record" {
		out = append(out, g.sys.recordings())
	}
	if g.o.api > 0 {
		// Wait until no more events are arriving.
		for last := int64(-1); g.sys.hooks.all.Load() != last; time.Sleep(5 * time.Second) {
			last = g.sys.hooks.all.Load()
		}
		n := g.placed.Load()
		out = append(out,
			fmt.Sprintf("events for %d calls: subscriber got %d started and %d ended; webhook got %d and %d",
				n, g.events.started.Load(), g.events.ended.Load(), g.sys.hooks.started.Load(), g.sys.hooks.ended.Load()),
			fmt.Sprintf("events of every kind: subscriber got %d, webhook got %d", g.events.all.Load(), g.sys.hooks.all.Load()),
			fmt.Sprintf("the PBX logged dropped events %d times", g.sys.logCounts("events dropped")))
	}
	return out
}

// runCalls raises the number of calls held at the same time, step by step.
func (g *generator) runCalls(emit func(Result)) error {
	var mu sync.Mutex
	var calls []call
	keep := func(c call, err error) {
		if err == nil {
			mu.Lock()
			calls = append(calls, c)
			mu.Unlock()
		}
	}
	defer func() { g.hangupAll(calls) }()

	if g.o.queued > 0 {
		// Occupy every agent, then let callers pile up behind them.
		paced(g.o.agents, g.o.cps, func(i int) {
			c := call{from: g.providers[i%len(g.providers)]}
			var err error
			c.leg, err = c.from.dial("441632960000", "", didPrefix+extensionNumber(i), dialling{})
			keep(c, err)
		})
		if len(calls) != g.o.agents {
			return fmt.Errorf("only %d of %d queue agents could be occupied", len(calls), g.o.agents)
		}
		paced(g.o.queued, g.o.cps, func(i int) {
			c := call{from: g.providers[i%len(g.providers)]}
			var err error
			c.leg, err = c.from.dial("441632960001", "", queueDID, dialling{queued: true})
			keep(c, err)
			if err != nil {
				g.note("queue: " + err.Error())
			}
		})
		if len(calls) != g.o.agents+g.o.queued {
			return fmt.Errorf("only %d of %d callers reached the queue", len(calls)-g.o.agents, g.o.queued)
		}
	}
	base := len(calls)

	for n, level := range g.o.levels {
		g.reset()
		have := len(calls) - base
		if level <= have {
			continue
		}
		paced(level-have, g.o.cps, func(int) { keep(g.place()) })
		time.Sleep(3 * time.Second) // settle
		res := Result{Mode: "calls", Target: level}
		g.fill(&res)
		tag := fmt.Sprintf("calls-%d", level)
		if err := g.measure(&res, g.o.duration, tag, nil); err != nil {
			return err
		}
		// Ask after the window: the question itself costs CPU.
		if live, err := g.sys.liveCalls(); err == nil {
			res.Active = live
		} else {
			g.note("API: " + err.Error())
		}
		res.Goroutines = g.sys.goroutines()
		if err := g.snapshots(tag); err != nil {
			return err
		}
		if n == len(g.o.levels)-1 {
			res.Stuck = g.hangupAll(calls)
			calls = nil
		}
		emit(res)
		if res.LossPct > 5 || res.Answered < res.Attempted*9/10 {
			break // past the limit: higher levels would say nothing new
		}
	}
	return nil
}

// runRates sets up and tears down calls at a steady rate.
func (g *generator) runRates(emit func(Result)) error {
	for _, rate := range g.o.rates {
		g.reset()
		res := Result{Mode: "rate", Target: rate}
		tag := fmt.Sprintf("rate-%d", rate)
		n := int(g.o.duration.Seconds() * float64(rate))
		err := g.measure(&res, g.o.duration, tag, func() {
			paced(n, rate, func(int) {
				c, err := g.place()
				if err != nil {
					return
				}
				time.Sleep(g.o.callTime)
				if err := c.from.hangup(c.leg); err != nil {
					g.note("BYE: " + err.Error())
				}
			})
		})
		if err != nil {
			return err
		}
		res.Goroutines = g.sys.goroutines()
		if err := g.snapshots(tag); err != nil {
			return err
		}
		res.Stuck = g.hangupAll(nil)
		g.fill(&res)
		emit(res)
		if res.Answered < res.Attempted*9/10 {
			break
		}
	}
	return nil
}
