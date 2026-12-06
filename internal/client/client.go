// Package client is the CLI/TUI side of the local engine API.
package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/hardware"
)

// baseURL is a placeholder host: every request is dialed to the Unix socket.
const baseURL = "http://hobkeep"

const maxResponseBytes = 1 << 20

// Client talks to the engine over its Unix domain socket.
type Client struct {
	http *http.Client
}

// New returns a client for the engine listening on socketPath.
func New(socketPath string) *Client {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
		Proxy:              nil, // never route local API traffic through a proxy
		MaxIdleConns:       2,
		IdleConnTimeout:    30 * time.Second,
		DisableCompression: true,
	}
	return &Client{http: &http.Client{Transport: tr, Timeout: 30 * time.Second}}
}

// Version returns the engine's version information.
func (c *Client) Version(ctx context.Context) (api.VersionResponse, error) {
	var v api.VersionResponse
	err := c.get(ctx, api.PathVersion, &v)
	return v, err
}

// Hardware returns the engine's view of the machine's hardware.
func (c *Client) Hardware(ctx context.Context) (hardware.Report, error) {
	var r hardware.Report
	err := c.get(ctx, api.PathHardware, &r)
	return r, err
}

// Health reports whether the engine is up.
func (c *Client) Health(ctx context.Context) (api.HealthResponse, error) {
	var h api.HealthResponse
	err := c.get(ctx, api.PathHealth, &h)
	return h, err
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	body := io.LimitReader(resp.Body, maxResponseBytes)
	if resp.StatusCode != http.StatusOK {
		var e api.ErrorResponse
		if json.NewDecoder(body).Decode(&e) == nil && e.Error != "" {
			return fmt.Errorf("engine: %s (HTTP %d)", e.Error, resp.StatusCode)
		}
		return fmt.Errorf("engine: unexpected HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(body).Decode(out); err != nil {
		return fmt.Errorf("engine: decode %s: %w", path, err)
	}
	return nil
}
