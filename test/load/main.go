// Command load measures how many calls one Engxip node carries. It starts a
// PBX as a separate process, then drives it over loopback with a simulated SIP
// trunk and simulated extensions sending real SIP and RTP.
//
// It needs no root and no cgo. See docs/performance.md.
//
//	go run ./test/load -levels 50,100,200
//	go run ./test/load -mode rate -rates 20,50,100
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

type options struct {
	target       string // engxip or asterisk
	nativeBridge bool
	mode         string
	levels       []int
	rates        []int
	duration     time.Duration
	callTime     time.Duration
	cps          int
	extensions   int
	kinds        []string
	queued       int
	agents       int
	pbxBin       string
	pbxCPUs      string
	sockets      int
	pacers       int
	profileDir   string
	jsonOut      string
	sipPort      int
	apiPort      int
	pprofPort    int
	mediaMin     int
	mediaMax     int
	keep         bool
	media        string // rtp, srtp or web (browser phones)
	transport    string // signalling of the extensions
	feature      string // record, conference, menu or app
	room         int
	api          int
	webhookDelay time.Duration
}

// Result is one row of the report.
type Result struct {
	Mode   string `json:"mode"`
	Target int    `json:"target"` // concurrent calls, or calls per second

	Attempted int            `json:"attempted"`
	Answered  int            `json:"answered"`
	Failures  map[string]int `json:"failures,omitempty"`
	Active    int            `json:"active"` // calls the PBX reports during the window
	SetupP50  float64        `json:"setup_p50_ms"`
	SetupP95  float64        `json:"setup_p95_ms"`
	SetupP99  float64        `json:"setup_p99_ms"`

	PacketsSent uint64  `json:"packets_sent"`
	PacketsLost uint64  `json:"packets_lost"`
	LossPct     float64 `json:"loss_pct"`
	AudioP50    float64 `json:"audio_p50_ms"` // one-way delay through the PBX
	AudioP99    float64 `json:"audio_p99_ms"`
	AudioMax    float64 `json:"audio_max_ms"`
	QueuePct    float64 `json:"queue_audio_pct,omitempty"` // hold music received, of 50 packets/s

	PBXCores   float64  `json:"pbx_cpu_cores"`
	PBXRSSMiB  float64  `json:"pbx_rss_mib"`
	Goroutines int      `json:"pbx_goroutines,omitempty"`
	GenCores   float64  `json:"generator_cpu_cores"`
	SystemBusy float64  `json:"system_cpu_busy_pct"`
	UDPDrops   uint64   `json:"udp_receive_buffer_drops"` // whole machine
	SIPDrops   uint64   `json:"pbx_sip_socket_drops"`
	PacerLate  float64  `json:"generator_pacer_late_p99_ms"`
	Stuck      int      `json:"calls_left_after_hangup"`
	Notes      []string `json:"notes,omitempty"`
}

type registration struct {
	Count   int     `json:"count"`
	Failed  int     `json:"failed"`
	Seconds float64 `json:"seconds"`
	PerSec  float64 `json:"per_second"`
	P50     float64 `json:"p50_ms"`
	P99     float64 `json:"p99_ms"`
	Cores   float64 `json:"pbx_cpu_cores"`
}

type report struct {
	Registration registration `json:"registration"`
	Results      []Result     `json:"results"`
}

func ints(s string) ([]int, error) {
	var out []int
	for _, f := range strings.Split(s, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(f))
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("%q is not a positive number", f)
		}
		out = append(out, n)
	}
	return out, nil
}

func parse(args []string) (options, error) {
	var o options
	fs := flag.NewFlagSet("load", flag.ContinueOnError)
	var levels, rates, kinds string
	fs.StringVar(&o.target, "target", "engxip", "system under test: engxip, or asterisk (a private instance)")
	fs.BoolVar(&o.nativeBridge, "asterisk-native-rtp", true, "asterisk: let it forward RTP without processing frames")
	fs.StringVar(&o.mode, "mode", "calls", "calls (hold many calls with audio) or rate (set up and tear down calls)")
	fs.StringVar(&levels, "levels", "50,100,200,400", "calls mode: concurrent calls, in rising order")
	fs.StringVar(&rates, "rates", "10,25,50", "rate mode: new calls per second")
	fs.DurationVar(&o.duration, "duration", 20*time.Second, "measurement time per level or rate")
	fs.DurationVar(&o.callTime, "call-time", time.Second, "rate mode: how long each call lasts")
	fs.IntVar(&o.cps, "cps", 20, "calls mode: new calls per second while ramping")
	fs.IntVar(&o.extensions, "extensions", 2000, "extensions provisioned and registered")
	fs.StringVar(&kinds, "kinds", "inbound,outbound,internal", "call types, used in turn")
	fs.IntVar(&o.queued, "queued", 0, "calls mode: extra callers waiting in a queue whose agents are busy")
	fs.IntVar(&o.agents, "agents", 50, "members of that queue")
	fs.StringVar(&o.pbxBin, "pbx", "", "PBX binary to test (default: build ./cmd/engxip)")
	fs.StringVar(&o.pbxCPUs, "pbx-cpus", "", `pin the PBX to these CPUs with taskset, e.g. "0-3"`)
	fs.IntVar(&o.sockets, "sockets", 4, "SIP sockets per simulated side")
	fs.IntVar(&o.pacers, "pacers", 4, "audio sender threads of the generator; raise it if rows say it could not keep up")
	fs.StringVar(&o.profileDir, "profile", "", "save pprof profiles of each step in this directory")
	fs.StringVar(&o.jsonOut, "json", "", "also write the results to this JSON file")
	fs.IntVar(&o.sipPort, "sip-port", 15060, "SIP port of the PBX under test")
	fs.IntVar(&o.apiPort, "api-port", 18080, "API port of the PBX under test")
	fs.IntVar(&o.pprofPort, "pprof-port", 16060, "profiler port of the PBX under test")
	fs.IntVar(&o.mediaMin, "media-min", 12000, "first media port of the PBX under test")
	fs.IntVar(&o.mediaMax, "media-max", 32000, "last media port of the PBX under test")
	fs.BoolVar(&o.keep, "keep", false, "keep the PBX data directory and log")
	fs.StringVar(&o.media, "media", "rtp", "audio: rtp, srtp (trunk and calling phones encrypt), or web (browser phones: WebRTC)")
	fs.StringVar(&o.transport, "transport", "", "signalling of the extensions: udp, tcp, tls, ws or wss (default udp; ws for -media web)")
	fs.StringVar(&o.feature, "feature", "", "record every call, or send callers to a conference, a menu, or an echoing app")
	fs.IntVar(&o.room, "room", 10, "callers in each conference room")
	fs.IntVar(&o.api, "api", 0, "engxip: REST clients, event subscribers and a webhook receiver active during each window")
	fs.DurationVar(&o.webhookDelay, "webhook-delay", 0, "how long the webhook receiver takes to answer")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	var err error
	if o.levels, err = ints(levels); err != nil {
		return o, fmt.Errorf("-levels: %w", err)
	}
	if o.rates, err = ints(rates); err != nil {
		return o, fmt.Errorf("-rates: %w", err)
	}
	if !slices.IsSorted(o.levels) {
		return o, fmt.Errorf("-levels must rise")
	}
	o.kinds = strings.Split(kinds, ",")
	for _, k := range o.kinds {
		if k != "inbound" && k != "outbound" && k != "internal" {
			return o, fmt.Errorf("-kinds: unknown call type %q", k)
		}
	}
	if o.target != "engxip" && o.target != "asterisk" {
		return o, fmt.Errorf("-target must be engxip or asterisk")
	}
	if o.target == "asterisk" && o.profileDir != "" {
		return o, fmt.Errorf("-profile works only with Engxip")
	}
	if o.mode != "calls" && o.mode != "rate" {
		return o, fmt.Errorf("-mode must be calls or rate")
	}
	if o.extensions < 2 || o.sockets < 1 || o.cps < 1 {
		return o, fmt.Errorf("-extensions must be at least 2, -sockets and -cps at least 1")
	}
	if o.queued > 0 && (o.agents < 1 || o.agents > o.extensions/2) {
		return o, fmt.Errorf("-agents must be between 1 and half of -extensions")
	}
	if o.transport == "" {
		o.transport = "udp"
		if o.media == mediaWeb {
			o.transport = "ws"
		}
	}
	o.transport = strings.ToUpper(o.transport)
	web := o.transport == "WS" || o.transport == "WSS"
	switch {
	case o.media != mediaRTP && o.media != mediaSRTP && o.media != mediaWeb:
		return o, fmt.Errorf("-media must be rtp, srtp or web")
	case !slices.Contains([]string{"UDP", "TCP", "TLS", "WS", "WSS"}, o.transport):
		return o, fmt.Errorf("-transport must be udp, tcp, tls, ws or wss")
	case web != (o.media == mediaWeb):
		return o, fmt.Errorf("-media web goes with -transport ws or wss, and only with them")
	case !slices.Contains([]string{"", "record", "conference", "menu", "app"}, o.feature):
		return o, fmt.Errorf("-feature must be record, conference, menu or app")
	case o.feature != "" && o.feature != "record" && (o.mode != "calls" || o.media != mediaRTP):
		return o, fmt.Errorf("-feature %s needs -mode calls and -media rtp", o.feature)
	case o.feature == "conference" && (o.room < 2 || rooms(o) > 999):
		return o, fmt.Errorf("-room must be at least 2, with at most 999 rooms")
	case o.target == "asterisk" && (o.api > 0 || o.feature == "menu" || o.feature == "app"):
		return o, fmt.Errorf("-api, and the menu and app features, work only with Engxip")
	}
	return o, nil
}

func main() {
	// The SIP library's complaints are noise here: every failed call is counted
	// and reported in the table.
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	o, err := parse(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if _, err := run(o, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "load:", err)
		os.Exit(1)
	}
}

func run(o options, out io.Writer) (report, error) {
	var rep report
	sys, err := start(o)
	if err != nil {
		return rep, err
	}
	defer sys.stop(o.keep, out)

	gen, err := newGenerator(o, sys)
	if err != nil {
		return rep, err
	}
	defer gen.close()

	rep.Registration = gen.registerAll()
	r := rep.Registration
	fmt.Fprintf(out, "registered %d extensions in %.1fs (%.0f/s, p50 %.1f ms, p99 %.1f ms, %d failed, PBX %.2f cores)\n",
		r.Count, r.Seconds, r.PerSec, r.P50, r.P99, r.Failed, r.Cores)

	header(out, o.mode)
	emit := func(res Result) {
		rep.Results = append(rep.Results, res)
		row(out, res)
	}
	switch o.mode {
	case "calls":
		err = gen.runCalls(emit)
	case "rate":
		err = gen.runRates(emit)
	}
	if err != nil {
		return rep, err
	}
	for _, line := range gen.summary() {
		fmt.Fprintln(out, line)
	}
	if o.jsonOut != "" {
		b, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return rep, err
		}
		if err := os.WriteFile(o.jsonOut, b, 0o600); err != nil {
			return rep, err
		}
	}
	return rep, nil
}

func header(out io.Writer, mode string) {
	what := "calls"
	if mode == "rate" {
		what = "calls/s"
	}
	fmt.Fprintf(out, "\n| %s | answered | setup p50/p95/p99 ms | audio lost | delay p50/p99/max ms | PBX cores | PBX RSS MiB | goroutines or threads | gen cores | host busy | UDP drops all/PBX SIP | pacer late p99 ms | left over |\n", what)
	fmt.Fprintln(out, "|---|---|---|---|---|---|---|---|---|---|---|---|---|")
}

func row(out io.Writer, r Result) {
	lost := fmt.Sprintf("%.3f%% (%d)", r.LossPct, r.PacketsLost)
	if r.Mode == "rate" {
		lost = "-"
	}
	fmt.Fprintf(out, "| %d | %d/%d | %.1f/%.1f/%.1f | %s | %.1f/%.1f/%.0f | %.2f | %.0f | %d | %.2f | %.0f%% | %d/%d | %.1f | %d |\n",
		r.Target, r.Answered, r.Attempted, r.SetupP50, r.SetupP95, r.SetupP99, lost,
		r.AudioP50, r.AudioP99, r.AudioMax, r.PBXCores, r.PBXRSSMiB, r.Goroutines, r.GenCores, r.SystemBusy, r.UDPDrops, r.SIPDrops, r.PacerLate, r.Stuck)
	if r.PacerLate > 100 {
		fmt.Fprintln(out, "  the generator could not keep up: these calls carried less audio than asked, so do not compare this row")
	}
	if r.QueuePct > 0 {
		fmt.Fprintf(out, "  queued callers received %.1f%% of the expected hold-music packets\n", r.QueuePct)
	}
	for _, n := range r.Notes {
		fmt.Fprintln(out, "  "+n)
	}
	for k, n := range r.Failures {
		fmt.Fprintf(out, "  %d calls failed: %s\n", n, k)
	}
}
