package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hobkeep/hobkeep/internal/apikey"
)

func runKeys(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	cmd := NewRootCmd(testInfo)
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetIn(strings.NewReader(""))
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), errOut.String(), err
}

func TestKeysCommands(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "edge", "keys.json")
	old := keyStore
	keyStore = func() (*apikey.Store, error) { return apikey.NewStore(path), nil }
	t.Cleanup(func() { keyStore = old })

	out, msg, err := runKeys(t, "keys", "create", "--label", "vscode", "--models", "qwen3-coder", "--expires", "30d")
	if err != nil {
		t.Fatal(err)
	}
	tok, err := apikey.Parse(strings.TrimSpace(out))
	if err != nil {
		t.Fatalf("stdout should be just the key, got %q", out)
	}
	if !strings.Contains(msg, "only time the key is shown") {
		t.Fatalf("no warning: %s", msg)
	}

	out, _, err = runKeys(t, "keys", "list")
	if err != nil || !strings.Contains(out, tok.ID) || !strings.Contains(out, "qwen3-coder") || strings.Contains(out, tok.Secret) {
		t.Fatalf("list: %v\n%s", err, out)
	}

	out, _, err = runKeys(t, "keys", "rotate", "vscode", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var rotated struct {
		Key         string `json:"key"`
		RotatedFrom string `json:"rotated_from"`
	}
	if err := json.Unmarshal([]byte(out), &rotated); err != nil || rotated.RotatedFrom != tok.ID {
		t.Fatalf("rotate json: %v %s", err, out)
	}
	newTok, _ := apikey.Parse(rotated.Key)

	if _, _, err := runKeys(t, "keys", "revoke", newTok.ID); err != nil {
		t.Fatal(err)
	}
	out, _, _ = runKeys(t, "keys", "list", "--json")
	var recs []apikey.Record
	if err := json.Unmarshal([]byte(out), &recs); err != nil || len(recs) != 2 {
		t.Fatalf("list json: %v %s", err, out)
	}
	for _, r := range recs {
		if r.Status(time.Now()) != "revoked" {
			t.Fatalf("%s is %s", r.ID, r.Status(time.Now()))
		}
	}

	for _, bad := range [][]string{
		{"keys", "create"},
		{"keys", "create", "--label", "x", "--expires", "0d"},
		{"keys", "create", "--label", "x", "--routes", "admin"},
		{"keys", "rotate", "x", "--grace", "-1h"},
		{"keys", "revoke"},
	} {
		if _, _, err := runKeys(t, bad...); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestParseTTL(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 0, "12h": 12 * time.Hour, "30d": 720 * time.Hour} {
		if got, err := parseTTL(in); err != nil || got != want {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
	for _, in := range []string{"-1h", "0", "1.5d", "x", "4000d"} {
		if _, err := parseTTL(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}
