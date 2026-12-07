package cli

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/bundle"
	"github.com/hobkeep/hobkeep/internal/home"
)

func newUpdateCmd(o *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Check the signed model catalog",
		Long: "The model catalog is updated from a signed data bundle, verified with The\n" +
			"Update Framework. The engine checks it daily; a failed or expired check keeps\n" +
			"the last good catalog. Model downloads are never automatic.",
	}
	var asJSON bool
	status := &cobra.Command{
		Use:   "status",
		Short: "Show the catalog in use and the bundle's version, expiry and last check",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := updateStatus(cmd, o, false)
			if err != nil {
				return err
			}
			return printUpdate(cmd.OutOrStdout(), st, asJSON)
		},
	}
	status.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	check := &cobra.Command{
		Use:   "check",
		Short: "Check the signed catalog now",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := updateStatus(cmd, o, true)
			if err != nil {
				return err
			}
			if err := printUpdate(cmd.OutOrStdout(), st, asJSON); err != nil {
				return err
			}
			if st.Error != "" {
				return errors.New(st.Error)
			}
			return nil
		},
	}
	check.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	cmd.AddCommand(status, check)
	return cmd
}

func updateStatus(cmd *cobra.Command, o *options, check bool) (api.UpdateStatus, error) {
	if c, ok := o.service(); ok {
		if check {
			return c.UpdateCheck(cmd.Context())
		}
		return c.UpdateStatus(cmd.Context())
	}
	root, err := home.Default()
	if err != nil {
		return api.UpdateStatus{}, err
	}
	var cerr error
	if check {
		_, cerr = bundle.Check(cmd.Context(), root, bundle.Options{})
	}
	cat, src, stale, err := bundle.Catalog(root, time.Now())
	if err != nil {
		return api.UpdateStatus{}, err
	}
	st, _ := bundle.ReadStatus(root)
	out := api.UpdateStatus{Configured: bundle.Configured(), Source: src, Published: cat.Published, Stale: stale, Bundle: st}
	if cerr != nil {
		out.Error = cerr.Error()
	}
	return out, nil
}

func printUpdate(w io.Writer, st api.UpdateStatus, asJSON bool) error {
	if asJSON {
		return writeJSON(w, st)
	}
	when := func(t time.Time) string {
		if t.IsZero() {
			return "never"
		}
		return t.Local().Format("2006-01-02 15:04 MST")
	}
	fmt.Fprintf(w, "Catalog in use:   %s, published %s\n", st.Source, st.Published)
	if !st.Configured {
		fmt.Fprintln(w, "Signed catalog:   not configured in this build; the built-in catalog is used")
		return nil
	}
	b := st.Bundle
	if b.Version == 0 {
		fmt.Fprintln(w, "Signed bundle:    none verified yet")
	} else {
		fmt.Fprintf(w, "Signed bundle:    version %d, published %s\n", b.Version, b.Published)
		exp := when(b.Expires)
		if st.Stale {
			exp += " (STALE: run hobkeep update check)"
		}
		fmt.Fprintf(w, "Signature valid:  until %s\n", exp)
	}
	fmt.Fprintf(w, "Last check:       %s\n", when(b.LastCheck))
	fmt.Fprintf(w, "Last good check:  %s\n", when(b.LastGood))
	if b.LastError != "" {
		fmt.Fprintf(w, "Last error:       %s\n", b.LastError)
	}
	return nil
}
