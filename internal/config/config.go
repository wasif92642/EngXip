// Package config loads the server settings. PBX objects (extensions, trunks,
// queues, routes) are not here: they live in the store and are managed through
// the REST API.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

type SIP struct {
	UDP string `yaml:"udp"`
	TCP string `yaml:"tcp"`
	WS  string `yaml:"ws"`
	TLS string `yaml:"tls"`
	WSS string `yaml:"wss"`
	// Cert and Key are required for TLS and WSS.
	Cert string `yaml:"cert"`
	Key  string `yaml:"key"`
	// Realm is used for digest authentication of extensions.
	Realm string `yaml:"realm"`
	// ExternalIP is the public address advertised to peers outside the LAN.
	ExternalIP string `yaml:"external_ip"`
}

type Media struct {
	PortMin int `yaml:"port_min"`
	PortMax int `yaml:"port_max"`
}

type API struct {
	Listen string `yaml:"listen"`
	Key    string `yaml:"key"`
	Cert   string `yaml:"cert"`
	CertK  string `yaml:"cert_key"`
}

type Webhook struct {
	URL    string `yaml:"url"`
	Secret string `yaml:"secret"`
}

type Config struct {
	SIP        SIP       `yaml:"sip"`
	Media      Media     `yaml:"media"`
	API        API       `yaml:"api"`
	Webhooks   []Webhook `yaml:"webhooks"`
	DataDir    string    `yaml:"data_dir"`
	AppTimeout int       `yaml:"app_timeout"` // seconds to wait for an app to attach
}

func Default() Config {
	return Config{
		SIP:        SIP{UDP: "0.0.0.0:5060", TCP: "0.0.0.0:5060", WS: "0.0.0.0:5066", Realm: "engxip"},
		Media:      Media{PortMin: 20000, PortMax: 30000},
		API:        API{Listen: "127.0.0.1:8080"},
		DataDir:    "data",
		AppTimeout: 20,
	}
}

// Load reads the YAML file over the defaults. A missing file is not an error.
// ENGXIP_API_KEY overrides api.key. When no key is set, one is generated and
// saved to <data_dir>/api_key.
func Load(path string) (Config, error) {
	c := Default()
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return c, err
	default:
		dec := yaml.NewDecoder(strings.NewReader(string(b)))
		dec.KnownFields(true)
		if err := dec.Decode(&c); err != nil {
			return c, fmt.Errorf("parse %s: %w", path, err)
		}
	}
	if err := os.MkdirAll(c.DataDir, 0o700); err != nil {
		return c, err
	}
	if k := os.Getenv("ENGXIP_API_KEY"); k != "" {
		c.API.Key = k
	}
	if c.API.Key == "" {
		p := filepath.Join(c.DataDir, "api_key")
		if b, err := os.ReadFile(p); err == nil {
			c.API.Key = strings.TrimSpace(string(b))
		} else {
			raw := make([]byte, 24)
			if _, err := rand.Read(raw); err != nil {
				return c, err
			}
			c.API.Key = hex.EncodeToString(raw)
			if err := os.WriteFile(p, []byte(c.API.Key+"\n"), 0o600); err != nil {
				return c, err
			}
		}
	}
	if len(c.API.Key) < 16 {
		return c, errors.New("api.key must be at least 16 characters")
	}
	return c, nil
}
