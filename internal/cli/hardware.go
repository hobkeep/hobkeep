package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/hardware"
)

const hardwareTimeout = 30 * time.Second

func newHardwareCmd(o *options) *cobra.Command {
	var asJSON, local bool
	cmd := &cobra.Command{
		Use:   "hardware",
		Short: "Show the CPU, memory, GPUs and disks hobkeep detected",
		Long: "Show the CPU, memory, GPUs and disks hobkeep detected.\n\n" +
			"Asks the running engine; if none is running, detects in this process.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), hardwareTimeout)
			defer cancel()
			r, err := o.hardwareReport(ctx, local)
			if err != nil {
				return err
			}
			if asJSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(r)
			}
			return printHardware(cmd.OutOrStdout(), r)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "output as JSON")
	cmd.Flags().BoolVar(&local, "local", false, "detect in this process instead of asking the engine")
	cmd.AddCommand(newHardwareCaptureCmd())
	return cmd
}

func (o *options) hardwareReport(ctx context.Context, local bool) (hardware.Report, error) {
	if !local {
		if c, err := o.client(); err == nil {
			if r, err := c.Hardware(ctx); err == nil {
				return r, nil
			}
		}
	}
	return hardware.Detect(ctx, hardware.DefaultSources()), nil
}

func newHardwareCaptureCmd() *cobra.Command {
	var out string
	cmd := &cobra.Command{
		Use:   "capture",
		Short: "Save raw hardware probe output for a bug report or test fixture",
		Long: "Save the raw output of every command and file hardware detection reads, " +
			"with serial numbers, UUIDs, your user name and host name removed.\n\n" +
			"Review the files before sharing them.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*hardwareTimeout)
			defer cancel()
			files, err := hardware.Capture(ctx, hardware.DefaultSources(), out)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Wrote %d files to %s:\n", len(files), out)
			for _, f := range files {
				fmt.Fprintf(cmd.OutOrStdout(), "  %s\n", f)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&out, "out", "o", "hobkeep-hardware-capture", "directory to write to")
	return cmd
}

func printHardware(w io.Writer, r hardware.Report) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	p := func(format string, args ...any) { fmt.Fprintf(tw, format+"\n", args...) }

	env := ""
	if r.Environment != hardware.EnvNative {
		env = " (" + string(r.Environment) + ")"
	}
	p("System\t%s/%s%s", r.OS, r.Arch, env)

	c := r.CPU
	cores := fmt.Sprintf("%d cores / %d threads", c.PhysicalCores, c.LogicalCores)
	if c.PerformanceCores > 0 {
		cores += fmt.Sprintf(", %d performance", c.PerformanceCores)
	}
	p("CPU\t%s\t%s\t%s", orDash(c.Model), cores, features(c.Features))

	mem := fmt.Sprintf("%s total, %s available", gib(r.Memory.TotalBytes), gib(r.Memory.AvailableBytes))
	if r.Memory.HostTotalBytes > 0 {
		mem += fmt.Sprintf(" (Windows host: %s)", gib(r.Memory.HostTotalBytes))
	}
	p("Memory\t%s", mem)

	if len(r.GPUs) == 0 {
		p("GPU\tnone found; models will run on the CPU")
	}
	for _, g := range r.GPUs {
		detail := []string{}
		switch {
		case g.UnifiedMemory:
			detail = append(detail, "unified memory")
		case g.MemoryBytes > 0:
			detail = append(detail, gib(g.MemoryBytes)+" VRAM")
		}
		if g.Cores > 0 {
			detail = append(detail, fmt.Sprintf("%d GPU cores", g.Cores))
		}
		if g.Driver != "" {
			detail = append(detail, "driver "+g.Driver)
		}
		if g.CUDAVersion != "" {
			detail = append(detail, "CUDA "+g.CUDAVersion)
		}
		if g.Metal != "" {
			detail = append(detail, g.Metal)
		}
		status := "usable"
		if !g.Usable {
			status = "not used: " + g.Reason
		}
		p("GPU\t%s\t%s\t%s", g.Model, strings.Join(detail, ", "), status)
	}

	for _, d := range r.Disks {
		name := d.Mount
		if d.Label != "" {
			name += " (" + d.Label + ")"
		}
		kind := string(d.Kind)
		if d.External {
			kind += ", external"
		}
		pct := 0.0
		if d.TotalBytes > 0 {
			pct = 100 * float64(d.TotalBytes-d.FreeBytes) / float64(d.TotalBytes)
		}
		p("Disk\t%s\t%s free of %s (%.0f%% used)\t%s", name, gib(d.FreeBytes), gib(d.TotalBytes), pct, kind)
		if d.Note != "" {
			p("\t  %s", d.Note)
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, n := range r.Notes {
		fmt.Fprintf(w, "\nNote: %s\n", n)
	}
	for _, wmsg := range r.Warnings {
		fmt.Fprintf(w, "\nWarning: %s\n", wmsg)
	}
	return nil
}

func gib(b uint64) string {
	const g = 1 << 30
	if b >= 1000*g {
		return fmt.Sprintf("%.1f TiB", float64(b)/(1<<40))
	}
	return fmt.Sprintf("%.1f GiB", float64(b)/g)
}

func features(f hardware.Features) string {
	var s []string
	if f.AVX2 {
		s = append(s, "AVX2")
	}
	if f.AVX512F {
		s = append(s, "AVX-512")
	}
	if f.NEON {
		s = append(s, "NEON")
	}
	return strings.Join(s, " ")
}
