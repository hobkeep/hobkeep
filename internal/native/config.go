package native

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Model is one model llama-swap may start.
type Model struct {
	Name    string // API model id
	File    string // file name inside the models folder
	Context int
	Flags   []string // extra llama-server flags from the recommender
}

var (
	nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	flagRE = regexp.MustCompile(`^[A-Za-z0-9._=,:-]+$`)
)

// Config is llama-swap's config, as JSON (a subset of YAML). The key comes
// from the environment, never the file. llama-server binds 127.0.0.1, and
// llama-swap reaches it by address: the sandbox refuses name lookups,
// localhost included.
func Config(llamaServer, models string, ms []Model) ([]byte, error) {
	quote := func(s string) (string, error) {
		if strings.ContainsAny(s, "\"\\'$`") || strings.IndexFunc(s, func(r rune) bool { return r < 0x20 }) >= 0 {
			return "", fmt.Errorf("unusable path %q", s)
		}
		return `"` + s + `"`, nil
	}
	server, err := quote(llamaServer)
	if err != nil {
		return nil, err
	}
	entries := map[string]any{}
	for _, m := range ms {
		if !nameRE.MatchString(m.Name) || !nameRE.MatchString(m.File) || m.Context <= 0 {
			return nil, fmt.Errorf("bad model %+v", m)
		}
		file, err := quote(filepath.Join(models, m.File))
		if err != nil {
			return nil, err
		}
		cmd := server + " --host 127.0.0.1 --port ${PORT} --model " + file + " --ctx-size " + strconv.Itoa(m.Context) + " --no-webui"
		for _, f := range m.Flags {
			if !flagRE.MatchString(f) {
				return nil, fmt.Errorf("model %s: bad flag %q", m.Name, f)
			}
			cmd += " " + f
		}
		entries[m.Name] = map[string]any{"cmd": cmd, "proxy": "http://127.0.0.1:${PORT}", "ttl": 900}
	}
	return json.MarshalIndent(map[string]any{
		"healthCheckTimeout": 300,
		"logLevel":           "info",
		"apiKeys":            []string{"${env." + EnvKey + "}"},
		"helpagent":          map[string]any{"disable": true},
		"models":             entries,
	}, "", "  ")
}

// EnvKey carries the upstream key to llama-swap.
const EnvKey = "HOBKEEP_UPSTREAM_KEY"
