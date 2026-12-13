package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/stack"
)

func newGameCmd(o *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "game",
		Short: "Free the GPU while you play (game mode)",
		Long: "Game mode stops the model runtime, which frees all the GPU and system\n" +
			"memory its models use. Until it is off again, chats and API requests are\n" +
			"refused. They are never sent anywhere else.",
	}
	cmd.AddCommand(newGameOnCmd(o), newGameOffCmd(o), newGameStatusCmd(o))
	return cmd
}

func newGameOnCmd(o *options) *cobra.Command {
	var reason string
	cmd := &cobra.Command{
		Use:   "on",
		Short: "Stop the model runtime and refuse AI requests",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if c, ok := o.service(); ok {
				if _, err := c.GamePause(cmd.Context(), reason); err != nil {
					return err
				}
			} else if err := withDocker(cmd.Context(), func(d stack.Docker, root string) error {
				_, err := stack.StartPause(cmd.Context(), d, root, reason)
				return err
			}); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Game mode is on: the models are out of memory and AI requests are refused. Turn it off with hobkeep game off.")
			return nil
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "shown by hobkeep game status, such as the game's name")
	return cmd
}

func newGameOffCmd(o *options) *cobra.Command {
	return &cobra.Command{
		Use:   "off",
		Short: "Start the model runtime again",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if c, ok := o.service(); ok {
				if _, err := c.GameResume(cmd.Context()); err != nil {
					return err
				}
			} else if err := withDocker(cmd.Context(), func(d stack.Docker, root string) error {
				return stack.EndPause(cmd.Context(), d, root)
			}); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Game mode is off. Models load again with the next request.")
			return nil
		},
	}
}

func newGameStatusCmd(o *options) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show whether game mode is on",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := gameStatus(cmd.Context(), o)
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), st)
			}
			if !st.Paused {
				fmt.Fprintln(cmd.OutOrStdout(), "Game mode is off.")
				return nil
			}
			printPaused(cmd.OutOrStdout(), st)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func gameStatus(ctx context.Context, o *options) (api.GameStatus, error) {
	if c, ok := o.service(); ok {
		return c.Game(ctx)
	}
	root, err := home.Default()
	if err != nil {
		return api.GameStatus{}, err
	}
	p, err := stack.Paused(root)
	if err != nil || p == nil {
		return api.GameStatus{}, err
	}
	return api.GameStatus{Paused: true, Reason: p.Reason, Since: &p.Since}, nil
}

func printPaused(out io.Writer, st api.GameStatus) {
	fmt.Fprint(out, "Game mode is on")
	if st.Since != nil {
		fmt.Fprintf(out, " since %s", st.Since.Local().Format(time.DateTime))
	}
	if st.Reason != "" {
		fmt.Fprintf(out, " (%s)", st.Reason)
	}
	fmt.Fprintln(out, ". AI requests are refused until hobkeep game off.")
}

func withDocker(ctx context.Context, f func(stack.Docker, string) error) error {
	root, err := home.Default()
	if err != nil {
		return err
	}
	d, err := stackDocker(ctx)
	if err != nil {
		return err
	}
	return f(d, root)
}
