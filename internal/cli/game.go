package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/hobkeep/hobkeep/internal/api"
	"github.com/hobkeep/hobkeep/internal/engine"
	"github.com/hobkeep/hobkeep/internal/game"
	"github.com/hobkeep/hobkeep/internal/home"
	"github.com/hobkeep/hobkeep/internal/stack"
	"github.com/hobkeep/hobkeep/internal/wsl"
)

func newGameCmd(o *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "game",
		Short: "Free the GPU while you play (game mode)",
		Long: "Game mode stops the model runtime, which frees all the GPU and system\n" +
			"memory its models use. Until it is off again, chats and API requests are\n" +
			"refused. They are never sent anywhere else.\n\n" +
			"Name your games with hobkeep game add, and game mode follows them. On\n" +
			"Windows, hobkeep up starts the watcher; on a Mac, the models' own service\n" +
			"watches (a newly added game counts within a minute); on Linux, run\n" +
			"hobkeep game watch.",
	}
	cmd.AddCommand(newGameOnCmd(o), newGameOffCmd(o), newGameStatusCmd(o), newGameWatchCmd(o),
		newGameListCmd(o, "add", "Turn game mode on while this program runs", func(n string) api.GameListRequest { return api.GameListRequest{Add: n} }),
		newGameListCmd(o, "remove", "Stop watching for this program", func(n string) api.GameListRequest { return api.GameListRequest{Remove: n} }))
	return cmd
}

func newGameOnCmd(o *options) *cobra.Command {
	var reason string
	var auto bool
	cmd := &cobra.Command{
		Use:   "on",
		Short: "Stop the model runtime and refuse AI requests",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if c, ok := o.service(); ok {
				if _, err := c.GamePause(cmd.Context(), api.GamePauseRequest{Reason: reason, Auto: auto}); err != nil {
					return err
				}
			} else if err := withDocker(cmd.Context(), func(d stack.Docker, root string) error {
				_, err := stack.StartPause(cmd.Context(), d, root, reason, auto)
				return err
			}); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Game mode is on: the models are out of memory and AI requests are refused. Turn it off with hobkeep game off.")
			return nil
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "shown by hobkeep game status, such as the game's name")
	cmd.Flags().BoolVar(&auto, "auto", false, "game mode ends with the game (set by hobkeep game watch)")
	_ = cmd.Flags().MarkHidden("auto")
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
			if st.Paused {
				printPaused(cmd.OutOrStdout(), st)
			} else {
				fmt.Fprintln(cmd.OutOrStdout(), "Game mode is off.")
			}
			printGames(cmd.OutOrStdout(), st.Games)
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
	return engine.GameStatus(root)
}

func printGames(out io.Writer, games []string) {
	if len(games) == 0 {
		fmt.Fprintln(out, "No games to watch for. Add one with: hobkeep game add cs2.exe")
		return
	}
	fmt.Fprintf(out, "Games: %s\n", strings.Join(games, ", "))
}

func newGameListCmd(o *options, name, short string, req func(string) api.GameListRequest) *cobra.Command {
	return &cobra.Command{
		Use:   name + " PROGRAM",
		Short: short,
		Long:  short + ".\nPROGRAM is its file name as Task Manager or ps shows it, such as cs2.exe.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			r := req(args[0])
			var games []string
			if c, ok := o.service(); ok {
				st, err := c.GameList(cmd.Context(), r)
				if err != nil {
					return err
				}
				games = st.Games
			} else {
				root, err := home.Default()
				if err != nil {
					return err
				}
				change := game.Add
				if r.Remove != "" {
					change = game.Remove
				}
				if games, err = change(root, args[0]); err != nil {
					return err
				}
			}
			printGames(cmd.OutOrStdout(), games)
			return nil
		},
	}
}

func newGameWatchCmd(o *options) *cobra.Command {
	var background bool
	cmd := &cobra.Command{
		Use:   "watch",
		Short: "Turn game mode on and off as your games start and end",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if background {
				first, err := game.OnlyOne()
				if err != nil || !first {
					return err
				}
			}
			var ctl game.Control = cliControl{o}
			if hostOS == "windows" {
				ctl = distroControl{}
			}
			errw := cmd.ErrOrStderr()
			w := &game.Watcher{Control: ctl, Processes: game.Processes, StopWhenEmpty: background, Log: func(f string, a ...any) {
				fmt.Fprintf(errw, time.Now().Format(time.TimeOnly)+" "+f+"\n", a...)
			}}
			return w.Run(cmd.Context())
		},
	}
	cmd.Flags().BoolVar(&background, "background", false, "one at a time, and only while there are games to watch for")
	_ = cmd.Flags().MarkHidden("background")
	return cmd
}

// cliControl reaches the stack the way the other commands do.
type cliControl struct{ o *options }

func (c cliControl) State(ctx context.Context) (game.State, error) {
	st, err := gameStatus(ctx, c.o)
	return game.State{Paused: st.Paused, Auto: st.Auto, Games: st.Games}, err
}

func (c cliControl) Pause(ctx context.Context, name string) error {
	if cl, ok := c.o.service(); ok {
		_, err := cl.GamePause(ctx, api.GamePauseRequest{Reason: name, Auto: true})
		return err
	}
	return withDocker(ctx, func(d stack.Docker, root string) error {
		_, err := stack.StartPause(ctx, d, root, name, true)
		return err
	})
}

func (c cliControl) Resume(ctx context.Context) error {
	if cl, ok := c.o.service(); ok {
		_, err := cl.GameResume(ctx)
		return err
	}
	return withDocker(ctx, func(d stack.Docker, root string) error { return stack.EndPause(ctx, d, root) })
}

// distroControl reaches the stack in the hobkeep WSL distro. It never starts
// the distro: without it there is nothing to free.
type distroControl struct{}

func (distroControl) run(ctx context.Context, args ...string) ([]byte, error) {
	if ok, err := wsl.Running(ctx, wslRunner); err != nil {
		return nil, err
	} else if !ok {
		return nil, game.ErrGone
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var out, errOut bytes.Buffer
	if err := wsl.Hobkeep(ctx, wslSession, nil, &out, &errOut, append([]string{"game"}, args...)...); err != nil {
		return nil, fmt.Errorf("hobkeep game %s: %w: %s", args[0], err, strings.TrimSpace(errOut.String()))
	}
	return out.Bytes(), nil
}

func (c distroControl) State(ctx context.Context) (game.State, error) {
	b, err := c.run(ctx, "status", "--json")
	if err != nil {
		return game.State{}, err
	}
	var st api.GameStatus
	if err := json.Unmarshal(b, &st); err != nil {
		return game.State{}, err
	}
	return game.State{Paused: st.Paused, Auto: st.Auto, Games: st.Games}, nil
}

func (c distroControl) Pause(ctx context.Context, name string) error {
	_, err := c.run(ctx, "on", "--auto", "--reason="+name)
	return err
}

func (c distroControl) Resume(ctx context.Context) error {
	_, err := c.run(ctx, "off")
	return err
}

func printPaused(out io.Writer, st api.GameStatus) {
	until := "hobkeep game off"
	if st.Auto {
		until = "the game ends, or hobkeep game off"
	}
	fmt.Fprint(out, "Game mode is on")
	if st.Since != nil {
		fmt.Fprintf(out, " since %s", st.Since.Local().Format(time.DateTime))
	}
	if st.Reason != "" {
		fmt.Fprintf(out, " (%s)", st.Reason)
	}
	fmt.Fprintln(out, ". AI requests are refused until "+until+".")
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
