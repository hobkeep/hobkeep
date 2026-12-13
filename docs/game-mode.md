# Game mode

```bash
hobkeep game on        # free the GPU and refuse AI requests
hobkeep game status
hobkeep game off       # back to normal
```

For now it is switched by hand. Watching for a game to start comes next.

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
- The record is `state/edge/paused.json` in the hobkeep directory. If it
  cannot be read, game mode counts as on.
