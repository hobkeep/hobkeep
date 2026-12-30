package engine

import (
	"context"
	"fmt"
	"net"
	"time"

	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/stack"
)

// NativeService is the name of the model runtime that macOS runs outside
// Docker, in hobkeep status and on the dashboard.
const NativeService = "hobkeep-models"

// NativeStatus is the native model runtime's row in the stack's status, or
// false when this computer has none.
func NativeStatus(ctx context.Context, root string) (stack.ServiceStatus, bool) {
	return nativeRow(ctx, root, agentState)
}

// nativeRow asks the service manager, through agent, and then the runtime's
// port: the LaunchAgent keeps running while the runtime it looks after
// crashes and restarts. In game mode the runtime is stopped on purpose, so
// the port is not asked.
func nativeRow(ctx context.Context, root string, agent func(context.Context) string) (stack.ServiceStatus, bool) {
	if agent == nil {
		return stack.ServiceStatus{}, false
	}
	nc, err := stack.ReadNative(home.At(root))
	if err != nil {
		return stack.ServiceStatus{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	r := stack.ServiceStatus{Service: NativeService, State: agent(ctx), Image: "llama-swap on this Mac (sandboxed)",
		Ports: fmt.Sprintf("127.0.0.1:%d", nc.RuntimePort)}
	switch {
	case r.State == "":
		r.State = "stopped"
	case r.State == "running":
		if p, err := stack.Paused(root); err == nil && p != nil {
			break
		}
		r.Health = "unhealthy"
		d := net.Dialer{Timeout: time.Second}
		if c, err := d.DialContext(ctx, "tcp", r.Ports); err == nil {
			_ = c.Close()
			r.Health = "healthy"
		}
	}
	return r, true
}
