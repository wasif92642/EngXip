package main

// Asterisk as the system under test, for comparison: the same extensions, trunk,
// routes and queue as state() gives Engxip, written as Asterisk
// configuration. It is a private instance with its own directories and ports,
// started and stopped here. An Asterisk already running is never touched:
// every command names our configuration file.

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const asteriskModuleDir = "/usr/lib/x86_64-linux-gnu/asterisk/modules"

// asteriskModules is what these call flows need. Loading only these keeps
// Asterisk's memory and start-up small.
var asteriskModules = []string{
	"res_sorcery_config", "res_sorcery_memory", "res_sorcery_astdb", "res_pjproject",
	"res_pjsip", "res_pjsip_pubsub", "res_pjsip_session", "res_pjsip_sdp_rtp", "chan_pjsip",
	"res_pjsip_authenticator_digest", "res_pjsip_outbound_authenticator_digest",
	"res_pjsip_endpoint_identifier_ip", "res_pjsip_endpoint_identifier_user",
	"res_pjsip_registrar", "res_pjsip_caller_id", "res_pjsip_nat",
	"res_rtp_asterisk", "res_timing_timerfd",
	"bridge_simple", "bridge_native_rtp", "bridge_holding",
	"pbx_config", "app_dial", "app_queue", "res_musiconhold",
	"codec_ulaw", "format_pcm", "format_wav", "cdr_csv",
}

// asteriskExtra adds the modules a scenario needs, so that the others are
// measured with a small Asterisk.
func asteriskExtra(o options) []string {
	var out []string
	if o.media != mediaRTP {
		out = append(out, "res_srtp")
	}
	if o.transport == "WS" || o.transport == "WSS" {
		out = append(out, "res_http_websocket", "res_pjsip_transport_websocket")
	}
	switch o.feature {
	case "record":
		out = append(out, "app_mixmonitor")
	case "conference":
		out = append(out, "bridge_softmix", "app_confbridge")
	}
	return out
}

// asteriskConfig returns the files of the private instance by name.
func asteriskConfig(o options, dir string, providerPort int) map[string]string {
	files := map[string]string{}
	d := func(sub string) string { return filepath.Join(dir, sub) }
	files["asterisk.conf"] = fmt.Sprintf(`[directories]
astetcdir => %s
astmoddir => %s
astvarlibdir => %s
astdbdir => %s
astkeydir => %s
astdatadir => /usr/share/asterisk
astagidir => %s
astspooldir => %s
astrundir => %s
astlogdir => %s
astsbindir => /usr/sbin

[options]
verbose = 0
debug = 0
`, d("etc"), asteriskModuleDir, d("var"), d("db"), d("var"), d("var/agi"), d("spool"), d("run"), d("log"))

	var modules strings.Builder
	modules.WriteString("[modules]\nautoload = no\n")
	for _, m := range append(slices.Clone(asteriskModules), asteriskExtra(o)...) {
		if m == "bridge_native_rtp" && !o.nativeBridge {
			continue
		}
		fmt.Fprintf(&modules, "load = %s.so\n", m)
	}
	files["modules.conf"] = modules.String()

	// Warnings and errors only, as Engxip logs.
	files["logger.conf"] = "[general]\n[logfiles]\nmessages => warning,error\n"
	files["cdr.conf"] = "[general]\nenable = yes\n[csv]\nloguniqueid = yes\n"
	ice := "no"
	if o.media == mediaWeb {
		ice = "yes"
	}
	files["rtp.conf"] = fmt.Sprintf("[general]\nrtpstart = %d\nrtpend = %d\nicesupport = %s\nstrictrtp = yes\n", o.mediaMin, o.mediaMax, ice)
	ports := sipPorts(o.sipPort)
	cert, key := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	switch o.transport {
	case "WS":
		files["http.conf"] = fmt.Sprintf("[general]\nenabled = yes\nbindaddr = 127.0.0.1\nbindport = %d\n", ports["WS"])
	case "WSS":
		files["http.conf"] = fmt.Sprintf("[general]\nenabled = yes\nbindaddr = 127.0.0.1\nbindport = %d\ntlsenable = yes\ntlsbindaddr = 127.0.0.1:%d\ntlscertfile = %s\ntlsprivatekey = %s\n",
			ports["WS"], ports["WSS"], cert, key)
	}
	files["confbridge.conf"] = "[general]\n[default_user]\ntype = user\nquiet = yes\nannounce_only_user = no\n"
	files["musiconhold.conf"] = "[default]\nmode = files\ndirectory = /usr/share/asterisk/moh\n"
	files["manager.conf"] = "[general]\nenabled = no\n"

	// phone and trunk are the extra endpoint settings of the scenario. With
	// SRTP only the trunk encrypts, so that comparison uses inbound calls.
	phone, trunk := "", ""
	if o.transport != "UDP" {
		phone = "rewrite_contact = yes\n"
	}
	if o.media == mediaWeb {
		phone += "webrtc = yes\n"
	}
	if o.media == mediaSRTP {
		trunk = "media_encryption = sdes\n"
	}
	var sip, queues strings.Builder
	fmt.Fprintf(&sip, `[global]
type = global

[udp]
type = transport
protocol = udp
bind = 127.0.0.1:%d

[phone](!)
type = endpoint
context = internal
disallow = all
allow = ulaw
direct_media = no
rtp_symmetric = yes
timers = no
100rel = no
send_connected_line = no
%s
[load]
type = endpoint
context = from-trunk
disallow = all
allow = ulaw,alaw
direct_media = no
timers = no
100rel = no
send_connected_line = no
aors = load
%s
[load]
type = aor
contact = sip:127.0.0.2:%d

[load]
type = identify
endpoint = load
match = 127.0.0.2
`, o.sipPort, phone, trunk, providerPort)
	switch o.transport {
	case "TCP":
		fmt.Fprintf(&sip, "\n[tcp]\ntype = transport\nprotocol = tcp\nbind = 127.0.0.1:%d\n", ports["TCP"])
	case "TLS":
		fmt.Fprintf(&sip, "\n[tls]\ntype = transport\nprotocol = tls\nbind = 127.0.0.1:%d\ncert_file = %s\npriv_key_file = %s\nmethod = tlsv1_2\n", ports["TLS"], cert, key)
	case "WS", "WSS":
		name := strings.ToLower(o.transport)
		fmt.Fprintf(&sip, "\n[%s]\ntype = transport\nprotocol = %s\nbind = 127.0.0.1\n", name, name)
	}
	queues.WriteString("[general]\n\n[load]\nstrategy = ringall\ntimeout = 15\nretry = 1\nringinuse = no\nmusicclass = default\n")
	for i := range o.extensions {
		n := extensionNumber(i)
		fmt.Fprintf(&sip, "\n[%s](phone)\nauth = %s\naors = %s\n[%s]\ntype = auth\nauth_type = userpass\nusername = %s\npassword = %s\n[%s]\ntype = aor\nmax_contacts = 1\nremove_existing = yes\n",
			n, n, n, n, n, password, n)
		if i < o.agents && o.queued > 0 {
			fmt.Fprintf(&queues, "member => PJSIP/%s\n", n)
		}
	}
	files["pjsip.conf"] = sip.String()
	files["queues.conf"] = queues.String()

	// before runs ahead of every call that connects two parties.
	before := ""
	if o.feature == "record" {
		before = "MixMonitor(${UNIQUEID}.wav)\n same => n,"
	}
	conference := ""
	if o.feature == "conference" {
		conference = fmt.Sprintf("exten => _%sXXX,1,Answer()\n same => n,ConfBridge(${EXTEN:%d})\n same => n,Hangup()\n", confDID, len(confDID))
	}
	files["extensions.conf"] = fmt.Sprintf(`[from-trunk]
exten => _%sXXXXX,1,%sDial(PJSIP/${EXTEN:%d},30)
 same => n,Hangup()
exten => %s,1,Answer()
 same => n,Queue(load)
 same => n,Hangup()
%s
[internal]
exten => _%s.,1,%sDial(PJSIP/${EXTEN:%d}@load,30)
 same => n,Hangup()
exten => _XXXXX,1,%sDial(PJSIP/${EXTEN},30)
 same => n,Hangup()
`, didPrefix, before, len(didPrefix), queueDID, conference, outPrefix, before, len(outPrefix), before)
	return files
}

func startAsterisk(o options) (*system, error) {
	dir, err := os.MkdirTemp("", "engxip-load-asterisk-")
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*system, error) {
		os.RemoveAll(dir)
		return nil, err
	}
	for _, sub := range []string{"etc", "var/agi", "db", "spool", "run", "log/cdr-csv"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return fail(err)
		}
	}
	if o.transport == "TLS" || o.transport == "WSS" {
		if _, _, err := writeCert(dir); err != nil {
			return fail(err)
		}
	}
	provider, err := freeUDPPort("127.0.0.2")
	if err != nil {
		return fail(err)
	}
	providerPort = provider
	for name, body := range asteriskConfig(o, dir, provider) {
		if err := os.WriteFile(filepath.Join(dir, "etc", name), []byte(body), 0o600); err != nil {
			return fail(err)
		}
	}
	bin := o.pbxBin
	if bin == "" {
		bin = "/usr/sbin/asterisk"
	}
	conf := filepath.Join(dir, "etc", "asterisk.conf")
	// Asterisk needs as many descriptors as it can get; Go programs raise their
	// own limit, so give Asterisk the same.
	args := []string{"prlimit", "--nofile=65536", bin, "-f", "-C", conf}
	if o.pbxCPUs != "" {
		args = append([]string{"taskset", "-c", o.pbxCPUs}, args...)
	}
	s := &system{
		dir: dir, exited: make(chan error, 1), sipAddr: fmt.Sprintf("127.0.0.1:%d", o.sipPort),
		asterisk: []string{bin, "-C", conf}, ports: sipPorts(o.sipPort),
	}
	if s.log, err = os.Create(filepath.Join(dir, "pbx.log")); err != nil {
		return fail(err)
	}
	s.cmd = exec.Command(args[0], args[1:]...)
	s.cmd.Stdout, s.cmd.Stderr = s.log, s.log
	if err := s.cmd.Start(); err != nil {
		return fail(fmt.Errorf("start Asterisk: %w", err))
	}
	go func() { s.exited <- s.cmd.Wait() }()

	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		select {
		case err := <-s.exited:
			log, _ := os.ReadFile(s.log.Name())
			return fail(fmt.Errorf("Asterisk exited: %v\n%s", err, log))
		default:
		}
		if out, err := s.console("core waitfullybooted"); err == nil && strings.Contains(out, "fully booted") {
			break
		}
		if time.Now().After(deadline) {
			_ = s.cmd.Process.Kill()
			return fail(fmt.Errorf("Asterisk did not start"))
		}
	}
	out, err := s.console("pjsip show transports")
	if err != nil || !strings.Contains(out, s.sipAddr) {
		log, _ := os.ReadFile(filepath.Join(dir, "log", "messages"))
		_ = s.cmd.Process.Kill()
		return fail(fmt.Errorf("Asterisk is not listening on %s: %v\n%s\n%s", s.sipAddr, err, out, log))
	}
	return s, nil
}

// console runs one CLI command on our own instance.
func (s *system) console(command string) (string, error) {
	out, err := exec.Command(s.asterisk[0], append(s.asterisk[1:], "-rx", command)...).CombinedOutput()
	return string(out), err
}

var activeCallsRe = regexp.MustCompile(`(\d+) active calls?\b`)
var activeChannelsRe = regexp.MustCompile(`(\d+) active channels?\b`)

func (s *system) asteriskCount(re *regexp.Regexp) (int, error) {
	out, err := s.console("core show channels count")
	if err != nil {
		return 0, err
	}
	m := re.FindStringSubmatch(out)
	if m == nil {
		return 0, fmt.Errorf("unexpected answer: %q", out)
	}
	return strconv.Atoi(m[1])
}

// threads is what stands next to Engxip's goroutine count.
func threads(pid int) int {
	f, err := os.Open(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "Threads:"); ok {
			n, _ := strconv.Atoi(strings.TrimSpace(v))
			return n
		}
	}
	return 0
}
