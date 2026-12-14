// Package client is the CLI/TUI side of the local engine API.
package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"time"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/apikey"
	"github.com/hobkeep/hobkeep/internal/doctor"
	"github.com/hobkeep/hobkeep/internal/egress"
	"github.com/hobkeep/hobkeep/internal/hardware"
	"github.com/hobkeep/hobkeep/internal/models"
	"github.com/hobkeep/hobkeep/internal/stack"
	"github.com/hobkeep/hobkeep/internal/storage"
)

// baseURL is a placeholder host: every request is dialed to the Unix socket.
const baseURL = "http://hobkeep"

const maxResponseBytes = 1 << 20

// Client talks to the engine over its Unix domain socket.
type Client struct {
	http *http.Client
	// long has no overall timeout, for hobkeep up; the caller's context
	// bounds it.
	long *http.Client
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
	return &Client{
		http: &http.Client{Transport: tr, Timeout: 30 * time.Second},
		long: &http.Client{Transport: tr},
	}
}

// Proxy forwards requests to the engine as they are.
func (c *Client) Proxy() http.Handler {
	return &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host, r.Out.Host = "http", "hobkeep", ""
		},
		Transport: c.long.Transport,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(api.ErrorResponse{Error: "the hobkeep engine does not answer: " + err.Error()})
		},
		ErrorLog: log.New(io.Discard, "", 0), // would print into the terminal
	}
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
	return c.do(ctx, c.http, http.MethodGet, path, nil, out)
}

func (c *Client) post(ctx context.Context, hc *http.Client, path string, in, out any) error {
	return c.do(ctx, hc, http.MethodPost, path, in, out)
}

func (c *Client) do(ctx context.Context, hc *http.Client, method, path string, in, out any) error {
	resp, err := c.send(ctx, hc, method, path, in)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(out); err != nil {
		return fmt.Errorf("engine: decode %s: %w", path, err)
	}
	return nil
}

// send makes a request and returns the response if it is 2xx, or the
// engine's error otherwise.
func (c *Client) send(ctx context.Context, hc *http.Client, method, path string, in any) (*http.Response, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, baseURL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	return nil, readError(resp)
}

func readError(resp *http.Response) error {
	var e api.ErrorResponse
	if json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&e) == nil && e.Error != "" {
		return fmt.Errorf("engine: %s (HTTP %d)", e.Error, resp.StatusCode)
	}
	return fmt.Errorf("engine: unexpected HTTP %d", resp.StatusCode)
}

// StackUp starts the stack and calls progress with each line of output.
func (c *Client) StackUp(ctx context.Context, req api.StackUpRequest, progress func(string)) (*stack.UpResult, error) {
	resp, err := c.send(ctx, c.long, http.MethodPost, api.PathStackUp, req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var ev api.StackEvent
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			return nil, fmt.Errorf("engine: bad progress line: %w", err)
		}
		switch {
		case ev.Error != "":
			return nil, fmt.Errorf("engine: %s", ev.Error)
		case ev.Result != nil:
			return ev.Result, nil
		case progress != nil:
			progress(ev.Progress)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New("engine: stream ended without a result")
}

// StackDown stops the stack.
func (c *Client) StackDown(ctx context.Context) error {
	var out api.StackDownResponse
	return c.post(ctx, c.long, api.PathStackDown, struct{}{}, &out)
}

// Game reports whether game mode is on.
func (c *Client) Game(ctx context.Context) (api.GameStatus, error) {
	var out api.GameStatus
	err := c.get(ctx, api.PathGame, &out)
	return out, err
}

// GameList changes the games to watch for.
func (c *Client) GameList(ctx context.Context, req api.GameListRequest) (api.GameStatus, error) {
	var out api.GameStatus
	err := c.post(ctx, c.long, api.PathGameList, req, &out)
	return out, err
}

// GamePause turns game mode on.
func (c *Client) GamePause(ctx context.Context, req api.GamePauseRequest) (api.GameStatus, error) {
	var out api.GameStatus
	err := c.post(ctx, c.long, api.PathGamePause, req, &out)
	return out, err
}

// GameResume turns game mode off.
func (c *Client) GameResume(ctx context.Context) (api.GameStatus, error) {
	var out api.GameStatus
	err := c.post(ctx, c.long, api.PathGameResume, struct{}{}, &out)
	return out, err
}

// StackStatus lists the stack's containers.
func (c *Client) StackStatus(ctx context.Context) ([]stack.ServiceStatus, error) {
	var out []stack.ServiceStatus
	err := c.get(ctx, api.PathStackStatus, &out)
	return out, err
}

// Logs returns the services' log lines, oldest first.
func (c *Client) Logs(ctx context.Context, q stack.LogQuery) ([]stack.LogLine, error) {
	v := url.Values{"service": {q.Service}, "lines": {strconv.Itoa(q.Lines)}}
	if !q.Since.IsZero() {
		v.Set("since", q.Since.Format(time.RFC3339Nano))
	}
	resp, err := c.send(ctx, c.http, http.MethodGet, api.PathLogs+"?"+v.Encode(), nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var out []stack.LogLine
	for dec := json.NewDecoder(resp.Body); ; {
		var l stack.LogLine
		if err := dec.Decode(&l); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return nil, fmt.Errorf("engine: read logs: %w", err)
		}
		out = append(out, l)
	}
}

// KeysList lists API key records.
func (c *Client) KeysList(ctx context.Context) ([]apikey.Record, error) {
	var out []apikey.Record
	err := c.get(ctx, api.PathKeys, &out)
	return out, err
}

// KeysCreate creates a key.
func (c *Client) KeysCreate(ctx context.Context, req api.KeyCreateRequest) (api.NewKeyResponse, error) {
	var out api.NewKeyResponse
	err := c.post(ctx, c.http, api.PathKeys, req, &out)
	return out, err
}

// KeysRevoke revokes a key by id or label.
func (c *Client) KeysRevoke(ctx context.Context, ref string) (apikey.Record, error) {
	var out apikey.Record
	err := c.post(ctx, c.http, api.PathKeys+"/"+url.PathEscape(ref)+"/revoke", struct{}{}, &out)
	return out, err
}

// KeysRotate replaces a key.
func (c *Client) KeysRotate(ctx context.Context, ref string, grace time.Duration) (api.NewKeyResponse, error) {
	var out api.NewKeyResponse
	err := c.post(ctx, c.http, api.PathKeys+"/"+url.PathEscape(ref)+"/rotate",
		api.KeyRotateRequest{GraceSeconds: int64(grace / time.Second)}, &out)
	return out, err
}

// Models lists installed files and the catalog.
func (c *Client) Models(ctx context.Context) (api.ModelsResponse, error) {
	var out api.ModelsResponse
	err := c.get(ctx, api.PathModels, &out)
	return out, err
}

// ModelsPull downloads a catalog model, calling progress with each line.
func (c *Client) ModelsPull(ctx context.Context, req api.ModelsPullRequest, progress func(string)) (*models.Result, error) {
	ev, err := c.modelsStream(ctx, api.PathModelsPull, req, progress)
	return ev.Result, err
}

// ModelsVerify re-hashes the installed models, calling progress with each
// line.
func (c *Client) ModelsVerify(ctx context.Context, progress func(string)) ([]models.VerifiedFile, error) {
	ev, err := c.modelsStream(ctx, api.PathModelsVerify, struct{}{}, progress)
	if err != nil {
		return nil, err
	}
	if ev.Verified == nil {
		return nil, errors.New("engine: no verify result")
	}
	return ev.Verified.Files, nil
}

// modelsStream posts req and returns the event that ends the stream.
func (c *Client) modelsStream(ctx context.Context, path string, req any, progress func(string)) (api.ModelsEvent, error) {
	resp, err := c.send(ctx, c.long, http.MethodPost, path, req)
	if err != nil {
		return api.ModelsEvent{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var ev api.ModelsEvent
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			return api.ModelsEvent{}, fmt.Errorf("engine: bad progress line: %w", err)
		}
		switch {
		case ev.Error != "":
			return api.ModelsEvent{}, fmt.Errorf("engine: %s", ev.Error)
		case ev.Result != nil || ev.Verified != nil:
			return ev, nil
		case progress != nil:
			progress(ev.Progress)
		}
	}
	if err := sc.Err(); err != nil {
		return api.ModelsEvent{}, err
	}
	return api.ModelsEvent{}, errors.New("engine: stream ended without a result")
}

// UpdateStatus reports the catalog in use and the signed bundle's state.
func (c *Client) UpdateStatus(ctx context.Context) (api.UpdateStatus, error) {
	var out api.UpdateStatus
	err := c.get(ctx, api.PathUpdate, &out)
	return out, err
}

// UpdateCheck asks the engine to check the signed catalog now. A failed
// check is reported in the result's Error, not as an error.
func (c *Client) UpdateCheck(ctx context.Context) (api.UpdateStatus, error) {
	var out api.UpdateStatus
	err := c.post(ctx, c.long, api.PathUpdateCheck, struct{}{}, &out)
	return out, err
}

// Storage describes the models folder and its drive.
func (c *Client) Storage(ctx context.Context) (storage.Status, error) {
	var out storage.Status
	err := c.get(ctx, api.PathStorage, &out)
	return out, err
}

// SetModelsDir changes the models folder.
func (c *Client) SetModelsDir(ctx context.Context, path string) (storage.Status, error) {
	var out storage.Status
	err := c.post(ctx, c.http, api.PathStorageModelsDir, api.StorageModelsDirRequest{Path: path}, &out)
	return out, err
}

// EgressQuery selects egress events.
type EgressQuery struct {
	All    bool
	Since  time.Duration // 0 for every event kept
	Follow bool
}

// Egress streams egress events from the engine's logs, calling fn for
// each, until the stream ends, fn fails, or ctx is done.
func (c *Client) Egress(ctx context.Context, q EgressQuery, fn func(egress.Event) error) error {
	v := url.Values{}
	v.Set("all", strconv.FormatBool(q.All))
	v.Set("follow", strconv.FormatBool(q.Follow))
	v.Set("since", strconv.FormatInt(int64(q.Since/time.Second), 10))
	resp, err := c.send(ctx, c.long, http.MethodGet, api.PathEgress+"?"+v.Encode(), nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var l api.EgressLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			return fmt.Errorf("engine: bad egress line: %w", err)
		}
		switch {
		case l.Error != "":
			return fmt.Errorf("engine: %s", l.Error)
		case l.Event != nil:
			if err := fn(*l.Event); err != nil {
				return err
			}
		}
	}
	if err := sc.Err(); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

// Doctor runs the engine's checks.
func (c *Client) Doctor(ctx context.Context, skipEgress bool) (doctor.Report, error) {
	var out doctor.Report
	err := c.do(ctx, c.long, http.MethodGet, api.PathDoctor+"?skip_egress="+strconv.FormatBool(skipEgress), nil, &out)
	return out, err
}
