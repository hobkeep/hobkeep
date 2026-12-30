package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/chats"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/uninstall"
	"github.com/hobkeep/hobkeep/internal/wsl"
)

func newUninstallCmd() *cobra.Command {
	var (
		opts       uninstall.Options
		yes        bool
		reportPath string
		asJSON     bool
	)
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Remove everything hobkeep installed and report what is left",
		Long: "Reverse every change in the install manifest, newest first, then scan for\n" +
			"hobkeep-labelled Docker objects the manifest does not know about. Your chats from\n" +
			"hobkeep ui are deleted too, unless you pass --keep-data.\n\n" +
			"A report of everything removed and everything kept is written before the\n" +
			"manifest itself is deleted. Run with --dry-run first to see the plan.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, err := home.Default()
			if err != nil {
				return err
			}
			in := bufio.NewReader(cmd.InOrStdin())
			interactive := isTerminal(cmd.InOrStdin())
			if interactive {
				opts.Ask = func(q string) bool { return confirm(cmd.ErrOrStderr(), in, q) }
			}
			if !opts.DryRun && !yes {
				if !interactive {
					return errors.New("refusing to uninstall without confirmation: pass --yes, or --dry-run to see the plan")
				}
				if !confirm(cmd.ErrOrStderr(), in, "Remove hobkeep from this computer ("+dir+")?") {
					return errors.New("cancelled")
				}
			}
			if runtime.GOOS == "windows" {
				opts.PowerShell = wsl.SystemPowerShell{}
				opts.WSL = wsl.SystemWSL{}
			}
			opts.Agent = nativeAgent()
			if h, err := os.UserHomeDir(); err == nil {
				opts.UserHome = h
				if reportPath == "" && !opts.DryRun {
					reportPath = filepath.Join(h, "hobkeep-uninstall-report-"+time.Now().Format("20060102-150405")+".txt")
				}
			}
			if reportPath != "" {
				if rel, err := filepath.Rel(dir, reportPath); err == nil && !strings.HasPrefix(rel, "..") {
					return errors.New("--report must be outside the hobkeep directory, which is being removed")
				}
				opts.WriteReport = func(r uninstall.Report) error { return writeReportFile(reportPath, r) }
			}
			docker, err := findDocker(cmd.Context())
			if err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "hobkeep: %v\n", err)
			}
			r, runErr := uninstall.Run(cmd.Context(), dir, docker, opts)
			if asJSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				if err := enc.Encode(r); err != nil {
					return err
				}
			} else if err := r.WriteText(cmd.OutOrStdout()); err != nil {
				return err
			}
			if runErr != nil {
				return runErr
			}
			if err := removeChats(cmd.ErrOrStderr(), opts.KeepData, opts.DryRun); err != nil {
				return err
			}
			if reportPath != "" {
				fmt.Fprintf(cmd.ErrOrStderr(), "\nReport saved to %s\n", reportPath)
			}
			if !r.Complete {
				return errors.New("uninstall incomplete")
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.BoolVar(&opts.KeepModels, "keep-models", false, "keep downloaded models")
	f.BoolVar(&opts.KeepData, "keep-data", false, "keep configuration, chat history and other data")
	f.BoolVar(&opts.DryRun, "dry-run", false, "show what would be removed without changing anything")
	f.BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")
	f.StringVar(&reportPath, "report", "", "where to save the report (default: your home folder)")
	f.BoolVar(&asJSON, "json", false, "print the report as JSON")
	return cmd
}

// removeChats deletes the chat page's conversations, which are in a folder
// of the person's own, next to the hobkeep directory.
func removeChats(w io.Writer, keep, dryRun bool) error {
	dir, err := chats.Dir()
	if err != nil {
		return err
	}
	if _, err := os.Lstat(dir); err != nil {
		return nil
	}
	switch {
	case keep:
		fmt.Fprintf(w, "\nKept your chats in %s\n", dir)
	case dryRun:
		fmt.Fprintf(w, "\nWould delete your chats in %s\n", dir)
	default:
		if err := chats.At(dir).Remove(); err != nil {
			return fmt.Errorf("deleting your chats: %w", err)
		}
		fmt.Fprintf(w, "\nDeleted your chats in %s\n", dir)
	}
	return nil
}

// findDocker is replaced in tests so they never touch the real daemon.
var findDocker = func(ctx context.Context) (uninstall.Docker, error) {
	d, err := uninstall.FindDocker(ctx)
	if err != nil {
		return nil, err
	}
	return d, nil
}

func confirm(w io.Writer, in *bufio.Reader, question string) bool {
	fmt.Fprintf(w, "%s [y/N] ", question)
	line, _ := in.ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}

func writeReportFile(path string, r uninstall.Report) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- user-chosen report path; O_EXCL never overwrites
	if err != nil {
		return err
	}
	if err := r.WriteText(f); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
