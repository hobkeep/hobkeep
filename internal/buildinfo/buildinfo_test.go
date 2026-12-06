package buildinfo

import (
	"runtime"
	"runtime/debug"
	"testing"
)

func TestGetPopulatesRuntimeFields(t *testing.T) {
	info := Get()
	if info.Version == "" {
		t.Fatal("version must never be empty")
	}
	if info.GoVersion != runtime.Version() {
		t.Errorf("GoVersion = %q, want %q", info.GoVersion, runtime.Version())
	}
	if want := runtime.GOOS + "/" + runtime.GOARCH; info.Platform != want {
		t.Errorf("Platform = %q, want %q", info.Platform, want)
	}
}

func TestFillFromBuildInfo(t *testing.T) {
	bi := &debug.BuildInfo{
		Main: debug.Module{Version: "v0.1.0"},
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "abc123"},
			{Key: "vcs.time", Value: "2026-12-06T00:00:00Z"},
			{Key: "vcs.modified", Value: "true"},
		},
	}

	info := Info{Version: "dev"}
	fillFromBuildInfo(&info, bi)
	if info.Version != "v0.1.0" || info.Commit != "abc123" || info.Date != "2026-12-06T00:00:00Z" || !info.Modified {
		t.Fatalf("unexpected info: %+v", info)
	}

	// Values stamped via -ldflags win over embedded VCS data.
	stamped := Info{Version: "v9.9.9", Commit: "stamped"}
	fillFromBuildInfo(&stamped, bi)
	if stamped.Version != "v9.9.9" || stamped.Commit != "stamped" {
		t.Fatalf("ldflags values were overwritten: %+v", stamped)
	}
}
