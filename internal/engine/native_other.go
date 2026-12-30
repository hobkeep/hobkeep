//go:build !darwin

package engine

import "context"

// agentState is nil where models run in a container.
var agentState func(context.Context) string
