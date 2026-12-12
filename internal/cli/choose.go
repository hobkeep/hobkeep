package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/recommend"
	"github.com/hobkeep/hobkeep/internal/storage"
	"github.com/hobkeep/hobkeep/internal/tui"
)

func newModelsChooseCmd(o *options) *cobra.Command {
	var (
		reserve float64
		custom  bool
		host    string
	)
	cmd := &cobra.Command{
		Use:   "choose",
		Short: "Pick models to download, starting from the recommended ones",
		Long: "Shows every catalog model that can run here, with the recommended ones\n" +
			"ticked. Ticking and unticking updates the download size and what it\n" +
			"leaves on the models drive; a set that does not fit cannot be confirmed.\n" +
			"Then asks before downloading anything.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !isTerminal(cmd.InOrStdin()) || !isTerminal(cmd.OutOrStdout()) {
				return errors.New("models choose needs a terminal; use hobkeep models recommend and hobkeep models pull ID")
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), hardwareTimeout)
			r, err := o.hardwareReport(ctx, false)
			cancel()
			if err != nil {
				return err
			}
			cat, installed, err := modelsState(cmd, o)
			if err != nil {
				return err
			}
			st, err := storageStatus(cmd.Context(), o)
			if err != nil {
				return err
			}
			if st.Error != "" {
				return fmt.Errorf("the models folder %s cannot be used: %s", st.ModelsDir, st.Error)
			}
			p := recommend.Recommend(r, cat, recommend.Options{ReserveVRAM: uint64(reserve * recommend.GiB), Custom: custom})
			vol := st.Volume
			vol.Path = st.ModelsDir
			if host != "" {
				if vol, err = onHostDrive(vol, host); err != nil {
					return err
				}
			}
			ids, ok, err := tui.RunPicker(cmd.Context(), tui.NewPicker(tui.Rows(p), vol, needFor(cat, installed)))
			if err != nil || !ok || len(ids) == 0 {
				if err == nil {
					fmt.Fprintln(cmd.OutOrStdout(), "Nothing chosen; nothing downloaded.")
				}
				return err
			}
			return pullChosen(cmd, o, ids, needFor(cat, installed)(ids))
		},
	}
	cmd.Flags().Float64Var(&reserve, "reserve-vram", 0, "GiB of VRAM to keep free for games and the desktop")
	cmd.Flags().BoolVar(&custom, "custom", false, "allow dense models to spill to system RAM (slow)")
	cmd.Flags().StringVar(&host, hostDriveFlag, "", "size and free space, in bytes, of the Windows drive holding the distro")
	_ = cmd.Flags().MarkHidden(hostDriveFlag)
	return cmd
}

// hostDriveFlag is how hobkeep.exe tells models choose, running in the
// distro, what the Windows drive has left: the distro only sees its own
// virtual disk.
const hostDriveFlag = "host-drive"

func hostDriveArg(v storage.Volume) string {
	return fmt.Sprintf("--%s=%d:%d", hostDriveFlag, v.Total, v.Free)
}

// onHostDrive returns the drive with less free space: vol, or the Windows
// drive described by host ("total:free").
func onHostDrive(vol storage.Volume, host string) (storage.Volume, error) {
	t, f, _ := strings.Cut(host, ":")
	total, err1 := strconv.ParseUint(t, 10, 64)
	free, err2 := strconv.ParseUint(f, 10, 64)
	if err := errors.Join(err1, err2); err != nil {
		return vol, fmt.Errorf("--%s: %w", hostDriveFlag, err)
	}
	if free < vol.Free {
		vol.Path, vol.Total, vol.Free = "the Windows drive", total, free
	}
	return vol, nil
}

// needFor returns the bytes still to download for a set of models: files
// already in the models folder cost nothing.
func needFor(cat *catalog.Catalog, installed []string) func([]string) uint64 {
	return func(ids []string) uint64 {
		var n uint64
		seen := map[string]bool{}
		for _, id := range ids {
			m, ok := cat.Model(id)
			if !ok {
				continue
			}
			for _, f := range m.Files {
				if seen[f.Name] || slices.Contains(installed, f.Name) {
					continue
				}
				seen[f.Name] = true
				n += uint64(max(f.Size, 0))
			}
		}
		return n
	}
}

// pullChosen asks once, then downloads each model with models pull (which
// asks about any licence that needs accepting).
func pullChosen(cmd *cobra.Command, o *options, ids []string, need uint64) error {
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Chosen: %v (%s to download).\n", ids, storage.Bytes(need))
	if !confirm(out, bufio.NewReader(cmd.InOrStdin()), "Download now?") {
		fmt.Fprintln(out, "Nothing downloaded. Later: hobkeep models pull ID")
		return nil
	}
	for _, id := range ids {
		pull := newModelsPullCmd(o)
		pull.SetContext(cmd.Context())
		pull.SetIn(cmd.InOrStdin())
		pull.SetOut(out)
		pull.SetErr(cmd.ErrOrStderr())
		if err := pull.RunE(pull, []string{id}); err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}
	}
	return nil
}
