package cli

import (
	"bufio"
	"errors"
	"fmt"

	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/bundle"
	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/models"
	"github.com/hobkeep/hobkeep/internal/stack"
	"github.com/hobkeep/hobkeep/internal/storage"
)

func newModelsCmd(o *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "models",
		Short: "List and download models from the catalog",
		Long: "Models come only from the catalog: each file is pinned to a source, an\n" +
			"immutable revision, a size and a SHA-256, and is verified before it enters\n" +
			"the models folder. Every connection is written to the egress log.",
	}
	cmd.AddCommand(newModelsListCmd(o), newModelsPullCmd(o), newModelsVerifyCmd(o), newModelsRecommendCmd(o), newModelsChooseCmd(o))
	return cmd
}

func newModelsListCmd(o *options) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "Show catalog models and which are installed",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var resp api.ModelsResponse
			if c, ok := o.service(); ok {
				r, err := c.Models(cmd.Context())
				if err != nil {
					return err
				}
				resp = r
			} else {
				root, err := home.Default()
				if err != nil {
					return err
				}
				cat, err := localCatalog(cmd, root)
				if err != nil {
					return err
				}
				resp = api.ModelsResponse{Installed: []string{}, Catalog: cat.Models}
				dir, err := storage.ModelsDir(root)
				if err != nil {
					return err
				}
				if ms, err := stack.ScanModels(dir); err == nil {
					for _, m := range ms {
						resp.Installed = append(resp.Installed, m.File)
					}
				}
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), resp)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tNAME\tSIZE\tLICENCE\tINSTALLED")
			for _, m := range resp.Catalog {
				in := "yes"
				for _, f := range m.Files {
					if !slices.Contains(resp.Installed, f.Name) {
						in = "no"
					}
				}
				lic := m.Licence.ID
				if m.Licence.RequiresAcceptance {
					lic += " (must accept)"
				}
				fmt.Fprintf(tw, "%s\t%s\t%.1f MB\t%s\t%s\n", m.ID, m.Name, float64(m.Size())/(1<<20), lic, in)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newModelsPullCmd(o *options) *cobra.Command {
	var accept bool
	cmd := &cobra.Command{
		Use:   "pull ID",
		Short: "Download a catalog model and verify it",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// The catalog that counts is the one the downloader will use:
			// the engine's under the service, else this machine's.
			c, service := o.service()
			var cat *catalog.Catalog
			var root string
			if service {
				list, err := c.Models(cmd.Context())
				if err != nil {
					return err
				}
				cat = &catalog.Catalog{Models: list.Catalog}
			} else {
				var err error
				if root, err = home.Default(); err != nil {
					return err
				}
				if cat, err = localCatalog(cmd, root); err != nil {
					return err
				}
			}
			m, ok := cat.Model(args[0])
			if !ok {
				return fmt.Errorf("no model %q in the catalog; see hobkeep models list", args[0])
			}
			errw := cmd.ErrOrStderr()
			if m.Licence.RequiresAcceptance && !accept {
				fmt.Fprintf(errw, "%s is under the %s licence: %s\n", m.Name, m.Licence.ID, m.Licence.URL)
				if !isTerminal(cmd.InOrStdin()) {
					return errors.New("this licence must be accepted: read it, then pass --accept-licence")
				}
				if !confirm(errw, bufio.NewReader(cmd.InOrStdin()), "Do you accept it?") {
					return errors.New("licence not accepted; nothing downloaded")
				}
				accept = true
			}
			progress := func(l string) { fmt.Fprintln(errw, l) }
			var res *models.Result
			var err error
			if service {
				res, err = c.ModelsPull(cmd.Context(), api.ModelsPullRequest{ID: m.ID, AcceptLicence: accept}, progress)
			} else {
				res, err = models.Pull(cmd.Context(), root, cat, m.ID, models.PullOptions{AcceptLicence: accept, Progress: progress})
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Installed %s: %s. Run hobkeep up to load it.\n", res.Model, strings.Join(res.Files, ", "))
			return nil
		},
	}
	cmd.Flags().BoolVar(&accept, "accept-licence", false, "accept the model's licence (shown by hobkeep models list)")
	return cmd
}

func newModelsVerifyCmd(o *options) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Re-hash installed models and compare them with what was installed",
		Long: "Reads every model in full and compares its SHA-256 with the one it was\n" +
			"installed with, which hobkeep keeps outside the models folder. Use it after\n" +
			"a removable drive has been in another machine. It takes as long as reading\n" +
			"the files: minutes for large models on a hard disk. Exits non-zero when a\n" +
			"model changed or is missing.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			progress := func(l string) { fmt.Fprintln(cmd.ErrOrStderr(), l) }
			var files []models.VerifiedFile
			var err error
			if c, ok := o.service(); ok {
				files, err = c.ModelsVerify(cmd.Context(), progress)
			} else {
				var root string
				if root, err = home.Default(); err != nil {
					return err
				}
				files, err = models.Verify(cmd.Context(), root, progress)
			}
			if err != nil {
				return err
			}
			bad := 0
			for _, f := range files {
				if f.Status == models.VerifyChanged || f.Status == models.VerifyMissing {
					bad++
				}
			}
			out := cmd.OutOrStdout()
			if asJSON {
				if err := writeJSON(out, api.ModelsVerifyResponse{Files: files}); err != nil {
					return err
				}
			} else {
				if len(files) == 0 {
					fmt.Fprintln(out, "No models are installed.")
				}
				tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
				for _, f := range files {
					fmt.Fprintf(tw, "%s\t%s\t%s\n", f.Status, f.Name, f.Detail)
				}
				if err := tw.Flush(); err != nil {
					return err
				}
			}
			if bad > 0 {
				return fmt.Errorf("%d model file(s) changed or missing; delete a changed file and download it again with hobkeep models pull", bad)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// localCatalog is the catalog this machine uses, with a warning when the
// signed one is stale.
func localCatalog(cmd *cobra.Command, root string) (*catalog.Catalog, error) {
	cat, src, stale, err := bundle.Catalog(root, time.Now())
	if err != nil {
		return nil, err
	}
	if stale {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: the %s catalog is stale (its signature has expired); run hobkeep update check\n", src)
	}
	return cat, nil
}
