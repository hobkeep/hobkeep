package cli

import (
	"bufio"
	"errors"
	"fmt"

	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/models"
	"github.com/hobkeep/hobkeep/internal/stack"
)

func newModelsCmd(o *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "models",
		Short: "List and download models from the catalog",
		Long: "Models come only from the catalog: each file is pinned to a source, an\n" +
			"immutable revision, a size and a SHA-256, and is verified before it enters\n" +
			"the models folder. Every connection is written to the egress log.",
	}
	cmd.AddCommand(newModelsListCmd(o), newModelsPullCmd(o))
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
				cat, err := catalog.Load()
				if err != nil {
					return err
				}
				resp = api.ModelsResponse{Installed: []string{}, Catalog: cat.Models}
				if root, err := home.Default(); err == nil {
					if ms, err := stack.ScanModels(home.At(root).Models); err == nil {
						for _, m := range ms {
							resp.Installed = append(resp.Installed, m.File)
						}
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
			cat, err := catalog.Load()
			if err != nil {
				return err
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
			if c, ok := o.service(); ok {
				res, err = c.ModelsPull(cmd.Context(), api.ModelsPullRequest{ID: m.ID, AcceptLicence: accept}, progress)
			} else {
				root, herr := home.Default()
				if herr != nil {
					return herr
				}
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
