// Package uninstall reverses the install manifest and then looks for
// anything hobkeep left behind that the manifest does not know about.
//
// The manifest is an input to a deletion tool, so it is not trusted
// blindly: files and directories are removed only inside the hobkeep
// directory (through os.Root, which refuses to follow symlinks out of it),
// directories elsewhere only if they carry this install's marker, Docker
// objects only if they carry the hobkeep label, and edited user files are
// restored from backup only for a fixed list of files hobkeep edits.
package uninstall

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/manifest"
	"github.com/hobkeep/hobkeep/internal/wsl"
)

// Action is what happened to an item.
type Action string

// Actions.
const (
	ActionRemoved Action = "removed"
	ActionGone    Action = "already gone"
	ActionKept    Action = "kept"
	ActionRefused Action = "refused"
	ActionFailed  Action = "failed"
	ActionPlanned Action = "would remove" // dry run
)

// Item is one line of the report.
type Item struct {
	Kind     manifest.Kind `json:"kind"`
	ID       string        `json:"id"`
	Action   Action        `json:"action"`
	Reason   string        `json:"reason,omitempty"`
	Leftover bool          `json:"leftover,omitempty"` // found by scanning, not in the manifest
}

// Report is the outcome of an uninstall.
type Report struct {
	Time   time.Time `json:"time"`
	Home   string    `json:"home"`
	DryRun bool      `json:"dry_run"`
	Items  []Item    `json:"items"`
	Notes  []string  `json:"notes,omitempty"`
	// Complete is true when nothing hobkeep created remains except items
	// the user chose to keep.
	Complete bool `json:"complete"`
}

// Options control an uninstall.
type Options struct {
	KeepModels bool
	KeepData   bool
	DryRun     bool
	// Ask asks the user a yes/no question. Nil means non-interactive, and
	// every question is answered with the safe choice (keep).
	Ask func(question string) bool
	// WriteReport is called with the final report before the manifest is
	// removed. If it fails, the manifest is kept so nothing is forgotten.
	WriteReport func(Report) error
	// UserHome is the user's home directory, for the edited-file allowlist.
	UserHome string
	// PowerShell restores Windows settings (the Hyper-V firewall); nil
	// off Windows.
	PowerShell wsl.PowerShell
	// WSL removes the hobkeep WSL distro; nil off Windows.
	WSL wsl.WSL
	// Agent stops and removes the native runtime's LaunchAgent; nil off
	// macOS.
	Agent Agent
}

// Agent is the native model runtime's LaunchAgent (macOS).
type Agent interface {
	// Installed reports whether its plist exists or it is loaded.
	Installed(ctx context.Context) bool
	// Remove stops it and deletes its plist.
	Remove(ctx context.Context) error
}

// AgentLabel is the native runtime's LaunchAgent, as stack records it.
const AgentLabel = "io.hobkeep.native"

// Docker is the subset of Docker uninstall needs.
type Docker interface {
	// Labels returns the object's labels; exists is false if it is gone.
	Labels(ctx context.Context, kind manifest.Kind, id string) (labels map[string]string, exists bool, err error)
	Remove(ctx context.Context, kind manifest.Kind, id string) error
	// ListManaged lists objects of kind carrying the hobkeep label.
	ListManaged(ctx context.Context, kind manifest.Kind) ([]string, error)
}

// Docker labels hobkeep puts on everything it creates.
const (
	LabelManaged = "io.hobkeep.managed"
	LabelClass   = "io.hobkeep.class"
)

// DockerKinds are the manifest kinds that are Docker objects, in the order
// leftovers are removed (containers first, they hold the others).
var DockerKinds = []manifest.Kind{manifest.KindContainer, manifest.KindNetwork, manifest.KindVolume, manifest.KindImage}

const secretsNote = "Secret files were overwritten before deletion. On SSDs and copy-on-write " +
	"filesystems that does not reliably erase the old data; full-disk encryption " +
	"(BitLocker, FileVault, LUKS) is what actually protects it."

type run struct {
	ctx    context.Context
	opts   Options
	layout home.Layout
	root   *os.Root
	docker Docker
	m      *manifest.Manifest
	report *Report
	// handled records Docker objects reversed from the manifest, so the
	// leftover scan does not report them twice.
	handled map[string]bool
	shred   bool
}

// Run uninstalls the hobkeep directory at homeDir. docker may be nil when
// Docker is not available; Docker entries are then reported as failed and
// the manifest is kept so a later run can finish.
func Run(ctx context.Context, homeDir string, docker Docker, opts Options) (Report, error) {
	r := &run{
		ctx: ctx, opts: opts, layout: home.At(homeDir), docker: docker,
		report:  &Report{Time: time.Now().UTC(), Home: homeDir, DryRun: opts.DryRun},
		handled: map[string]bool{},
	}
	if err := r.open(); err != nil {
		return *r.report, err
	}
	if r.root != nil {
		defer func() { _ = r.root.Close() }()
	}
	if r.m != nil {
		defer func() { _ = r.m.Close() }()
		r.reverseManifest()
	}
	r.scanDocker()
	r.scanDistro()
	r.scanAgent()
	if r.shred {
		r.report.Notes = append(r.report.Notes, secretsNote)
	}
	return *r.report, r.finish()
}

func (r *run) open() error {
	fi, err := os.Lstat(r.layout.Root)
	if errors.Is(err, fs.ErrNotExist) {
		r.report.Notes = append(r.report.Notes, "No hobkeep directory at "+r.layout.Root+"; only scanning for leftovers.")
		return nil
	}
	if err != nil {
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("%s is not a directory; refusing to touch it", r.layout.Root)
	}
	id, err := home.ReadInstallID(r.layout.Root)
	if err != nil {
		return fmt.Errorf("%s has no valid hobkeep marker (%w); refusing to remove it", r.layout.Root, err)
	}
	r.layout.InstallID = id
	if r.root, err = os.OpenRoot(r.layout.Root); err != nil {
		return err
	}
	if !manifest.Exists(r.layout.Manifest) {
		r.report.Notes = append(r.report.Notes, "No install manifest found; only scanning for leftovers.")
		return nil
	}
	if r.m, err = manifest.Open(r.layout.Manifest); err != nil {
		return err
	}
	if len(r.m.Corrupt) > 0 {
		r.report.Notes = append(r.report.Notes, fmt.Sprintf("Manifest lines %v could not be read and were skipped.", r.m.Corrupt))
	}
	return nil
}

func (r *run) add(it Item) { r.report.Items = append(r.report.Items, it) }

func (r *run) reverseManifest() {
	entries := r.m.Entries()
	slices.Reverse(entries)
	for _, e := range entries {
		if e.State == manifest.StateUndone || e.Kind == manifest.KindHome {
			continue
		}
		it := r.undo(e)
		if !r.opts.DryRun && (it.Action == ActionRemoved || it.Action == ActionGone) {
			if err := r.m.MarkUndone(e.Seq); err != nil {
				it.Action, it.Reason = ActionFailed, "removed, but recording it failed: "+err.Error()
			}
		}
		r.add(it)
	}
}

func (r *run) undo(e manifest.Entry) Item {
	it := Item{Kind: e.Kind, ID: e.ID}
	switch class := e.Attrs[manifest.AttrClass]; {
	case class == manifest.ClassData && r.opts.KeepData:
		it.Action, it.Reason = ActionKept, "--keep-data"
		return it
	case class == manifest.ClassModels && r.opts.KeepModels:
		it.Action, it.Reason = ActionKept, "--keep-models"
		return it
	}
	switch e.Kind {
	case manifest.KindDir, manifest.KindFile, manifest.KindSecret:
		return r.undoPath(e, it)
	case manifest.KindModelsDir:
		return r.undoModelsDir(e, it)
	case manifest.KindFileEdit:
		return r.undoFileEdit(e, it)
	case manifest.KindFirewallRule:
		if e.Attrs[wsl.AttrType] == wsl.TypeHyperV {
			return r.undoHyperV(e, it)
		}
	case manifest.KindContainer, manifest.KindImage, manifest.KindVolume, manifest.KindNetwork:
		r.handled[string(e.Kind)+"/"+e.ID] = true
		return r.undoDocker(e, it)
	case manifest.KindWSLDistro:
		r.handled[string(e.Kind)+"/"+e.ID] = true
		return r.undoDistro(e, it)
	case manifest.KindService:
		if e.Attrs["type"] == "launchd" && e.ID == AgentLabel {
			r.handled[string(e.Kind)+"/"+e.ID] = true
			return r.undoAgent(it)
		}
	}
	it.Action, it.Reason = ActionFailed, "this version of hobkeep cannot reverse a "+string(e.Kind)+"; remove it by hand"
	return it
}

// inside returns path relative to the hobkeep directory, or an error if it
// is not strictly inside it.
func (r *run) inside(path string) (string, error) {
	if r.root == nil {
		return "", errors.New("no hobkeep directory")
	}
	if !filepath.IsAbs(path) {
		return "", errors.New("not an absolute path")
	}
	rel, err := filepath.Rel(r.layout.Root, filepath.Clean(path))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", errors.New("outside the hobkeep directory")
	}
	return rel, nil
}

func (r *run) undoPath(e manifest.Entry, it Item) Item {
	rel, err := r.inside(e.ID)
	if err != nil {
		it.Action, it.Reason = ActionRefused, err.Error()+"; the manifest may have been tampered with"
		return it
	}
	if _, err := r.root.Lstat(rel); errors.Is(err, fs.ErrNotExist) {
		it.Action = ActionGone
		return it
	}
	if r.opts.DryRun {
		it.Action = ActionPlanned
		return it
	}
	if e.Kind == manifest.KindSecret {
		r.shred = true
		if err := shred(r.root, rel); err != nil {
			it.Reason = "overwrite failed (" + err.Error() + "); deleted anyway"
		}
	}
	if err := r.root.RemoveAll(rel); err != nil {
		it.Action, it.Reason = ActionFailed, err.Error()
		return it
	}
	it.Action = ActionRemoved
	return it
}

// shred overwrites a regular file with random bytes before deletion.
func shred(root *os.Root, rel string) error {
	fi, err := root.Lstat(rel)
	if err != nil || !fi.Mode().IsRegular() {
		return err
	}
	f, err := root.OpenFile(rel, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, 32<<10)
	for left := fi.Size(); left > 0; {
		n := min(int64(len(buf)), left)
		if _, err := randRead(buf[:n]); err != nil {
			return err
		}
		if _, err := f.Write(buf[:n]); err != nil {
			return err
		}
		left -= n
	}
	return f.Sync()
}

func (r *run) undoModelsDir(e manifest.Entry, it Item) Item {
	if _, err := r.inside(e.ID); err == nil {
		return r.undoPath(e, it)
	}
	fi, err := os.Lstat(e.ID)
	if errors.Is(err, fs.ErrNotExist) {
		it.Action = ActionGone
		return it
	}
	if err != nil || fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
		it.Action, it.Reason = ActionRefused, "not a plain directory"
		return it
	}
	if id, err := home.ReadInstallID(e.ID); err != nil || id != r.layout.InstallID {
		it.Action, it.Reason = ActionRefused, "no matching hobkeep marker in the folder; not deleting it"
		return it
	}
	q := fmt.Sprintf("Delete the models folder %s?", e.ID)
	if r.opts.Ask == nil || !r.opts.Ask(q) {
		it.Action, it.Reason = ActionKept, "models on another drive are only deleted when you confirm"
		return it
	}
	if r.opts.DryRun {
		it.Action = ActionPlanned
		return it
	}
	if r.opts.WSL != nil {
		// On Windows the distro may have the folder mounted.
		_ = wsl.Stop(r.ctx, r.opts.WSL)
	}
	if err := os.RemoveAll(e.ID); err != nil { // RemoveAll never follows symlinks inside
		it.Action, it.Reason = ActionFailed, err.Error()
		return it
	}
	it.Action = ActionRemoved
	return it
}

// editableFiles are the user files hobkeep may modify (and so restore).
func (r *run) editableFiles() []string {
	if r.opts.UserHome == "" {
		return nil
	}
	return []string{filepath.Join(r.opts.UserHome, ".wslconfig")}
}

func (r *run) undoFileEdit(e manifest.Entry, it Item) Item {
	if !slices.Contains(r.editableFiles(), filepath.Clean(e.ID)) {
		it.Action, it.Reason = ActionRefused, "not a file hobkeep edits; the manifest may have been tampered with"
		return it
	}
	backup := e.Attrs[manifest.AttrBackup]
	if backup == "" { // hobkeep created the file: remove it
		if r.opts.DryRun {
			it.Action = ActionPlanned
			return it
		}
		if err := os.Remove(e.ID); err != nil && !errors.Is(err, fs.ErrNotExist) {
			it.Action, it.Reason = ActionFailed, err.Error()
			return it
		}
		it.Action, it.Reason = ActionRemoved, "hobkeep created it"
		return it
	}
	rel, err := r.inside(backup)
	if err != nil {
		it.Action, it.Reason = ActionRefused, "backup is "+err.Error()
		return it
	}
	data, err := r.root.ReadFile(rel)
	if err != nil {
		it.Action, it.Reason = ActionFailed, "backup unreadable: "+err.Error()
		return it
	}
	if r.opts.DryRun {
		it.Action, it.Reason = ActionPlanned, "restore from backup"
		return it
	}
	// #nosec G703 -- e.ID was checked against editableFiles above.
	if err := os.WriteFile(e.ID, data, 0o600); err != nil {
		it.Action, it.Reason = ActionFailed, err.Error()
		return it
	}
	it.Action, it.Reason = ActionRemoved, "restored your original from backup"
	return it
}

func (r *run) undoDocker(e manifest.Entry, it Item) Item {
	if r.docker == nil {
		it.Action, it.Reason = ActionFailed, "Docker is not reachable; run uninstall again once it is"
		return it
	}
	labels, exists, err := r.docker.Labels(r.ctx, e.Kind, e.ID)
	switch {
	case err != nil:
		it.Action, it.Reason = ActionFailed, err.Error()
		return it
	case !exists:
		it.Action = ActionGone
		return it
	case labels[LabelManaged] != "true":
		it.Action, it.Reason = ActionRefused, "not labelled as a hobkeep object; not removing it"
		return it
	}
	return r.removeDocker(e.Kind, e.ID, labels, it)
}

func (r *run) removeDocker(kind manifest.Kind, id string, labels map[string]string, it Item) Item {
	switch {
	case labels[LabelClass] == manifest.ClassData && r.opts.KeepData:
		it.Action, it.Reason = ActionKept, "--keep-data"
		return it
	case labels[LabelClass] == manifest.ClassModels && r.opts.KeepModels:
		it.Action, it.Reason = ActionKept, "--keep-models"
		return it
	case r.opts.DryRun:
		it.Action = ActionPlanned
		return it
	}
	if err := r.docker.Remove(r.ctx, kind, id); err != nil {
		it.Action, it.Reason = ActionFailed, err.Error()
		return it
	}
	it.Action = ActionRemoved
	return it
}

// scanDocker finds hobkeep-labelled Docker objects the manifest did not
// account for (a crash before Begin, a manual `docker compose up`, a bug)
// and removes them like manifest entries.
func (r *run) scanDocker() {
	if r.docker == nil {
		r.report.Notes = append(r.report.Notes, "Docker is not reachable, so leftover containers, volumes, networks and images were not checked.")
		return
	}
	for _, kind := range DockerKinds {
		ids, err := r.docker.ListManaged(r.ctx, kind)
		if err != nil {
			r.report.Notes = append(r.report.Notes, fmt.Sprintf("Could not list Docker %ss: %v", kind, err))
			continue
		}
		for _, id := range ids {
			if r.handled[string(kind)+"/"+id] {
				continue
			}
			it := Item{Kind: kind, ID: id, Leftover: true}
			labels, exists, err := r.docker.Labels(r.ctx, kind, id)
			switch {
			case err != nil:
				it.Action, it.Reason = ActionFailed, err.Error()
			case !exists:
				continue
			case labels[LabelManaged] != "true":
				continue
			default:
				it = r.removeDocker(kind, id, labels, it)
			}
			r.add(it)
		}
	}
}

// finish writes the report and, if nothing of hobkeep's is left in the
// hobkeep directory, removes the manifest and then the directory itself.
func (r *run) finish() error {
	keptInside := false
	for _, it := range r.report.Items {
		if it.Action == ActionKept || it.Action == ActionFailed {
			if _, err := r.inside(it.ID); err == nil {
				keptInside = true
			}
		}
	}
	r.report.Complete = !slices.ContainsFunc(r.report.Items, func(it Item) bool { return it.Action == ActionFailed })

	removeHome := r.root != nil && !keptInside && !r.opts.DryRun && r.report.Complete
	if r.root != nil {
		it := Item{Kind: manifest.KindHome, ID: r.layout.Root}
		switch {
		case r.opts.DryRun:
			it.Action = ActionPlanned
		case removeHome:
			it.Action = ActionRemoved
		default:
			it.Action, it.Reason = ActionKept, "still holds items listed above; the manifest is kept so uninstall can be run again"
		}
		r.add(it)
	}

	if r.opts.WriteReport != nil {
		if err := r.opts.WriteReport(*r.report); err != nil {
			return fmt.Errorf("writing the report failed, so nothing more was removed: %w", err)
		}
	}
	if !removeHome {
		return nil
	}
	if r.m != nil {
		if err := r.m.Close(); err != nil {
			return err
		}
	}
	// The manifest goes last, after the report; then the marker and the
	// (now empty of anything we track) directory.
	if err := r.root.Remove(filepath.Base(r.layout.Manifest)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_ = r.root.Close()
	return os.RemoveAll(r.layout.Root)
}

// undoHyperV puts the WSL VM's Hyper-V firewall inbound default back.
func (r *run) undoHyperV(e manifest.Entry, it Item) Item {
	if e.ID != wsl.HyperVEntryID {
		it.Action, it.Reason = ActionRefused, "unknown Hyper-V setting; the manifest may have been tampered with"
		return it
	}
	if r.opts.PowerShell == nil {
		it.Action, it.Reason = ActionFailed, "run hobkeep uninstall on Windows, as administrator, to restore the Hyper-V firewall"
		return it
	}
	prev := e.Attrs[wsl.AttrPrevious]
	if r.opts.DryRun {
		it.Action, it.Reason = ActionPlanned, "inbound default back to "+prev
		return it
	}
	if err := wsl.RestoreInbound(r.ctx, r.opts.PowerShell, prev); err != nil {
		it.Action, it.Reason = ActionFailed, err.Error()
		return it
	}
	it.Action, it.Reason = ActionRemoved, "inbound default back to "+prev
	return it
}

// undoDistro unregisters the hobkeep WSL distro, which deletes its disk.
// Only the distro named hobkeep is ever touched, whatever the manifest
// says.
func (r *run) undoDistro(e manifest.Entry, it Item) Item {
	if e.ID != wsl.DistroName {
		it.Action, it.Reason = ActionRefused, "not hobkeep's distro; the manifest may have been tampered with"
		return it
	}
	if r.opts.WSL == nil {
		it.Action, it.Reason = ActionFailed, "run hobkeep uninstall on Windows to remove the WSL distro"
		return it
	}
	ok, err := wsl.Installed(r.ctx, r.opts.WSL)
	switch {
	case err != nil:
		it.Action, it.Reason = ActionFailed, err.Error()
	case !ok:
		it.Action = ActionGone
	case r.opts.DryRun:
		it.Action, it.Reason = ActionPlanned, "wsl --unregister "+wsl.DistroName+" (deletes its disk)"
	default:
		if err := wsl.Unregister(r.ctx, r.opts.WSL); err != nil {
			it.Action, it.Reason = ActionFailed, err.Error()
		} else {
			it.Action, it.Reason = ActionRemoved, "unregistered; its disk is deleted"
		}
	}
	return it
}

// scanDistro reports a hobkeep distro the manifest did not account for.
// It is not removed: a distro of that name that hobkeep did not record
// may be someone else's.
func (r *run) scanDistro() {
	if r.opts.WSL == nil || r.handled[string(manifest.KindWSLDistro)+"/"+wsl.DistroName] {
		return
	}
	ok, err := wsl.Installed(r.ctx, r.opts.WSL)
	if err != nil || !ok {
		return
	}
	r.add(Item{Kind: manifest.KindWSLDistro, ID: wsl.DistroName, Leftover: true, Action: ActionFailed,
		Reason: "not in the manifest, so it was left alone; if it is hobkeep's, remove it with: wsl --unregister " + wsl.DistroName})
}

// undoAgent stops the native runtime and removes its LaunchAgent, so
// nothing restarts it at the next login.
func (r *run) undoAgent(it Item) Item {
	switch {
	case r.opts.Agent == nil:
		it.Action, it.Reason = ActionFailed, "the LaunchAgent can only be removed on macOS"
	case !r.opts.Agent.Installed(r.ctx):
		it.Action = ActionGone
	case r.opts.DryRun:
		it.Action = ActionPlanned
	default:
		if err := r.opts.Agent.Remove(r.ctx); err != nil {
			it.Action, it.Reason = ActionFailed, err.Error()
		} else {
			it.Action = ActionRemoved
		}
	}
	return it
}

// scanAgent removes the LaunchAgent when the manifest lost track of it. Its
// label is hobkeep's own, so it is safe to remove.
func (r *run) scanAgent() {
	key := string(manifest.KindService) + "/" + AgentLabel
	if r.opts.Agent == nil || r.handled[key] || !r.opts.Agent.Installed(r.ctx) {
		return
	}
	it := r.undoAgent(Item{Kind: manifest.KindService, ID: AgentLabel})
	it.Leftover = true
	r.add(it)
}
