// Package chats keeps the conversations of the dashboard's chat page, one
// file each, in a folder only the person who had them can open.
//
// They are not in the hobkeep directory: under the system service that
// belongs to another account, and everyone in the hobkeep group can use the
// engine. The files are not encrypted; that is the job of disk encryption.
package chats

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hobkeep/hobkeep/internal/home"
)

// MaxBytes bounds one saved conversation. It leaves room above
// api.MaxChatBytes for the model's thoughts, which are saved but not sent.
const MaxBytes = 8 << 20

// Message is one turn.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// Thinking is what a reasoning model wrote before its answer.
	Thinking string `json:"thinking,omitempty"`
	// ThinkingSeconds is how long that took.
	ThinkingSeconds int    `json:"thinking_seconds,omitempty"`
	Model           string `json:"model,omitempty"`
}

// Chat is one conversation.
type Chat struct {
	Title    string    `json:"title"`
	Model    string    `json:"model"`
	Messages []Message `json:"messages"`
}

// Entry is one line of the list.
type Entry struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Model   string    `json:"model"`
	Updated time.Time `json:"updated"`
}

// Store is a folder of conversations.
type Store struct{ dir string }

// At returns the store in dir, which is made on the first save.
func At(dir string) *Store { return &Store{dir: dir} }

// Dir is where the current user's conversations are.
func Dir() (string, error) {
	h, err := home.Default()
	if err != nil {
		return "", err
	}
	return h + "-chats", nil
}

// ids are made by the page: 16 random bytes in hex. Nothing else becomes
// part of a path.
var idRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (s *Store) path(id string) (string, error) {
	if !idRE.MatchString(id) {
		return "", fs.ErrNotExist
	}
	return filepath.Join(s.dir, id+".json"), nil
}

func (s *Store) read(id string) (Chat, error) {
	p, err := s.path(id)
	if err != nil {
		return Chat{}, err
	}
	f, err := os.Open(p) // #nosec G304 -- a checked id inside our own folder
	if err != nil {
		return Chat{}, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 2*MaxBytes))
	if err != nil {
		return Chat{}, err
	}
	var c Chat
	if err := json.Unmarshal(b, &c); err != nil {
		return Chat{}, fmt.Errorf("%s is damaged: %w", p, err)
	}
	return c, nil
}

// Get returns one conversation.
func (s *Store) Get(id string) (Chat, error) { return s.read(id) }

// ids lists the saved conversations; other files are left alone.
func (s *Store) ids() ([]fs.DirEntry, error) {
	ents, err := os.ReadDir(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return slices.DeleteFunc(ents, func(e fs.DirEntry) bool {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		return !ok || !idRE.MatchString(id) || !e.Type().IsRegular()
	}), err
}

// List returns the conversations, the last changed first. A damaged file is
// listed too, so that it can be deleted.
func (s *Store) List() ([]Entry, error) {
	ents, err := s.ids()
	if err != nil {
		return nil, err
	}
	out := []Entry{}
	for _, e := range ents {
		fi, err := e.Info()
		if err != nil {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		c, err := s.read(id)
		if err != nil {
			c.Title = "Damaged chat"
		}
		out = append(out, Entry{ID: id, Title: c.Title, Model: c.Model, Updated: fi.ModTime().UTC()})
	}
	slices.SortFunc(out, func(a, b Entry) int {
		return cmp.Or(b.Updated.Compare(a.Updated), strings.Compare(a.ID, b.ID))
	})
	return out, nil
}

// Put saves a conversation, replacing an older version of it.
func (s *Store) Put(id string, c Chat) error {
	p, err := s.path(id)
	if err != nil {
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	if err := home.CheckPrivate(s.dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir, "new-*.tmp") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), p)
}

// Delete removes one conversation.
func (s *Store) Delete(id string) error {
	p, err := s.path(id)
	if err != nil {
		return err
	}
	return os.Remove(p)
}

// DeleteAll removes every conversation.
func (s *Store) DeleteAll() error {
	ents, err := s.ids()
	for _, e := range ents {
		err = errors.Join(err, os.Remove(filepath.Join(s.dir, e.Name())))
	}
	// Saves that a crash cut short hold a conversation too.
	left, _ := filepath.Glob(filepath.Join(s.dir, "new-*.tmp"))
	for _, p := range left {
		err = errors.Join(err, os.Remove(p))
	}
	return err
}

// Remove deletes every conversation and the folder, unless the folder holds
// something else.
func (s *Store) Remove() error {
	if err := s.DeleteAll(); err != nil {
		return err
	}
	return os.Remove(s.dir)
}
