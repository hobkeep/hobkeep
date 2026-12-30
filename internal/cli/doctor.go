package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/doctor"
	"github.com/hobkeep/hobkeep/internal/home"
)

// errChecksFailed makes doctor exit non-zero without repeating the report.
var errChecksFailed = errors.New("one or more checks failed")

func newDoctorCmd(o *options) *cobra.Command {
	var asJSON, skipEgress bool
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check that hobkeep works and its secure defaults are in place",
		Long: "Checks the hobkeep directory, the engine socket, the models drive, the\n" +
			"catalog, Docker, every running container against the baseline (no\n" +
			"privileges, capabilities, host namespaces or writable roots; pinned\n" +
			"images; loopback-only ports; telemetry off), the networks, and, live, that\n" +
			"a container on hobkeep's network cannot reach the internet. Exits non-zero\n" +
			"if any check fails.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			var rep doctor.Report
			if c, ok := o.service(); ok {
				r, err := c.Doctor(ctx, skipEgress)
				if err != nil {
					return err
				}
				rep = r
			} else {
				root, err := home.Default()
				if err != nil {
					return err
				}
				env := doctor.Env{Root: root, SkipEgress: skipEgress, NoDocker: hostOS == "windows"}
				if !env.NoDocker {
					dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
					if d, err := stackDocker(dctx); err == nil {
						env.Docker = d
					}
					cancel()
				}
				nativeDoctor(&env, root)
				if doctor.InWSL() {
					env.WSLConf = func() ([]byte, error) { return os.ReadFile("/etc/wsl.conf") }
				}
				rep = doctor.Run(ctx, env)
			}
			if p, err := o.socketPath(); err == nil {
				rep.Results = append([]doctor.Result{doctor.CheckSocket(p)}, rep.Results...)
			}
			hctx, hcancel := context.WithTimeout(ctx, hardwareTimeout)
			if hw, err := o.hardwareReport(hctx, false); err == nil {
				rep.Results = append(rep.Results, doctor.CheckGPU(hw.GPUs))
			}
			hcancel()
			if hostOS == "windows" {
				rep.Results = append(rep.Results, doctor.CheckWindows(ctx, wslRunner, psRunner)...)
				rep.Results = append(rep.Results, distroDoctor(ctx, skipEgress)...)
			}
			if asJSON {
				if err := writeJSON(cmd.OutOrStdout(), rep); err != nil {
					return err
				}
			} else {
				printReport(cmd.OutOrStdout(), rep)
			}
			if rep.Failed() {
				cmd.SilenceUsage = true
				return errChecksFailed
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	cmd.Flags().BoolVar(&skipEgress, "skip-egress", false, "leave out the live egress probe")

	probe := &cobra.Command{
		Use:    "probe-egress",
		Short:  "Try to reach the internet and report what got through (runs inside the probe container)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(doctor.Probe(cmd.Context(), 3*time.Second))
		},
	}
	cmd.AddCommand(probe)
	return cmd
}

func printReport(w io.Writer, r doctor.Report) {
	mark := map[doctor.Status]string{doctor.Pass: "ok  ", doctor.Warn: "WARN", doctor.Fail: "FAIL", doctor.Skip: "skip"}
	for _, x := range r.Results {
		fmt.Fprintf(w, "%s  %s", mark[x.Status], x.Title)
		if x.Detail != "" {
			fmt.Fprintf(w, ": %s", x.Detail)
		}
		fmt.Fprintln(w)
		if x.Fix != "" && (x.Status == doctor.Fail || x.Status == doctor.Warn) {
			fmt.Fprintf(w, "      fix: %s\n", x.Fix)
		}
	}
	c := r.Counts()
	fmt.Fprintf(w, "\n%d passed, %d warnings, %d failed, %d skipped\n", c[doctor.Pass], c[doctor.Warn], c[doctor.Fail], c[doctor.Skip])
}
