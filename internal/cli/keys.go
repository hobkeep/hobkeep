package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/apikey"
	"github.com/hobkeep/hobkeep/internal/home"
)

// keyStore is replaced in tests.
var keyStore = func() (*apikey.Store, error) {
	dir, err := home.Default()
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("hobkeep is not installed at %s", dir)
	}
	return apikey.NewStore(home.At(dir).EdgeKeys()), nil
}

func newKeysCmd(o *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "keys",
		Short: "Manage per-app API keys for the local API",
		Long: "Each app that calls the local API (an editor plugin, a script, Open WebUI)\n" +
			"gets its own key, scoped to models and routes and rate limited, so one\n" +
			"leaked key can be revoked without touching the rest. Only a hash of each\n" +
			"key is stored; a key is shown once, when it is created.\n\n" +
			"Revocation takes effect within a second, with no restart.",
		Args: cobra.NoArgs,
	}
	cmd.AddCommand(newKeysCreateCmd(o), newKeysListCmd(o), newKeysRevokeCmd(o), newKeysRotateCmd(o))
	return cmd
}

func newKeysCreateCmd(g *options) *cobra.Command {
	var (
		o       apikey.CreateOptions
		expires string
		asJSON  bool
	)
	cmd := &cobra.Command{
		Use:   "create --label NAME",
		Short: "Create a key and print it once",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ttl, err := parseTTL(expires)
			if err != nil {
				return err
			}
			o.TTL = ttl
			if c, ok := g.service(); ok {
				res, err := c.KeysCreate(cmd.Context(), api.KeyCreateRequest{
					Label: o.Label, Models: o.Models, Routes: o.Routes,
					RatePerMin: o.RatePerMin, TTLSeconds: int64(ttl / time.Second),
				})
				if err != nil {
					return err
				}
				return printNewKey(cmd, res.Key, res.Record, asJSON)
			}
			st, err := keyStore()
			if err != nil {
				return err
			}
			tok, rec, err := st.Create(o)
			if err != nil {
				return err
			}
			return printNewKey(cmd, tok.String(), rec, asJSON)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.Label, "label", "", "name of the app using the key (required)")
	f.StringSliceVar(&o.Models, "models", nil, "models the key may use (default: all)")
	f.StringSliceVar(&o.Routes, "routes", nil, "API routes the key may call: "+strings.Join(apikey.KnownRoutes, ", ")+" (default: all)")
	f.IntVar(&o.RatePerMin, "rate", apikey.DefaultRatePerMin, "requests per minute")
	f.StringVar(&expires, "expires", "", "lifetime, e.g. 12h or 30d (default: no expiry)")
	f.BoolVar(&asJSON, "json", false, "print JSON")
	_ = cmd.MarkFlagRequired("label")
	return cmd
}

func newKeysListCmd(g *options) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List keys (never the secrets)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var recs []apikey.Record
			if c, ok := g.service(); ok {
				r, err := c.KeysList(cmd.Context())
				if err != nil {
					return err
				}
				recs = r
			} else {
				st, err := keyStore()
				if err != nil {
					return err
				}
				if recs, err = st.List(); err != nil {
					return err
				}
			}
			if asJSON {
				if recs == nil {
					recs = []apikey.Record{}
				}
				return writeJSON(cmd.OutOrStdout(), recs)
			}
			return printKeys(cmd.OutOrStdout(), recs, time.Now())
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newKeysRevokeCmd(g *options) *cobra.Command {
	return &cobra.Command{
		Use:   "revoke ID|LABEL",
		Short: "Revoke a key; it stops working within a second",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var rec apikey.Record
			if c, ok := g.service(); ok {
				r, err := c.KeysRevoke(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				rec = r
			} else {
				st, err := keyStore()
				if err != nil {
					return err
				}
				if rec, err = st.Revoke(args[0]); err != nil {
					return err
				}
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Revoked %s (%s).\n", rec.ID, rec.Label)
			return nil
		},
	}
}

func newKeysRotateCmd(g *options) *cobra.Command {
	var (
		grace  time.Duration
		asJSON bool
	)
	cmd := &cobra.Command{
		Use:   "rotate ID|LABEL",
		Short: "Replace a key with a new one with the same scope",
		Long: "Issue a new key with the same label, scope and rate limit. The old key is\n" +
			"revoked at once, or keeps working for --grace so the app can be switched.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if grace < 0 {
				return errors.New("--grace must not be negative")
			}
			if c, ok := g.service(); ok {
				res, err := c.KeysRotate(cmd.Context(), args[0], grace)
				if err != nil {
					return err
				}
				return printNewKey(cmd, res.Key, res.Record, asJSON)
			}
			st, err := keyStore()
			if err != nil {
				return err
			}
			tok, rec, err := st.Rotate(args[0], grace)
			if err != nil {
				return err
			}
			return printNewKey(cmd, tok.String(), rec, asJSON)
		},
	}
	cmd.Flags().DurationVar(&grace, "grace", 0, "how long the old key keeps working, e.g. 1h")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func printNewKey(cmd *cobra.Command, key string, rec apikey.Record, asJSON bool) error {
	out := cmd.OutOrStdout()
	if asJSON {
		return writeJSON(out, struct {
			Key string `json:"key"`
			apikey.Record
		}{key, rec})
	}
	fmt.Fprintln(out, key)
	w := cmd.ErrOrStderr()
	fmt.Fprintf(w, "\nKey %s for %q. Models: %s. Routes: %s. Rate: %d/min.\n",
		rec.ID, rec.Label, strings.Join(rec.Models, ","), strings.Join(rec.Routes, ","), rec.RatePerMin)
	if rec.Expires != nil {
		fmt.Fprintf(w, "Expires %s.\n", rec.Expires.Local().Format(time.RFC1123))
	}
	fmt.Fprintln(w, "This is the only time the key is shown. Store it in the app's config or a secret manager.")
	return nil
}

func printKeys(out io.Writer, recs []apikey.Record, now time.Time) error {
	if len(recs) == 0 {
		_, err := fmt.Fprintln(out, "No keys. Create one with: hobkeep keys create --label NAME")
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tLABEL\tSTATUS\tMODELS\tROUTES\tRATE\tCREATED\tEXPIRES")
	for _, r := range recs {
		exp := "-"
		if r.Expires != nil {
			exp = r.Expires.Local().Format("2006-01-02 15:04")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d/min\t%s\t%s\n", r.ID, r.Label, r.Status(now),
			strings.Join(r.Models, ","), strings.Join(r.Routes, ","), r.RatePerMin,
			r.Created.Local().Format("2006-01-02 15:04"), exp)
	}
	return tw.Flush()
}

// parseTTL accepts Go durations plus a whole-days suffix, e.g. 30d.
func parseTTL(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	if d, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(d)
		if err != nil || n < 1 || n > 3650 {
			return 0, fmt.Errorf("--expires %q: want 1d to 3650d", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	t, err := time.ParseDuration(s)
	if err != nil || t <= 0 {
		return 0, fmt.Errorf("--expires %q: want a positive duration such as 12h or 30d", s)
	}
	return t, nil
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
