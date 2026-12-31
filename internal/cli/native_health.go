package cli

import (
	"context"
	"fmt"

	"github.com/hobkeep/hobkeep/internal/doctor"
)

// nativeHealthCheck says whether the native model runtime answers its
// /health. The LaunchAgent stays loaded while the runtime it looks after
// crash-loops or hangs, and a hung runtime still accepts connections, so
// the agent check alone passes then. agent is the LaunchAgent's state,
// paused whether game mode stopped the runtime on purpose, and healthy
// the probe.
func nativeHealthCheck(ctx context.Context, port int, agent string, paused bool, healthy func(context.Context, string) bool) doctor.Result {
	r := doctor.Result{ID: "native-health", Title: "the model runtime answers"}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	switch {
	case agent != "running":
		r.Status, r.Detail = doctor.Skip, "its service is not running (see the check above)"
	case paused:
		r.Status, r.Detail = doctor.Skip, "game mode is on, so the runtime is stopped on purpose"
	case healthy(ctx, addr):
		r.Status, r.Detail = doctor.Pass, addr+"/health answered"
	default:
		r.Status, r.Detail = doctor.Fail, addr+"/health did not answer within 2 seconds"
		r.Fix = "see the end of native.log in hobkeep's logs folder; hobkeep down, then hobkeep up, restarts it"
	}
	return r
}
