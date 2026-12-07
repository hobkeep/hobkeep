// Package catalog is the model catalog: which models exist, where each file
// comes from (pinned to an immutable revision), its SHA-256 and size, and
// its licence. The downloader trusts nothing else.
//
// v0.1 embeds a starter catalog in the (signed) binary. The signed data
// bundle replaces it later; the schema stays.
package catalog

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/hobkeep/hobkeep/internal/download"
)

//go:embed catalog.json
var embedded []byte

// Catalog is the parsed catalog.
type Catalog struct {
	Schema int    `json:"schema"`
	Note   string `json:"note,omitempty"`
	// Published is the day the catalog was published (YYYY-MM-DD). Of the
	// built-in and the signed catalog, the newer one is used.
	Published string   `json:"published"`
	Sources   []Source `json:"sources"`
	Models    []Model  `json:"models"`
}

// Source is an allowlisted origin.
type Source struct {
	ID    string   `json:"id"`
	Base  string   `json:"base"`  // https://host
	Hosts []string `json:"hosts"` // the base host and its redirect targets
}

// Licence of a model.
type Licence struct {
	ID                 string `json:"id"`
	URL                string `json:"url"`
	RequiresAcceptance bool   `json:"requires_acceptance"`
}

// Model is one catalog entry.
type Model struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Tasks       []string `json:"tasks"`
	Licence     Licence  `json:"licence"`
	Files       []File   `json:"files"`
	// Fit is what the recommender needs; a model without it is never
	// recommended (it can still be pulled by id).
	Fit *Fit `json:"fit,omitempty"`
}

// Tasks the recommender picks for.
const (
	TaskChat   = "chat"
	TaskCoding = "coding"
)

// Fit describes a model variant for the recommender. Sizes are measured
// on the file, never derived from parameter counts.
type Fit struct {
	// Family groups the quant variants of one model.
	Family string `json:"family"`
	// Quant is the variant's quantisation, as in the file name (Q4_K_M).
	Quant string `json:"quant"`
	// Quality is a 0..1 score per task, from third-party indices.
	Quality map[string]float64 `json:"quality"`
	// KVBytesPerToken is KV-cache bytes per token of context, by cache
	// type ("f16", "q8_0"). Hybrid and sliding-window attention make this
	// a per-model number.
	KVBytesPerToken map[string]int64 `json:"kv_bytes_per_token"`
	// MaxContext is the longest context the model supports.
	MaxContext int64 `json:"max_context"`
	// MoE marks a mixture-of-experts model. ActiveBytes is what one token
	// reads of the weights; SharedBytes is the non-expert part (attention,
	// embeddings, shared experts), which stays on the GPU when the experts
	// are offloaded to system RAM.
	MoE         bool  `json:"moe,omitempty"`
	ActiveBytes int64 `json:"active_bytes,omitempty"`
	SharedBytes int64 `json:"shared_bytes,omitempty"`
}

// File is one file of a model.
type File struct {
	Name     string `json:"name"`
	Source   string `json:"source"`
	Repo     string `json:"repo"`
	Revision string `json:"revision"`
	Path     string `json:"path"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
	// ChatTemplates pins the SHA-256 of every chat template in the file,
	// by metadata key (tokenizer.chat_template and its named variants).
	// The file must carry exactly these; none listed means none allowed.
	ChatTemplates map[string]string `json:"chat_templates,omitempty"`
}

var (
	idRE       = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	repoRE     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}/[A-Za-z0-9][A-Za-z0-9._-]{0,95}$`)
	revisionRE = regexp.MustCompile(`^[0-9a-f]{40}$`) // a commit, never a branch
	pathRE     = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
	sha256RE   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	templateRE = regexp.MustCompile(`^tokenizer\.chat_template(\.[A-Za-z0-9_-]{1,64})?$`)
	hostRE     = regexp.MustCompile(`^(\*\.)?[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
)

// Load returns the embedded catalog, validated.
func Load() (*Catalog, error) { return Parse(embedded) }

// Parse decodes and validates a catalog.
func Parse(b []byte) (*Catalog, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var c Catalog
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("catalog: %w", err)
	}
	if c.Schema != 1 {
		return nil, fmt.Errorf("catalog: unsupported schema %d", c.Schema)
	}
	if _, err := time.Parse(time.DateOnly, c.Published); err != nil {
		return nil, fmt.Errorf("catalog: published must be a date (YYYY-MM-DD): %q", c.Published)
	}
	sources := map[string]Source{}
	for _, s := range c.Sources {
		if !idRE.MatchString(s.ID) {
			return nil, fmt.Errorf("catalog: bad source id %q", s.ID)
		}
		u, err := url.Parse(s.Base)
		if err != nil || u.Scheme != "https" || u.Path != "" || u.Port() != "" || u.User != nil {
			return nil, fmt.Errorf("catalog: source %s: base must be https://host", s.ID)
		}
		if len(s.Hosts) == 0 || !download.HostAllowed(s.Hosts, u.Hostname()) {
			return nil, fmt.Errorf("catalog: source %s: hosts must include the base host", s.ID)
		}
		for _, h := range s.Hosts {
			if !hostRE.MatchString(h) || strings.Count(h, ".") < 1 || (strings.HasPrefix(h, "*.") && strings.Count(h, ".") < 2) {
				return nil, fmt.Errorf("catalog: source %s: bad host %q", s.ID, h)
			}
		}
		sources[s.ID] = s
	}
	ids := map[string]bool{}
	names := map[string]string{}
	for _, m := range c.Models {
		if !idRE.MatchString(m.ID) || ids[m.ID] {
			return nil, fmt.Errorf("catalog: bad or duplicate model id %q", m.ID)
		}
		ids[m.ID] = true
		if m.Name == "" || m.Licence.ID == "" || len(m.Files) == 0 {
			return nil, fmt.Errorf("catalog: %s: name, licence and files are required", m.ID)
		}
		if m.Fit != nil {
			if err := m.Fit.validate(m.Size()); err != nil {
				return nil, fmt.Errorf("catalog: %s: fit: %w", m.ID, err)
			}
		}
		for _, f := range m.Files {
			src, ok := sources[f.Source]
			if !ok {
				return nil, fmt.Errorf("catalog: %s: unknown source %q", m.ID, f.Source)
			}
			if !repoRE.MatchString(f.Repo) || !revisionRE.MatchString(f.Revision) || !pathRE.MatchString(f.Path) || strings.Contains(f.Path, "..") {
				return nil, fmt.Errorf("catalog: %s: file %s must be pinned to repo, a 40-hex commit and a clean path", m.ID, f.Name)
			}
			if other, dup := names[f.Name]; dup {
				return nil, fmt.Errorf("catalog: file name %s is used by %s and %s", f.Name, other, m.ID)
			}
			names[f.Name] = m.ID
			for k, v := range f.ChatTemplates {
				if !templateRE.MatchString(k) || !sha256RE.MatchString(v) {
					return nil, fmt.Errorf("catalog: %s: file %s: bad chat template pin %q", m.ID, f.Name, k)
				}
			}
			if err := c.Download(src, f).Validate(src.Hosts); err != nil {
				return nil, fmt.Errorf("catalog: %s: %w", m.ID, err)
			}
		}
	}
	return &c, nil
}

// Download turns a catalog file into what the downloader fetches.
func (c *Catalog) Download(src Source, f File) download.File {
	return download.File{
		Name:   f.Name,
		URL:    src.Base + "/" + f.Repo + "/resolve/" + f.Revision + "/" + f.Path,
		SHA256: f.SHA256,
		Size:   f.Size,
	}
}

// Model returns the entry with id.
func (c *Catalog) Model(id string) (Model, bool) {
	for _, m := range c.Models {
		if m.ID == id {
			return m, true
		}
	}
	return Model{}, false
}

// Source returns the source with id.
func (c *Catalog) Source(id string) (Source, bool) {
	for _, s := range c.Sources {
		if s.ID == id {
			return s, true
		}
	}
	return Source{}, false
}

// Size is the total size of a model's files.
func (m Model) Size() int64 {
	var n int64
	for _, f := range m.Files {
		n += f.Size
	}
	return n
}

var quantRE = regexp.MustCompile(`^[A-Z0-9_]{2,16}$`)

func (f *Fit) validate(size int64) error {
	if !idRE.MatchString(f.Family) || !quantRE.MatchString(f.Quant) {
		return errors.New("family and quant are required")
	}
	if len(f.Quality) == 0 {
		return errors.New("quality is required")
	}
	for task, q := range f.Quality {
		if task != TaskChat && task != TaskCoding {
			return fmt.Errorf("unknown task %q", task)
		}
		if !(q > 0 && q <= 1) {
			return fmt.Errorf("quality %v for %s is not in (0, 1]", q, task)
		}
	}
	if f.KVBytesPerToken["f16"] <= 0 {
		return errors.New("kv_bytes_per_token.f16 is required")
	}
	for k, v := range f.KVBytesPerToken {
		if (k != "f16" && k != "q8_0") || v <= 0 || v > 64<<20 {
			return fmt.Errorf("bad kv_bytes_per_token %s: %d", k, v)
		}
	}
	if f.MaxContext < 2048 || f.MaxContext > 1<<24 {
		return fmt.Errorf("max_context %d out of range", f.MaxContext)
	}
	if f.MoE {
		if f.ActiveBytes <= 0 || f.ActiveBytes > size || f.SharedBytes <= 0 || f.SharedBytes > size {
			return errors.New("a MoE model needs active_bytes and shared_bytes within its size")
		}
	} else if f.ActiveBytes != 0 || f.SharedBytes != 0 {
		return errors.New("active_bytes and shared_bytes are for MoE models")
	}
	return nil
}
