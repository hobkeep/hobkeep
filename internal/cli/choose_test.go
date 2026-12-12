package cli

import (
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/storage"
)

func TestNeedForSkipsInstalledAndShared(t *testing.T) {
	cat, err := catalog.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Models) < 2 {
		t.Skip("catalog too small")
	}
	a, b := cat.Models[0], cat.Models[1]
	need := needFor(cat, nil)
	var sumA uint64
	for _, f := range a.Files {
		sumA += uint64(f.Size)
	}
	if got := need([]string{a.ID}); got != sumA {
		t.Fatalf("need %d, want %d", got, sumA)
	}
	if got := need([]string{a.ID, a.ID}); got != sumA {
		t.Fatal("a model counted twice")
	}
	installed := []string{a.Files[0].Name}
	if got := needFor(cat, installed)([]string{a.ID}); got != sumA-uint64(a.Files[0].Size) {
		t.Fatalf("installed file still counted: %d", got)
	}
	if got := need([]string{a.ID, b.ID, "no-such-model"}); got < sumA {
		t.Fatalf("need %d", got)
	}
}

func TestChooseNeedsATerminal(t *testing.T) {
	_, _, err := runCLI(t, "models", "choose")
	if err == nil || !strings.Contains(err.Error(), "needs a terminal") {
		t.Fatalf("%v", err)
	}
}

func TestOnHostDrive(t *testing.T) {
	virtual := storage.Volume{Path: "/models", Total: 1000, Free: 900}
	got, err := onHostDrive(virtual, "500:100")
	if err != nil || got.Path != "the Windows drive" || got.Total != 500 || got.Free != 100 {
		t.Errorf("smaller Windows drive: %+v %v", got, err)
	}
	if got, err := onHostDrive(virtual, "5000:4000"); err != nil || got != virtual {
		t.Errorf("larger Windows drive: %+v %v", got, err)
	}
	for _, bad := range []string{"500", "a:b", "-1:5", "5:"} {
		if _, err := onHostDrive(virtual, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
