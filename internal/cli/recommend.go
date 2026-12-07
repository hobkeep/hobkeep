package cli

import (
	"context"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/catalog"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/recommend"
)

func newModelsRecommendCmd(o *options) *cobra.Command {
	var (
		asJSON, all, custom bool
		reserve             float64
		ro                  recommend.Options
		accept              []string
	)
	cmd := &cobra.Command{
		Use:   "recommend",
		Short: "Recommend models for this machine's hardware",
		Long: "Sizes each catalog model by its file and KV cache, places it on the GPU,\n" +
			"GPU + RAM (MoE experts in RAM), or CPU, estimates its speed from memory\n" +
			"bandwidth, and picks the best per task. Nothing is downloaded.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), hardwareTimeout)
			defer cancel()
			r, err := o.hardwareReport(ctx, false)
			if err != nil {
				return err
			}
			var cat *catalog.Catalog
			if c, ok := o.service(); ok {
				list, err := c.Models(cmd.Context())
				if err != nil {
					return err
				}
				cat = &catalog.Catalog{Models: list.Catalog}
			} else {
				root, err := home.Default()
				if err != nil {
					return err
				}
				if cat, err = localCatalog(cmd, root); err != nil {
					return err
				}
			}
			ro.ReserveVRAM = uint64(reserve * recommend.GiB)
			ro.Accepted, ro.Custom = accept, custom
			p := recommend.Recommend(r, cat, ro)
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), p)
			}
			return printPlan(cmd.OutOrStdout(), p, all)
		},
	}
	f := cmd.Flags()
	f.BoolVar(&asJSON, "json", false, "print JSON")
	f.BoolVar(&all, "all", false, "show every candidate, with why it was or was not picked")
	f.BoolVar(&custom, "custom", false, "allow dense models to spill to system RAM (slow)")
	f.Float64Var(&reserve, "reserve-vram", 0, "GiB of VRAM to keep free for games and the desktop")
	f.Int64Var(&ro.ChatContext, "chat-context", 0, "chat context in tokens (default 16384)")
	f.Int64Var(&ro.CodingContext, "coding-context", 0, "coding context in tokens (default 32768)")
	f.StringSliceVar(&accept, "accept-licence", nil, "licence ids to allow besides Apache-2.0 and MIT")
	return cmd
}

func printPlan(w io.Writer, p recommend.Plan, all bool) error {
	m := p.Machine
	switch {
	case m.Unified:
		fmt.Fprintf(w, "Memory: %s, %.1f GiB usable for models, %.0f GB/s\n", m.GPUName, float64(m.GPUBudget)/recommend.GiB, m.GPUBW)
	case m.GPUBudget > 0:
		fmt.Fprintf(w, "GPU: %s, %.1f GiB usable, %.0f GB/s. RAM: %.1f GiB usable for CPU or MoE experts.\n",
			m.GPUName, float64(m.GPUBudget)/recommend.GiB, m.GPUBW, float64(m.RAMBudget)/recommend.GiB)
	default:
		fmt.Fprintf(w, "No usable GPU. RAM: %.1f GiB usable.\n", float64(m.RAMBudget)/recommend.GiB)
	}
	fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "TASK\tMODEL\tRUNS ON\tCONTEXT\tSPEED\tDOWNLOAD")
	for _, task := range []string{catalog.TaskChat, catalog.TaskCoding} {
		c, ok := p.Picks[task]
		if !ok {
			fmt.Fprintf(tw, "%s\tnothing fits\t\t\t\t\n", task)
			continue
		}
		speed := fmt.Sprintf("~%.0f tok/s", c.TokensPerSec)
		if c.Slow {
			speed += " (slow)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%dk, %s cache\t%s\t%.1f GB\n", task, c.Model, c.Placement, c.Context>>10, c.KVType, speed, float64(c.DownloadSize)/1e9)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if p.Merged {
		fmt.Fprintln(w, "\nOne model serves both tasks: the two picks would not stay loaded together, and swapping costs seconds on every switch.")
	}
	if all {
		fmt.Fprintln(w)
		tw = tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "TASK\tMODEL\tRUNS ON\tSPEED\tSCORE\tNOTE")
		for _, c := range p.Candidates {
			note := c.Excluded
			if note == "" {
				note = "ok"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%.0f tok/s\t%.3f\t%s\n", c.Task, c.Model, c.Placement, c.TokensPerSec, c.Score, note)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	fmt.Fprintln(w, "\nSpeeds are estimates from memory bandwidth; a benchmark will measure them.")
	for _, n := range append(p.Notes, m.Estimated...) {
		fmt.Fprintf(w, "note: %s\n", n)
	}
	return nil
}
