// Package api defines the wire types of the local engine API.
//
// The engine listens only on a Unix domain socket inside a per-user
// directory with 0700 permissions; it never binds a TCP port.
package api

import (
	"time"

	"github.com/hobkeep/hobkeep/internal/apikey"
	"github.com/hobkeep/hobkeep/internal/buildinfo"
	"github.com/hobkeep/hobkeep/internal/bundle"
	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/egress"
	"github.com/hobkeep/hobkeep/internal/models"
	"github.com/hobkeep/hobkeep/internal/stack"
)

// Version is the current API version, used as the URL path prefix.
const Version = "v1"

// Endpoint paths.
const (
	PathHealth   = "/" + Version + "/health"
	PathVersion  = "/" + Version + "/version"
	PathHardware = "/" + Version + "/hardware"

	PathStackUp     = "/" + Version + "/stack/up"     // POST, streams StackEvent lines (NDJSON)
	PathStackDown   = "/" + Version + "/stack/down"   // POST
	PathStackStatus = "/" + Version + "/stack/status" // GET, []stack.ServiceStatus
	PathKeys        = "/" + Version + "/keys"         // GET list, POST create
	PathModels      = "/" + Version + "/models"       // GET, ModelsResponse
	PathModelsPull  = "/" + Version + "/models/pull"  // POST, streams ModelsEvent lines
	// PathModelsVerify re-hashes the installed models: POST, streams
	// ModelsEvent lines.
	PathModelsVerify = "/" + Version + "/models/verify"
	PathUpdate       = "/" + Version + "/update"       // GET, UpdateStatus
	PathUpdateCheck  = "/" + Version + "/update/check" // POST, UpdateStatus
	PathStorage      = "/" + Version + "/storage"      // GET, storage.Status
	// PathEgress streams EgressLine objects (NDJSON). Query: all=true for
	// allowed events too, since=SECONDS (0 for every event kept, default
	// 3600), follow=true to keep the stream open for new events.
	PathEgress = "/" + Version + "/egress"
	// PathLogs returns the services' log lines, oldest first, as
	// stack.LogLine objects (NDJSON). Query: service=NAME (default all),
	// lines=N for each service, since=RFC 3339 time.
	PathLogs = "/" + Version + "/logs"
	// PathGame is game mode: GET returns GameStatus. PathGamePause (POST
	// GamePauseRequest) and PathGameResume (POST) change and return it.
	PathGame       = "/" + Version + "/game"
	PathGamePause  = "/" + Version + "/game/pause"
	PathGameResume = "/" + Version + "/game/resume"
	// PathGameList changes the games to watch for: POST GameListRequest,
	// returns GameStatus.
	PathGameList = "/" + Version + "/game/list"
	// PathChat sends a conversation to a model: POST ChatRequest, answers
	// with the model's text/event-stream. Nothing is stored or logged.
	PathChat = "/" + Version + "/chat"
	// PathChatModels lists the models that can answer: GET, []ChatModel.
	PathChatModels = "/" + Version + "/chat/models"
	// PathDoctor runs the engine's checks: GET, doctor.Report. Query:
	// skip_egress=true leaves out the live egress probe.
	PathDoctor = "/" + Version + "/doctor"
	// PathStorageModelsDir changes the models folder: POST
	// StorageModelsDirRequest, returns storage.Status.
	PathStorageModelsDir = "/" + Version + "/storage/models-dir"
	// PathKeys + "/{ref}/revoke" and "/{ref}/rotate" (POST).
)

// MaxRequestBytes bounds every request body.
const MaxRequestBytes = 64 << 10

// StackUpRequest is the body of POST /v1/stack/up.
type StackUpRequest struct {
	Port       int    `json:"port,omitempty"`
	Subnet     string `json:"subnet,omitempty"`
	AdminEmail string `json:"admin_email,omitempty"`
	// Dashboards turns Prometheus and Grafana on or off; absent keeps the
	// last choice.
	Dashboards *bool `json:"dashboards,omitempty"`
}

// StackEvent is one line of the /v1/stack/up stream: progress lines, then
// exactly one result or error.
type StackEvent struct {
	Progress string          `json:"progress,omitempty"`
	Result   *stack.UpResult `json:"result,omitempty"`
	Error    string          `json:"error,omitempty"`
}

// StackDownResponse is returned by POST /v1/stack/down.
type StackDownResponse struct {
	Status string `json:"status"`
}

// KeyCreateRequest is the body of POST /v1/keys.
type KeyCreateRequest struct {
	Label      string         `json:"label"`
	Models     []string       `json:"models,omitempty"`
	Routes     []apikey.Route `json:"routes,omitempty"`
	RatePerMin int            `json:"rate_per_min,omitempty"`
	TTLSeconds int64          `json:"ttl_seconds,omitempty"`
}

// KeyRotateRequest is the body of POST /v1/keys/{ref}/rotate.
type KeyRotateRequest struct {
	GraceSeconds int64 `json:"grace_seconds,omitempty"`
}

// NewKeyResponse carries a key, shown once, and its record.
type NewKeyResponse struct {
	Key    string        `json:"key"`
	Record apikey.Record `json:"record"`
}

// MaxChatBytes bounds the body of POST /v1/chat.
const MaxChatBytes = 2 << 20

// ChatMessage is one turn of a conversation.
type ChatMessage struct {
	Role    string `json:"role"` // "user" or "assistant"
	Content string `json:"content"`
}

// ChatModel is a model that can answer.
type ChatModel struct {
	ID string `json:"id"`
	// CanThink: the model can reason before it answers, and can be told
	// not to.
	CanThink bool `json:"can_think"`
}

// ChatRequest is the body of POST /v1/chat.
type ChatRequest struct {
	// Think turns the reasoning of a model with CanThink on or off. Without
	// it the model does what it does by default.
	Think    *bool         `json:"think,omitempty"`
	Model    string        `json:"model"`
	Messages []ChatMessage `json:"messages"`
}

// VersionResponse is returned by GET /v1/version.
type VersionResponse struct {
	APIVersion string         `json:"api_version"`
	Engine     buildinfo.Info `json:"engine"`
}

// HealthResponse is returned by GET /v1/health.
type HealthResponse struct {
	Status string `json:"status"`
}

// ErrorResponse is the body of every non-2xx response.
type ErrorResponse struct {
	Error string `json:"error"`
}

// ModelsResponse is returned by GET /v1/models.
type ModelsResponse struct {
	Installed []string        `json:"installed"` // file names in the models folder
	Catalog   []catalog.Model `json:"catalog"`
}

// GameStatus says whether game mode is on, and which games turn it on.
type GameStatus struct {
	Paused bool       `json:"paused"`
	Reason string     `json:"reason,omitempty"`
	Since  *time.Time `json:"since,omitempty"`
	Auto   bool       `json:"auto,omitempty"` // turned on by a watcher
	Games  []string   `json:"games"`
}

// GameListRequest is the body of POST /v1/game/list: one of the two.
type GameListRequest struct {
	Add    string `json:"add,omitempty"`
	Remove string `json:"remove,omitempty"`
}

// MaxGameReason is the longest GamePauseRequest.Reason in bytes.
const MaxGameReason = 100

// GamePauseRequest is the body of POST /v1/game/pause.
type GamePauseRequest struct {
	Reason string `json:"reason,omitempty"`
	Auto   bool   `json:"auto,omitempty"`
}

// ModelsPullRequest is the body of POST /v1/models/pull.
type ModelsPullRequest struct {
	ID            string `json:"id"`
	AcceptLicence bool   `json:"accept_licence,omitempty"`
}

// EgressLine is one line of the /v1/egress stream. A line with neither
// field is a heartbeat, sent while following when nothing has happened.
type EgressLine struct {
	Event *egress.Event `json:"event,omitempty"`
	Error string        `json:"error,omitempty"`
}

// StorageModelsDirRequest is the body of POST /v1/storage/models-dir.
type StorageModelsDirRequest struct {
	Path string `json:"path"`
}

// ModelsEvent is one line of the /v1/models/pull and /v1/models/verify
// streams.
type ModelsEvent struct {
	Progress string         `json:"progress,omitempty"`
	Result   *models.Result `json:"result,omitempty"`
	// Verified ends a verify stream.
	Verified *ModelsVerifyResponse `json:"verified,omitempty"`
	Error    string                `json:"error,omitempty"`
}

// ModelsVerifyResponse is the outcome of a verify.
type ModelsVerifyResponse struct {
	Files []models.VerifiedFile `json:"files"`
}

// UpdateStatus is returned by GET /v1/update and POST /v1/update/check.
type UpdateStatus struct {
	// Configured is false when this build has no trusted root for the
	// signed catalog.
	Configured bool `json:"configured"`
	// Source is the catalog in use: "signed" or "built-in".
	Source    string        `json:"source"`
	Published string        `json:"published"` // of the catalog in use
	Stale     bool          `json:"stale"`
	Bundle    bundle.Status `json:"bundle"`
	// Error is the result of this check, for POST.
	Error string `json:"error,omitempty"`
}
