// Package api defines the wire types of the local engine API.
//
// The engine listens only on a Unix domain socket inside a per-user
// directory with 0700 permissions; it never binds a TCP port.
package api

import "github.com/hobkeep/hobkeep/internal/buildinfo"

// Version is the current API version, used as the URL path prefix.
const Version = "v1"

// Endpoint paths.
const (
	PathHealth   = "/" + Version + "/health"
	PathVersion  = "/" + Version + "/version"
	PathHardware = "/" + Version + "/hardware"
)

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
