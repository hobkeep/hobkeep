package cli

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/dockercli"
	"github.com/hobkeep/hobkeep/internal/engine"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/manifest"
	"github.com/hobkeep/hobkeep/internal/stack"
	"github.com/hobkeep/hobkeep/internal/storage"
)

// stackDocker is replaced in tests.
var stackDocker = func(ctx context.Context) (stack.Docker, error) { return dockercli.Find(ctx) }

func newUpCmd(o *options) *cobra.Command {
	var (
		port   int
		subnet string
		email  string
		dash   bool

		linuxBinary string
		noOpen      bool
	)
	cmd := &cobra.Command{
		Use:   "up",
		Short: "Start the local AI stack",
		Long: "Prepare the hobkeep directory, generate secrets and config, and start the\n" +
			"stack: llama-swap (llama.cpp), Open WebUI, hobkeep-edge and hobkeep-dns.\n\n" +
			"Only hobkeep-edge is published, on 127.0.0.1. No container can reach the\n" +
			"internet. Models are the .gguf files in the models folder.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			pfx, err := netip.ParsePrefix(subnet)
			if err != nil {
				return fmt.Errorf("--subnet: %w", err)
			}
			var dashboards *bool
			if cmd.Flags().Changed("dashboards") {
				dashboards = &dash
			}
			var res *stack.UpResult
			modelsDir := "the models folder"
			if c, ok := o.service(); ok {
				res, err = c.StackUp(cmd.Context(), api.StackUpRequest{Port: port, Subnet: pfx.String(), AdminEmail: email, Dashboards: dashboards},
					func(line string) { fmt.Fprintln(cmd.ErrOrStderr(), line) })
				if err != nil {
					return err
				}
			} else {
				root, err := home.Default()
				if err != nil {
					return err
				}
				if modelsDir, err = storage.ModelsDir(root); err != nil {
					return err
				}
				d, err := stackDocker(cmd.Context())
				if err != nil {
					return err
				}
				exe, err := os.Executable()
				if err != nil {
					return err
				}
				var linuxExe func(context.Context, home.Layout, *manifest.Manifest) (string, error)
				if runtime.GOOS == "darwin" {
					// The containers run Linux: a release downloads the
					// Linux build its pin names; a development build is told.
					exe = linuxBinary
					linuxExe = func(ctx context.Context, l home.Layout, m *manifest.Manifest) (string, error) {
						return releaseLinuxBinary(ctx, cmd.ErrOrStderr(), l, m)
					}
				}
				res, err = stack.Up(cmd.Context(), stack.Options{
					Root: root, Port: port, Subnet: pfx, AdminEmail: email, Dashboards: dashboards,
					Docker: d, Executable: exe, LinuxExecutable: linuxExe, Out: cmd.ErrOrStderr(), StartNative: startNative(root),
				})
				if err != nil {
					return err
				}
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "\nhobkeep is up.\n  Chat and dashboard: hobkeep ui\n  Open WebUI: %s\n  API:  %s  (create a key: hobkeep keys create --label NAME)\n", res.ChatURL, res.APIURL)
			if res.DashURL != "" {
				fmt.Fprintf(w, "  Dashboards: %s\n", res.DashURL)
			}
			if res.GPU != "" {
				fmt.Fprintf(w, "  Runs on: %s\n", res.GPU)
			} else {
				fmt.Fprintln(w, "  Runs on: the CPU")
			}
			if len(res.Models) == 0 {
				fmt.Fprintf(w, "  No models yet: put a .gguf file in %s and run hobkeep up again.\n", modelsDir)
			} else {
				fmt.Fprintf(w, "  Models: %v\n", res.Models)
			}
			if res.Bootstrapped {
				fmt.Fprintf(w, "\nOpen WebUI admin (shown once; change the password after signing in):\n  Email:    %s\n  Password: %s\n", res.AdminEmail, res.AdminPassword)
			}
			if res.DashPassword != "" {
				fmt.Fprintf(w, "\nDashboards login (change the password after signing in):\n  User:     admin\n  Password: %s\n", res.DashPassword)
			}
			// A person at a desktop gets the chat page, with the dashboard
			// next to it, opened for them; scripts, SSH and CI get the links above.
			opener := ""
			if !noOpen {
				opener = browserOpener(isTerminal(w), os.Getenv)
			}
			if opener == "" {
				return nil
			}
			fmt.Fprintln(w)
			return serveDashboard(cmd.Context(), o, 0, w, opener, "chat")
		},
	}
	cmd.Flags().BoolVar(&dash, "dashboards", false, "run Prometheus and Grafana too; remembered until --dashboards=false")
	cmd.Flags().IntVar(&port, "port", stack.DefaultPort(), "loopback port for hobkeep-edge")
	cmd.Flags().BoolVar(&noOpen, "no-open", false, "do not open the chat page and dashboard in the browser (also: "+EnvNoBrowser+"=1)")
	cmd.Flags().StringVar(&linuxBinary, "linux-binary", "", "macOS, development builds: hobkeep's linux/arm64 build, for the containers (a release downloads its own)")
	cmd.Flags().StringVar(&subnet, "subnet", stack.DefaultSubnet.String(), "IPv4 /24 for the internal network")
	cmd.Flags().StringVar(&email, "admin-email", "admin@hobkeep.localhost", "Open WebUI admin login, used on first start")
	return cmd
}

func newDownCmd(o *options) *cobra.Command {
	return &cobra.Command{
		Use:   "down",
		Short: "Stop the stack (config, data and models are kept)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if c, ok := o.service(); ok {
				if err := c.StackDown(cmd.Context()); err != nil {
					return err
				}
				fmt.Fprintln(cmd.OutOrStdout(), "hobkeep is down.")
				return nil
			}
			root, err := home.Default()
			if err != nil {
				return err
			}
			d, err := stackDocker(cmd.Context())
			if err != nil {
				return err
			}
			// The models stop first, so they do not chase an edge that is gone.
			if err := stopNative(cmd.Context()); err != nil {
				return err
			}
			if err := stack.Down(cmd.Context(), d, root); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "hobkeep is down.")
			return nil
		},
	}
}

func newStatusCmd(o *options) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show the stack's containers",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var rows []stack.ServiceStatus
			if c, ok := o.service(); ok {
				r, err := c.StackStatus(cmd.Context())
				if err != nil {
					return err
				}
				rows = r
			} else {
				d, err := stackDocker(cmd.Context())
				if err != nil {
					return err
				}
				if rows, err = stack.Status(cmd.Context(), d); err != nil {
					return err
				}
			}
			// The service adds this row itself, unless it is an older one.
			if !slices.ContainsFunc(rows, func(r stack.ServiceStatus) bool { return r.Service == engine.NativeService }) {
				if root, err := home.Default(); err == nil {
					if r, ok := engine.NativeStatus(cmd.Context(), root); ok {
						rows = append(rows, r)
					}
				}
			}
			if asJSON {
				if rows == nil {
					rows = []stack.ServiceStatus{}
				}
				return writeJSON(cmd.OutOrStdout(), rows)
			}
			if len(rows) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "hobkeep is not running. Start it with: hobkeep up")
				return nil
			}
			if st, err := gameStatus(cmd.Context(), o); err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: game mode: %v\n", err)
			} else if st.Paused {
				printPaused(cmd.OutOrStdout(), st)
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(tw, "SERVICE\tSTATE\tHEALTH\tPORTS\tIMAGE")
			for _, r := range rows {
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Service, r.State, r.Health, r.Ports, r.Image)
			}
			return tw.Flush()
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}
