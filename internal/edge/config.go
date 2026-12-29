// Package edge is hobkeep-edge: the only process in the stack with a
// published port. It is a reverse proxy that
//
//   - routes by Host header and answers 421 to any Host it does not serve,
//     which defeats DNS rebinding from a hostile web page;
//   - refuses state-changing and WebSocket requests whose Origin is not the
//     host's own;
//   - authenticates API clients with per-app keys and swaps them for the
//     gateway's master key, so client keys never reach the gateway and the
//     master key never leaves the stack;
//   - guards the runtime's admin API with a bearer token only the engine
//     holds;
//   - writes a JSON access log with no secrets, query strings or bodies.
package edge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// Host names under Config.Domain.
const (
	SubChat  = "chat"
	SubAPI   = "api"
	SubAdmin = "admin"
	SubDash  = "dash"
)

// DefaultDomain is the parent of every edge host. Browsers resolve
// *.localhost to loopback without DNS (RFC 6761).
const DefaultDomain = "hobkeep.localhost"

// DefaultPort is the edge's published port.
const DefaultPort = 7000

// Config is the edge's configuration file. Secrets are referenced by file
// path, never inlined, so the config can be logged and diffed.
type Config struct {
	// Listen is the address inside the container, e.g. ":7000". Publishing
	// it on 127.0.0.1 only is the Compose generator's job.
	Listen string `json:"listen"`
	// Domain is the parent domain of the chat, api and admin hosts.
	Domain string `json:"domain"`
	// PublicPorts are the ports clients put in the Host header. A Host
	// with any other port is refused.
	PublicPorts []int `json:"public_ports"`

	ChatUpstream string `json:"chat_upstream"`
	APIUpstream  string `json:"api_upstream"`
	// DashUpstream is Grafana, when the dashboards are on. It has its own
	// login.
	DashUpstream  string `json:"dash_upstream,omitempty"`
	AdminUpstream string `json:"admin_upstream"`

	KeysFile       string `json:"keys_file"`
	MasterKeyFile  string `json:"master_key_file"`
	AdminTokenFile string `json:"admin_token_file"`
	// MetricsTokenFile holds a token that may read /metrics on the admin
	// host and nothing else. Optional.
	MetricsTokenFile string `json:"metrics_token_file,omitempty"`
	// LinkTokenFile is set when the model runtime runs outside Docker. The
	// edge then dials nothing for the API and admin hosts: the runtime's
	// side connects to the admin host (see internal/link). Optional.
	LinkTokenFile string `json:"link_token_file,omitempty"`
	// RequireOffline makes the edge refuse every request while its
	// container has a route off its own networks. Linux only.
	RequireOffline bool `json:"require_offline,omitempty"`
	// LoadFile is the engine's sample of how busy the machine is, shown in
	// /metrics. Optional.
	LoadFile string `json:"load_file,omitempty"`
	// PauseFile exists while game mode is on. Optional.
	PauseFile string `json:"pause_file,omitempty"`

	// MaxBodyBytes caps API request bodies the edge buffers to read the
	// model name. Zero means DefaultMaxBody.
	MaxBodyBytes int64 `json:"max_body_bytes,omitempty"`
}

// DefaultMaxBody allows long chat histories and a few inline images.
const DefaultMaxBody = 32 << 20

// LoadConfig reads and validates a config file.
func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path) // #nosec G304 -- operator-supplied config path
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

// Validate checks the config and fills defaults.
func (c *Config) Validate() error {
	if c.Listen == "" {
		c.Listen = ":" + strconv.Itoa(DefaultPort)
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	if c.Domain == "" {
		c.Domain = DefaultDomain
	}
	c.Domain = strings.ToLower(c.Domain)
	if !strings.HasSuffix(c.Domain, ".localhost") && c.Domain != "localhost" {
		// Anything else could resolve off the machine.
		return errors.New("domain must be under .localhost")
	}
	if len(c.PublicPorts) == 0 {
		c.PublicPorts = []int{DefaultPort}
	}
	for _, p := range c.PublicPorts {
		if p < 1 || p > 65535 {
			return fmt.Errorf("public port %d out of range", p)
		}
	}
	for name, u := range map[string]string{"chat_upstream": c.ChatUpstream, "api_upstream": c.APIUpstream, "dash_upstream": c.DashUpstream, "admin_upstream": c.AdminUpstream} {
		if u == "" {
			continue
		}
		pu, err := url.Parse(u)
		if err != nil || pu.Scheme != "http" && pu.Scheme != "https" || pu.Host == "" || pu.User != nil || pu.RawQuery != "" || pu.Fragment != "" {
			return fmt.Errorf("%s: want an http(s) URL with no credentials, query or fragment", name)
		}
	}
	if c.APIUpstream != "" && (c.KeysFile == "" || c.MasterKeyFile == "") {
		return errors.New("api_upstream needs keys_file and master_key_file")
	}
	if c.AdminUpstream != "" && c.AdminTokenFile == "" {
		return errors.New("admin_upstream needs admin_token_file")
	}
	if c.LinkTokenFile != "" && (c.AdminTokenFile == "" || c.APIUpstream == "") {
		return errors.New("link_token_file needs admin_token_file and api_upstream")
	}
	if c.MaxBodyBytes == 0 {
		c.MaxBodyBytes = DefaultMaxBody
	}
	if c.MaxBodyBytes < 1<<10 {
		return errors.New("max_body_bytes too small")
	}
	return nil
}

// readSecret reads a secret file: one line, at least 32 characters.
func readSecret(path string) (string, error) {
	b, err := os.ReadFile(path) // #nosec G304 -- secret path from the edge config
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(b))
	if len(s) < 32 || strings.ContainsAny(s, " \t\r\n") {
		return "", fmt.Errorf("%s: expected one token of at least 32 characters", path)
	}
	return s, nil
}
