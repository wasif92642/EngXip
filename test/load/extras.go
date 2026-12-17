package main

// What a run needs besides phones: certificates, a webhook receiver, and the
// objects behind the -feature scenarios.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"engxip/internal/store"
)

const (
	confDID = "18006" // + three digits of the room
	menuDID = "18007000"
	appDID  = "18008000"
)

// writeCert makes a self-signed certificate for loopback.
func writeCert(dir string) (cert, key string, err error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:    x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		return "", "", err
	}
	raw, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		return "", "", err
	}
	cert, key = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		return "", "", err
	}
	return cert, key, os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: raw}), 0o600)
}

// webhookSink receives the PBX's webhooks, taking delay over each as a real
// receiver across a network would.
func webhookSink(f *feed, delay time.Duration) (url string, stop func(), err error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.count(body)
		time.Sleep(delay)
	})}
	go func() { _ = srv.Serve(ln) }()
	return "http://" + ln.Addr().String() + "/hook", func() { _ = srv.Close() }, nil
}

// addFeature adds what the scenario calls go to, and recording.
func addFeature(o options, d *store.Data) {
	if o.media == mediaSRTP {
		t := d.Trunks["load"]
		t.SRTP = true
		d.Trunks["load"] = t
	}
	switch o.feature {
	case "record":
		t := d.Trunks["load"]
		t.Record = true
		d.Trunks["load"] = t
		for n, e := range d.Extensions {
			e.Record = true
			d.Extensions[n] = e
		}
	case "conference":
		d.Conferences = map[string]store.Conference{}
		for i := range rooms(o) {
			name, did := fmt.Sprintf("room%d", i), fmt.Sprintf("%s%03d", confDID, i)
			d.Conferences[name] = store.Conference{Name: name, Number: fmt.Sprintf("8%03d", i), MaxMembers: o.room}
			d.Inbound[name] = store.InboundRoute{Name: name, Trunk: "load", Number: did, Destination: "conf:" + name}
		}
	case "menu":
		d.IVRs = map[string]store.IVR{"menu": {Name: "menu", DirectDial: true, Timeout: 10, Options: map[string]string{"0": "ext:" + extensionNumber(0)}}}
		d.Inbound["menu"] = store.InboundRoute{Name: "menu", Trunk: "load", Number: menuDID, Destination: "ivr:menu"}
	case "app":
		d.Inbound["app"] = store.InboundRoute{Name: "app", Trunk: "load", Number: appDID, Destination: "app:echo"}
	}
}

func rooms(o options) int {
	most := 0
	for _, l := range o.levels {
		most = max(most, l)
	}
	return (most + o.room - 1) / o.room
}

// recordings describes the call recordings the system under test wrote.
func (s *system) recordings() string {
	pattern := filepath.Join(s.dir, "data", "recordings", "*.wav")
	if s.asterisk != nil {
		pattern = filepath.Join(s.dir, "spool", "monitor", "*.wav")
	}
	files, _ := filepath.Glob(pattern)
	var total int64
	short := 0
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			total += st.Size()
			if st.Size() < 8000 {
				short++
			}
		}
	}
	return fmt.Sprintf("recordings written: %d (%.0f MiB, %d nearly empty)", len(files), float64(total)/(1<<20), short)
}

// logCounts counts warnings the PBX logged about something.
func (s *system) logCounts(what string) int {
	b, _ := os.ReadFile(s.log.Name())
	return strings.Count(string(b), what)
}
