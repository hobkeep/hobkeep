package cli

import (
	"strings"
	"testing"

	"github.com/hobkeep/hobkeep/internal/catalog"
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
