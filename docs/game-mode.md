# Game mode

```bash
hobkeep game add cs2.exe   # game mode follows this program
hobkeep game remove cs2.exe
```

The name is the program's file name as Task Manager (or `ps`) shows it. You
can also switch game mode by hand:

```bash
hobkeep game on        # free the GPU and refuse AI requests
hobkeep game status
hobkeep game off       # back to normal
```

## How it notices a game

`hobkeep game watch` looks at the names of running programs every 3 seconds.
It turns game mode on when one of your games starts, and off 10 seconds after
it ends.

- **Windows:** `hobkeep up` and `hobkeep game add` start the watcher hidden in
  the background. It ends when the stack's distro stops or no games are left
  in the list. A game added while the watcher runs counts within a minute.
- **Linux:** run `hobkeep game watch` yourself, for example as a user service
  in `~/.config/systemd/user/hobkeep-game.service`, then
  `systemctl --user enable --now hobkeep-game`:

  ```ini
  [Service]
  ExecStart=/usr/local/lib/hobkeep/hobkeep game watch
  Restart=on-failure

  [Install]
  WantedBy=default.target
  ```

  The path is the service install's copy; without the service, give the path
  of your own binary. For Windows games under
  Proton, use the `.exe` name.
- If you turn game mode off during a game, it stays off until that game ends.
  If you turned it on yourself, the end of a game does not turn it off.

## What it does

- **It stops the model runtime**, the only container that gets the GPU, so
  all its GPU and system memory is freed. Unloading the models would not be
  enough: the next chat message would load one again in the middle of a game.
- **Requests are refused, not queued.** API clients get a 503 with
  `Retry-After: 60`, and the chat page shows that hobkeep is paused. Nothing
  is sent to another machine or a cloud service instead.
- The chat app, the edge and DNS keep running. They use no GPU.
- Game mode survives a restart of the computer. `hobkeep up` refuses to start
  the stack until `hobkeep game off`.
- After `game off`, the next request loads its model again, so the first
  answer takes longer.

## Security

- The refusal comes from the runtime being stopped. The edge only words the
  answer, so a bug in the edge cannot let a request through to a model.
- API clients are told about the pause only after their key is accepted, and
  never which game is running. `hobkeep game status` shows that to local users
  who may use the engine.
- The watcher runs as you, not in the engine. The engine's sandbox hides other
  users' processes, and that stays so. The watcher reads only program names,
  and sends the engine nothing but the name of a game from your list.
- Any program with a listed name counts as that game. The worst a program can
  do with that is pause the AI.
- The record is `state/edge/paused.json` in the hobkeep directory. If it
  cannot be read, game mode counts as on.
