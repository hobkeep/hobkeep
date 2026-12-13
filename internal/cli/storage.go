package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/hardware"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/install"
	"github.com/hobkeep/hobkeep/internal/recommend"
	"github.com/hobkeep/hobkeep/internal/stack"
	"github.com/hobkeep/hobkeep/internal/storage"
)

func newStorageCmd(o *options) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "storage",
		Short: "Show the models folder, estimate downloads, and choose the models drive",
		Long: "Sizes are in decimal units (1 GB = 1,000,000,000 bytes), as drives are sold.\n" +
			"A download is refused if it would leave less than 1 GiB or 1% of the drive\n" +
			"free, and warns if the drive would end over 80% full.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := storageStatus(cmd.Context(), o)
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), st)
			}
			w := cmd.OutOrStdout()
			where := "on another drive"
			if st.Default {
				where = "the default, inside the hobkeep directory"
			}
			fmt.Fprintf(w, "Models folder: %s (%s)\n", st.ModelsDir, where)
			fmt.Fprintf(w, "Models installed: %s\n", storage.Bytes(st.InstalledBytes))
			if v := st.Volume; v.Total > 0 {
				fmt.Fprintf(w, "Drive: %s free of %s (%.0f%% used)\n", storage.Bytes(v.Free), storage.Bytes(v.Total), 100*float64(v.Total-v.Free)/float64(v.Total))
			}
			if st.Error != "" {
				fmt.Fprintf(w, "Problem: %s\n", st.Error)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	cmd.AddCommand(newStorageEstimateCmd(o), newStorageSetCmd(o))
	return cmd
}

func storageStatus(ctx context.Context, o *options) (storage.Status, error) {
	if c, ok := o.service(); ok {
		return c.Storage(ctx)
	}
	root, err := home.Default()
	if err != nil {
		return storage.Status{}, err
	}
	return storage.Describe(root)
}

// driveEstimate is one row of storage estimate.
type driveEstimate struct {
	storage.Estimate
	Current bool `json:"current"`
}

type estimateResult struct {
	Models []string        `json:"models"`
	Bytes  uint64          `json:"bytes"` // full download size
	Drives []driveEstimate `json:"drives"`
}

func newStorageEstimateCmd(o *options) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "estimate [MODEL...]",
		Short: "Show what downloading models costs on each drive (default: the recommended ones)",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), hardwareTimeout)
			defer cancel()
			r, err := o.hardwareReport(ctx, false)
			if err != nil {
				return err
			}
			cat, installed, err := modelsState(cmd, o)
			if err != nil {
				return err
			}
			if len(args) == 0 {
				p := recommend.Recommend(r, cat, recommend.Options{})
				for _, t := range []string{catalog.TaskChat, catalog.TaskCoding} {
					if c, ok := p.Picks[t]; ok && !slices.Contains(args, c.Model) {
						args = append(args, c.Model)
					}
				}
				if len(args) == 0 {
					return errors.New("no recommended models for this machine; name the models to estimate")
				}
			}
			var files []catalog.File
			for _, id := range args {
				m, ok := cat.Model(id)
				if !ok {
					return fmt.Errorf("no model %q in the catalog; see hobkeep models list", id)
				}
				files = append(files, m.Files...)
			}
			st, err := storageStatus(cmd.Context(), o)
			if err != nil {
				return err
			}
			res := estimate(args, files, installed, st, r.Disks, runtime.GOOS == "windows")
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), res)
			}
			return printEstimate(cmd.OutOrStdout(), res)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// estimate works out each drive's cost. On the drive of the current
// models folder, files already installed cost nothing.
func estimate(ids []string, files []catalog.File, installed []string, st storage.Status, disks []hardware.Disk, fold bool) estimateResult {
	res := estimateResult{Models: ids}
	var rest uint64
	for _, f := range files {
		n := uint64(max(f.Size, 0))
		res.Bytes += n
		if !slices.Contains(installed, f.Name) {
			rest += n
		}
	}
	cur := diskFor(st.ModelsDir, disks, fold)
	seen := false
	for i, d := range disks {
		v := storage.Volume{Path: d.Mount, Total: d.TotalBytes, Free: d.FreeBytes, Kind: d.Kind, External: d.External, Note: d.Note}
		need := res.Bytes
		if i == cur {
			seen = true
			need = rest
			if st.Volume.Total > 0 { // measured just now on the folder itself
				v.Total, v.Free = st.Volume.Total, st.Volume.Free
			}
		}
		res.Drives = append(res.Drives, driveEstimate{Estimate: storage.EstimateFor(v, need), Current: i == cur})
	}
	if !seen && st.Volume.Total > 0 {
		v := st.Volume
		v.Path = st.ModelsDir
		res.Drives = append([]driveEstimate{{Estimate: storage.EstimateFor(v, rest), Current: true}}, res.Drives...)
	}
	return res
}

// diskFor is the index of the disk holding path, -1 if none. On Unix it
// is the disk on the same filesystem (macOS firmlinks put /Users on the
// Data volume, whose mount point is no prefix of it); on Windows (fold),
// and when that finds none, the longest mount point that is a prefix.
func diskFor(path string, disks []hardware.Disk, fold bool) int {
	if !fold {
		for i, d := range disks {
			if storage.SameVolume(path, d.Mount) {
				return i
			}
		}
	}
	best, bestLen := -1, -1
	norm := func(s string) string {
		s = filepath.Clean(s)
		if fold {
			s = strings.ToLower(s)
		}
		return s
	}
	p := norm(path)
	for i, d := range disks {
		m := norm(d.Mount)
		inside := p == m || strings.HasPrefix(p, strings.TrimSuffix(m, string(filepath.Separator))+string(filepath.Separator))
		if inside && len(m) > bestLen {
			best, bestLen = i, len(m)
		}
	}
	return best
}

func printEstimate(w io.Writer, res estimateResult) error {
	fmt.Fprintf(w, "Download: %s, %s in all\n\n", strings.Join(res.Models, ", "), storage.Bytes(res.Bytes))
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "  DRIVE\tKIND\tNEEDS\tFREE NOW\tFREE AFTER\tUSED AFTER\tSTATUS")
	for _, d := range res.Drives {
		mark := " "
		if d.Current {
			mark = "*"
		}
		kind := string(d.Kind)
		if kind == "" {
			kind = "?"
		}
		if d.External {
			kind += ", usb"
		}
		used := "?"
		if d.Total > 0 {
			used = fmt.Sprintf("%.0f%%", d.UsedAfter*100)
		}
		fmt.Fprintf(tw, "%s %s\t%s\t%s\t%s\t%s\t%s\t%s\n", mark, d.Path, kind, storage.Bytes(d.Need), storage.Bytes(d.Free), storage.Bytes(d.FreeAfter), used, d.Status())
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(w, "\n* holds the current models folder; models already there cost nothing.")
	for _, d := range res.Drives {
		if d.Reason != "" {
			fmt.Fprintf(w, "%s: %s\n", d.Path, d.Reason)
		}
		if d.Note != "" {
			fmt.Fprintf(w, "%s: %s\n", d.Path, d.Note)
		}
	}
	return nil
}

func newStorageSetCmd(o *options) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "set-models-dir PATH",
		Short: "Keep models in another folder, such as on a second drive",
		Long: "PATH is created (private, with a hobkeep marker) or must be an empty folder.\n" +
			"Its drive must keep Unix permissions (ext4, APFS, NTFS on Windows; not exFAT\n" +
			"or FAT32). Models are not moved: the current folder must be empty first.\n" +
			"The change takes effect at the next hobkeep up. Pass the default folder to\n" +
			"go back to it. On Windows, name a folder on a Windows drive\n" +
			"(E:\\hobkeep-models), or \"default\" for the distro's own disk.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if hostOS == "windows" {
				return setWindowsModelsDir(cmd, args[0])
			}
			path, err := filepath.Abs(args[0])
			if err != nil {
				return err
			}
			errw := cmd.ErrOrStderr()
			ctx, cancel := context.WithTimeout(cmd.Context(), hardwareTimeout)
			defer cancel()
			if r, err := o.hardwareReport(ctx, false); err == nil {
				if i := diskFor(path, r.Disks, runtime.GOOS == "windows"); i >= 0 {
					d := r.Disks[i]
					v := storage.Volume{Kind: d.Kind, External: d.External, Note: d.Note}
					if v.Slow() {
						why := []string{}
						if d.Kind == hardware.DiskHDD {
							why = append(why, "a spinning disk")
						}
						if d.External {
							why = append(why, "an external drive")
						}
						if d.Note != "" {
							why = append(why, d.Note)
						}
						fmt.Fprintf(errw, "%s is on %s: models will take longer to load (a 20 GB model takes minutes from an HDD, seconds from NVMe).\n", path, strings.Join(why, "; "))
						fmt.Fprintln(errw, "Files on a removable drive can also be changed on another machine: hobkeep re-checks each model's structure and chat templates at every start, not its full hash.")
						if !yes {
							if !isTerminal(cmd.InOrStdin()) {
								return errors.New("pass --yes to use this drive")
							}
							if !confirm(errw, bufio.NewReader(cmd.InOrStdin()), "Use it?") {
								return errors.New("models folder not changed")
							}
						}
					}
				}
			}
			var st storage.Status
			if c, ok := o.service(); ok {
				if st, err = c.SetModelsDir(cmd.Context(), path); err != nil {
					return err
				}
			} else {
				root, err := home.Default()
				if err != nil {
					return err
				}
				if _, err := install.SetModelsDir(root, path); err != nil {
					return err
				}
				if st, err = storage.Describe(root); err != nil {
					return err
				}
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Models folder: %s. It takes effect at the next hobkeep up.\n", st.ModelsDir)
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "use a slow (HDD, USB) drive without asking")
	return cmd
}

// modelsState is the catalog in use and the installed model files.
func modelsState(cmd *cobra.Command, o *options) (*catalog.Catalog, []string, error) {
	if c, ok := o.service(); ok {
		list, err := c.Models(cmd.Context())
		if err != nil {
			return nil, nil, err
		}
		return &catalog.Catalog{Models: list.Catalog}, list.Installed, nil
	}
	root, err := home.Default()
	if err != nil {
		return nil, nil, err
	}
	cat, err := localCatalog(cmd, root)
	if err != nil {
		return nil, nil, err
	}
	var installed []string
	if dir, err := storage.ModelsDir(root); err == nil {
		if ms, err := stack.ScanModels(dir); err == nil {
			for _, m := range ms {
				installed = append(installed, m.File)
			}
		}
	}
	return cat, installed, nil
}
