package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/doctor"
)

func TestNativeHealthCheck(t *testing.T) {
	up := func(_ context.Context, addr string) bool { return addr == "127.0.0.1:7101" }
	down := func(context.Context, string) bool { return false }
	for _, c := range []struct {
		name    string
		agent   string
		paused  bool
		healthy func(context.Context, string) bool
		want    doctor.Status
		detail  string
	}{
		{"answers", "running", false, up, doctor.Pass, "answered"},
		{"hung or crash-looping", "running", false, down, doctor.Fail, "did not answer"},
		{"game mode", "running", true, down, doctor.Skip, "game mode"},
		{"service not running", "", false, up, doctor.Skip, "not running"},
	} {
		r := nativeHealthCheck(context.Background(), 7101, c.agent, c.paused, c.healthy)
		if r.ID != "native-health" || r.Status != c.want || !strings.Contains(r.Detail, c.detail) || (r.Status == doctor.Fail) != (r.Fix != "") {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
}
