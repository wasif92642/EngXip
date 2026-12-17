package main

// The system under test: a real PBX process with its own data directory, and
// what can be measured about it from outside.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"engxip/internal/store"
)

const (
	apiKey   = "load-test-api-key-0123456789"
	password = "load-test-password"
	realm    = "engxip"

	extBase   = 10000      // first extension number
	didPrefix = "1555"     // inbound number = didPrefix + extension
	queueDID  = "18005550" // inbound number of the queue
	queueNum  = "7000"
	outPrefix = "00" // what extensions dial first to reach the trunk

	clockTick = 100 // USER_HZ, the unit of CPU time in /proc
)

type system struct {
	cmd     *exec.Cmd
	dir     string
	log     *os.File
	exited  chan error
	sipAddr string
	api     string
	pprof   string
	// asterisk is the command that reaches our Asterisk, when it is the system
	// under test instead of Engxip.
	asterisk []string

	ports    map[string]int // SIP port by transport
	hooks    feed           // events received by webhook
	stopHook func()
}

// start runs the system under test.
func start(o options) (*system, error) {
	if o.target == "asterisk" {
		return startAsterisk(o)
	}
	return startPBX(o)
}

func extensionNumber(i int) string { return strconv.Itoa(extBase + i) }

// build compiles the PBX from the module this command is run in.
func build(dir string) (string, error) {
	bin := filepath.Join(dir, "engxip")
	cmd := exec.Command("go", "build", "-trimpath", "-o", bin, "engxip/cmd/engxip")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build the PBX: %w\n%s", err, out)
	}
	return bin, nil
}

// state is the PBX configuration: written straight to the store file, because
// creating thousands of objects through the API is not what is being measured.
func state(o options, providerPort int) store.Data {
	d := store.Data{
		Extensions: map[string]store.Extension{},
		Trunks: map[string]store.Trunk{"load": {
			Name: "load", Host: "127.0.0.2", Port: providerPort, Transport: "udp", Codecs: []string{"PCMU", "PCMA"},
		}},
		Inbound:  map[string]store.InboundRoute{},
		Outbound: map[string]store.OutboundRoute{"out": {Name: "out", Prefix: outPrefix, Strip: len(outPrefix), Trunks: []string{"load"}}},
		Queues:   map[string]store.Queue{},
	}
	var agents []string
	for i := range o.extensions {
		n := extensionNumber(i)
		d.Extensions[n] = store.Extension{
			Number: n, HA1: store.HA1(n, realm, password), AllowOutbound: true, RingTimeout: 30,
		}
		d.Inbound["did-"+n] = store.InboundRoute{Name: "did-" + n, Trunk: "load", Number: didPrefix + n, Destination: "ext:" + n}
		if i < o.agents {
			agents = append(agents, n)
		}
	}
	if o.queued > 0 {
		d.Queues["load"] = store.Queue{Name: "load", Number: queueNum, Members: agents, Strategy: "ringall", RingTimeout: 15, MaxWait: 3600}
		d.Inbound["queue"] = store.InboundRoute{Name: "queue", Trunk: "load", Number: queueDID, Destination: "queue:load"}
	}
	return d
}

func startPBX(o options) (*system, error) {
	dir, err := os.MkdirTemp("", "engxip-load-")
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*system, error) {
		os.RemoveAll(dir)
		return nil, err
	}
	bin := o.pbxBin
	if bin == "" {
		if bin, err = build(dir); err != nil {
			return fail(err)
		}
	}
	s := &system{
		dir: dir, exited: make(chan error, 1),
		sipAddr: fmt.Sprintf("127.0.0.1:%d", o.sipPort),
		api:     fmt.Sprintf("http://127.0.0.1:%d", o.apiPort),
	}
	// The provider listens on the first provider socket, chosen now so that it
	// can be written into the trunk.
	provider, err := freeUDPPort("127.0.0.2")
	if err != nil {
		return fail(err)
	}
	providerPort = provider
	st := state(o, provider)
	addFeature(o, &st)
	b, err := json.Marshal(st)
	if err != nil {
		return fail(err)
	}
	data := filepath.Join(dir, "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		return fail(err)
	}
	if err := os.WriteFile(filepath.Join(data, "state.json"), b, 0o600); err != nil {
		return fail(err)
	}
	s.ports = sipPorts(o.sipPort)
	listen := map[string]string{"TCP": `""`, "WS": `""`, "TLS": `""`, "WSS": `""`}
	if o.transport != "UDP" {
		listen[o.transport] = fmt.Sprintf("127.0.0.1:%d", s.ports[o.transport])
	}
	cfg := fmt.Sprintf("data_dir: %q\nsip:\n  udp: %s\n  tcp: %s\n  ws: %s\n  tls: %s\n  wss: %s\n  realm: %s\n",
		data, s.sipAddr, listen["TCP"], listen["WS"], listen["TLS"], listen["WSS"], realm)
	if o.transport == "TLS" || o.transport == "WSS" {
		cert, key, err := writeCert(dir)
		if err != nil {
			return fail(err)
		}
		cfg += fmt.Sprintf("  cert: %q\n  key: %q\n", cert, key)
	}
	cfg += fmt.Sprintf("media:\n  port_min: %d\n  port_max: %d\napi:\n  listen: 127.0.0.1:%d\n  key: %s\n",
		o.mediaMin, o.mediaMax, o.apiPort, apiKey)
	if o.api > 0 {
		url, stop, err := webhookSink(&s.hooks, o.webhookDelay)
		if err != nil {
			return fail(err)
		}
		s.stopHook = stop
		cfg += fmt.Sprintf("webhooks:\n  - url: %s\n    secret: load\n", url)
	}
	cfgPath := filepath.Join(dir, "engxip.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		return fail(err)
	}

	// The profiler is on for the goroutine count; profiles are only taken with
	// -profile, because taking them costs CPU.
	s.pprof = fmt.Sprintf("http://127.0.0.1:%d/debug/pprof/", o.pprofPort)
	args := []string{bin, "-config", cfgPath, "-pprof", fmt.Sprintf("127.0.0.1:%d", o.pprofPort)}
	if o.profileDir != "" {
		if err := os.MkdirAll(o.profileDir, 0o700); err != nil {
			return fail(err)
		}
	}
	if o.pbxCPUs != "" {
		args = append([]string{"taskset", "-c", o.pbxCPUs}, args...)
	}
	if s.log, err = os.Create(filepath.Join(dir, "pbx.log")); err != nil {
		return fail(err)
	}
	s.cmd = exec.Command(args[0], args[1:]...)
	s.cmd.Stdout, s.cmd.Stderr = s.log, s.log
	if err := s.cmd.Start(); err != nil {
		return fail(fmt.Errorf("start the PBX: %w", err))
	}
	go func() { s.exited <- s.cmd.Wait() }()

	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		select {
		case err := <-s.exited:
			log, _ := os.ReadFile(s.log.Name())
			return fail(fmt.Errorf("the PBX exited: %v\n%s", err, log))
		default:
		}
		// Ask with our key: another server on this port would not accept it.
		if _, err := s.liveCalls(); err == nil {
			return s, nil
		}
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(s.log.Name())
			_ = s.cmd.Process.Kill()
			return fail(fmt.Errorf("the PBX did not answer on %s\n%s", s.api, log))
		}
	}
}

// sipPorts numbers the listeners from the UDP port up.
func sipPorts(udp int) map[string]int {
	return map[string]int{"UDP": udp, "TCP": udp, "TLS": udp + 1, "WS": udp + 2, "WSS": udp + 3}
}

func (s *system) stop(keep bool, out io.Writer) {
	if s.stopHook != nil {
		defer s.stopHook()
	}
	_ = s.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-s.exited:
	case <-time.After(10 * time.Second):
		_ = s.cmd.Process.Kill()
	}
	s.log.Close()
	// Surface what the PBX complained about: it explains most failures.
	logName := s.log.Name()
	if s.asterisk != nil {
		logName = filepath.Join(s.dir, "log", "messages")
	}
	if f, err := os.Open(logName); err == nil {
		defer f.Close()
		counts := map[string]int{}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			var msg string
			switch {
			case strings.Contains(line, "level=WARN"), strings.Contains(line, "level=ERROR"):
				_, msg, _ = strings.Cut(line, "msg=")
			case strings.Contains(line, "] WARNING["), strings.Contains(line, "] ERROR["):
				_, msg, _ = strings.Cut(line, ": ")
			default:
				continue
			}
			if len(msg) > 120 {
				msg = msg[:120]
			}
			counts[msg]++
		}
		shown := 0
		for msg, n := range counts {
			if shown++; shown > 8 {
				break
			}
			fmt.Fprintf(out, "PBX log, %d times: %s\n", n, msg)
		}
	}
	if keep {
		fmt.Fprintln(out, "PBX data and log kept in", s.dir)
		return
	}
	os.RemoveAll(s.dir)
}

var httpClient = &http.Client{Timeout: 90 * time.Second}

func (s *system) liveCalls() (int, error) {
	if s.asterisk != nil {
		return s.asteriskCount(activeCallsRe)
	}
	req, err := http.NewRequest("GET", s.api+"/api/v1/calls", nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	res, err := httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return 0, fmt.Errorf("API status %d", res.StatusCode)
	}
	var calls []struct{ ID string }
	if err := json.NewDecoder(res.Body).Decode(&calls); err != nil {
		return 0, err
	}
	return len(calls), nil
}

// remaining counts what the system still holds after every call was ended.
func (s *system) remaining() (int, error) {
	if s.asterisk != nil {
		return s.asteriskCount(activeChannelsRe)
	}
	return s.liveCalls()
}

// profile saves one pprof profile.
func (s *system) profile(path, name string) error {
	res, err := httpClient.Get(s.pprof + path)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return errors.New("profiler: " + res.Status)
	}
	f, err := os.Create(name)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(f, res.Body)
	return err
}

func (s *system) goroutines() int {
	if s.asterisk != nil {
		return threads(s.cmd.Process.Pid)
	}
	res, err := httpClient.Get(s.pprof + "goroutine?debug=1")
	if err != nil {
		return 0
	}
	defer res.Body.Close()
	line, _ := bufio.NewReader(res.Body).ReadString('\n')
	_, n, _ := strings.Cut(strings.TrimSpace(line), "total ")
	v, _ := strconv.Atoi(n)
	return v
}

func freeUDPPort(ip string) (int, error) {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(ip)})
	if err != nil {
		return 0, err
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port, nil
}

// The readers below use Linux /proc. Elsewhere they report zero.

// cpuSeconds is the CPU time a process has used.
func cpuSeconds(pid int) float64 {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}
	// The command name may contain spaces, so count from its closing bracket.
	f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
	if len(f) < 13 {
		return 0
	}
	user, _ := strconv.ParseFloat(f[11], 64)
	sys, _ := strconv.ParseFloat(f[12], 64)
	return (user + sys) / clockTick
}

func rssMiB(pid int) float64 {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			kb, _ := strconv.ParseFloat(strings.Fields(v)[0], 64)
			return kb / 1024
		}
	}
	return 0
}

// hostCPU returns busy and total CPU time of the whole machine.
func hostCPU() (busy, total float64) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0
	}
	line, _, _ := strings.Cut(string(b), "\n")
	f := strings.Fields(line)
	for i := 1; i < len(f) && i <= 8; i++ {
		v, _ := strconv.ParseFloat(f[i], 64)
		total += v
		if i != 4 && i != 5 { // idle, iowait
			busy += v
		}
	}
	return busy, total
}

// socketDrops counts datagrams dropped because the receive buffer of the socket
// bound to this IPv4 UDP port was full.
func socketDrops(port int) uint64 {
	b, err := os.ReadFile("/proc/net/udp")
	if err != nil {
		return 0
	}
	suffix := fmt.Sprintf(":%04X", port)
	var n uint64
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) > 12 && strings.HasSuffix(f[1], suffix) {
			v, _ := strconv.ParseUint(f[len(f)-1], 10, 64)
			n += v
		}
	}
	return n
}

// udpDrops counts datagrams the kernel threw away because a socket's receive
// buffer was full, anywhere on the machine.
func udpDrops() uint64 {
	b, err := os.ReadFile("/proc/net/snmp")
	if err != nil {
		return 0
	}
	var names []string
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] != "Udp:" {
			continue
		}
		if names == nil {
			names = f
			continue
		}
		for i, n := range names {
			if n == "RcvbufErrors" && i < len(f) {
				v, _ := strconv.ParseUint(f[i], 10, 64)
				return v
			}
		}
	}
	return 0
}
