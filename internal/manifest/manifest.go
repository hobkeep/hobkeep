// Package manifest records every change hobkeep makes to the machine, so
// that `hobkeep uninstall` can reverse exactly those changes.
//
// The manifest is a write-ahead journal: a change is recorded (Begin)
// before it is made and confirmed (Done) after, so a crash in between
// leaves a pending entry that uninstall still cleans up. Records are JSON
// lines appended and fsynced one at a time; a torn final line from a crash
// is ignored on read.
package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"
)

// Kind is the type of change recorded.
type Kind string

// Kinds. Handlers for each live with the code that makes the change.
const (
	KindHome         Kind = "home"          // the hobkeep directory itself
	KindDir          Kind = "dir"           // a directory inside the hobkeep directory
	KindFile         Kind = "file"          // a file inside the hobkeep directory
	KindSecret       Kind = "secret"        // a secret file: overwritten before removal
	KindModelsDir    Kind = "models-dir"    // a models folder, possibly on another drive
	KindFileEdit     Kind = "file-edit"     // a user file hobkeep modified; restored from backup
	KindContainer    Kind = "container"     // Docker container
	KindImage        Kind = "image"         // Docker image
	KindVolume       Kind = "volume"        // Docker volume
	KindNetwork      Kind = "network"       // Docker network
	KindFirewallRule Kind = "firewall-rule" // host firewall rule
	KindWSLDistro    Kind = "wsl-distro"    // dedicated WSL distro
	KindService      Kind = "service"       // systemd unit, launchd agent, scheduled task
	KindRegistryKey  Kind = "registry-key"  // Windows registry key
	KindEnvVar       Kind = "env-var"       // persistent environment variable
	KindKeystore     Kind = "keystore"      // OS keystore entry
	KindCACert       Kind = "ca-cert"       // local CA certificate

	// System install (`hobkeep system install`, its own manifest).
	KindUser        Kind = "user"         // OS user
	KindGroup       Kind = "group"        // OS group
	KindGroupMember Kind = "group-member" // a user added to a group
	KindSubIDs      Kind = "subids"       // subordinate uid/gid range
	KindLinger      Kind = "linger"       // systemd-logind linger for a user
	KindSystemFile  Kind = "system-file"  // a file outside the hobkeep directory
	KindDeviceACL   Kind = "device-acl"   // a user's ACL entry on device nodes (GPU render nodes)
)

// State of an entry.
type State string

// States.
const (
	StatePending State = "pending" // recorded, change may or may not have happened
	StateDone    State = "done"    // change made
	StateUndone  State = "undone"  // reversed by uninstall
)

// Entry is one recorded change.
type Entry struct {
	Seq   int               `json:"seq"`
	Kind  Kind              `json:"kind"`
	ID    string            `json:"id"`
	Attrs map[string]string `json:"attrs,omitempty"`
	State State             `json:"state"`
	Time  time.Time         `json:"time"`
}

// Attribute keys shared across kinds.
const (
	AttrClass  = "class"  // "data" or "models": honoured by --keep-data / --keep-models
	AttrBackup = "backup" // file-edit: path of the backup inside the hobkeep directory
)

// Entry classes.
const (
	ClassData   = "data"
	ClassModels = "models"
)

type record struct {
	Seq   int               `json:"seq"`
	Event string            `json:"event"` // begin | done | undone
	Kind  Kind              `json:"kind,omitempty"`
	ID    string            `json:"id,omitempty"`
	Attrs map[string]string `json:"attrs,omitempty"`
	Time  time.Time         `json:"time"`
}

// Manifest is an open journal.
type Manifest struct {
	mu      sync.Mutex
	path    string
	f       *os.File
	entries map[int]*Entry
	next    int
	// Corrupt lists lines that could not be parsed (other than a torn tail).
	Corrupt []int
	now     func() time.Time
}

const maxLine = 64 << 10

// Open opens (creating if needed) the manifest at path with mode 0600.
func Open(path string) (*Manifest, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600) // #nosec G304 -- path is the hobkeep manifest
	if err != nil {
		return nil, err
	}
	m := &Manifest{path: path, f: f, entries: map[int]*Entry{}, next: 1, now: time.Now}
	if err := m.load(); err != nil {
		_ = f.Close()
		return nil, err
	}
	return m, nil
}

// Has reports whether an entry of kind with id was recorded and not undone.
func (m *Manifest) Has(kind Kind, id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.entries {
		if e.Kind == kind && e.ID == id && e.State != StateUndone {
			return true
		}
	}
	return false
}

// Exists reports whether a manifest file is present at path.
func Exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func (m *Manifest) load() error {
	data, err := os.ReadFile(m.path)
	if err != nil {
		return err
	}
	lines := bytes.Split(data, []byte("\n"))
	for i, line := range lines {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var r record
		if err := json.Unmarshal(line, &r); err != nil || r.Seq <= 0 {
			if i == len(lines)-1 || (i == len(lines)-2 && len(bytes.TrimSpace(lines[len(lines)-1])) == 0) {
				continue // torn final write from a crash
			}
			m.Corrupt = append(m.Corrupt, i+1)
			continue
		}
		m.apply(r)
	}
	return nil
}

func (m *Manifest) apply(r record) {
	switch r.Event {
	case "begin":
		m.entries[r.Seq] = &Entry{Seq: r.Seq, Kind: r.Kind, ID: r.ID, Attrs: r.Attrs, State: StatePending, Time: r.Time}
		if r.Seq >= m.next {
			m.next = r.Seq + 1
		}
	case "done":
		if e, ok := m.entries[r.Seq]; ok && e.State == StatePending {
			e.State = StateDone
		}
	case "undone":
		if e, ok := m.entries[r.Seq]; ok {
			e.State = StateUndone
		}
	}
}

func (m *Manifest) write(r record) error {
	r.Time = m.now().UTC()
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if len(b) >= maxLine {
		return errors.New("manifest record too large")
	}
	if _, err := m.f.Write(append(b, '\n')); err != nil {
		return err
	}
	if err := m.f.Sync(); err != nil {
		return err
	}
	m.apply(r)
	return nil
}

// Begin records that a change is about to be made and returns its sequence
// number. Call Done once the change succeeded.
func (m *Manifest) Begin(kind Kind, id string, attrs map[string]string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	seq := m.next
	if err := m.write(record{Seq: seq, Event: "begin", Kind: kind, ID: id, Attrs: attrs}); err != nil {
		return 0, err
	}
	return seq, nil
}

// Done confirms the change for seq.
func (m *Manifest) Done(seq int) error { return m.mark(seq, "done") }

// MarkUndone records that uninstall reversed seq.
func (m *Manifest) MarkUndone(seq int) error { return m.mark(seq, "undone") }

func (m *Manifest) mark(seq int, event string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.entries[seq]; !ok {
		return fmt.Errorf("manifest: no entry %d", seq)
	}
	return m.write(record{Seq: seq, Event: event})
}

// Record is Begin + make + Done in one call.
func (m *Manifest) Record(kind Kind, id string, attrs map[string]string, change func() error) error {
	seq, err := m.Begin(kind, id, attrs)
	if err != nil {
		return err
	}
	if err := change(); err != nil {
		return err // stays pending: uninstall will try to reverse a partial change
	}
	return m.Done(seq)
}

// Entries returns all entries in sequence order.
func (m *Manifest) Entries() []Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Entry, 0, len(m.entries))
	for _, e := range m.entries {
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}

// Close closes the journal file.
func (m *Manifest) Close() error { return m.f.Close() }

// Path is where the manifest lives.
func (m *Manifest) Path() string { return m.path }
