# Web dashboard

```bash
hobkeep ui
```

This opens the page in your browser, or prints a link if there is none.
`hobkeep up` opens it too, on the chat. Ctrl-C stops the page; the stack keeps
running. The menu on the left has:

- **Chat:** talk to the models on this computer. Your chats are listed under
  the menu, and you can delete one or all of them. See [below](#chat).
- **Status:** one sentence that says how hobkeep is doing, the refused
  attempts to reach the internet in the last 24 hours, the free space for
  models, and the services, with any that need attention first. You can turn
  game mode on and off here.
- **Internet:** the refused attempts as a chart and a list, for the last 24
  hours, 7 days or 30 days. Filter by service or address, sort the list, or
  select a bar to list only that hour or day.
- **Models**, and what fills the drive they are on.
- **Security:** the security check, worst results first. It runs only when
  you ask. Until then, "All good" on the status page does not cover it.
- **Logs**, by period, service, level and text. The page loads at most the
  last 500 lines of each service, and searches only those. Programs write
  levels in their own way, so "warnings and errors" is a guess: search
  everything before you conclude that nothing went wrong.

For the speed and the load of the machine over time, turn on the
[load charts](dashboards.md). The status page then links to them.

## Chat

The chat page shows formatted text, lists, tables and code, and a reasoning
model's thoughts if you open them. For models that can reason before they
answer, such as Qwen3.5, there is a **Think first** switch. It is off when the
page opens: thinking can help with hard questions, but often takes many times
as long as the answer.

The page has no accounts, file uploads or plug-ins.
[Open WebUI](https://docs.openwebui.com) has those. It is still part of the
stack, with its own chats, and the status page links to it.

- **Chats are files on your computer**, in a folder named `hobkeep-chats`:
  `~/Library/Application Support` on a Mac, `~/.local/share` on Linux and
  `%LOCALAPPDATA%` on Windows. With `HOBKEEP_HOME` set, it is next to that
  folder. On a Mac and on Linux, only your user account can open it.
  The files are not encrypted: turn on disk encryption for that.
- **The engine does not store what you write.** It passes a message to the
  model through [hobkeep-edge](edge.md), like any other app, with a key that
  may only chat and list models. So game mode and the rate limit count here
  too. `hobkeep keys list` shows the key as `hobkeep-chat`. If you revoke it,
  the next message makes a new one.
- **Links in answers are text, and images are not loaded.** A model that was
  tricked by something you pasted could otherwise put your words in an address
  and send them out when you select it. Copy an address if you trust it.
- `hobkeep uninstall` deletes your chats. `--keep-data` keeps them. If other
  people on this computer used the page, it does not touch theirs.

## Security

- **Only while you use it.** The page is served on 127.0.0.1, on a random
  port, by the command you started, with your own rights. The engine itself
  still has no network port.
- **The link works once, within 5 minutes.** Its code is after the `#`, which
  browsers never send or log. The page trades it for a token, which it keeps
  for that tab only and sends in a header. If someone else opens the link
  first, yours fails: stop the command and start it again.
- **No cookies**, so another site or a program on another port cannot use your
  session. Requests with another Host or Origin are refused too.
- **It can do less than the command line.** It cannot see or create API keys,
  download or move models, or start and stop the stack.
- **Text from containers stays text.** It is never turned into HTML, and the
  page may load nothing from elsewhere.

Programs running as you can read your browser's data, and so this page too.
They could also run `hobkeep` themselves.
