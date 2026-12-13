# Web dashboard

```bash
hobkeep ui
```

This prints a link to open in your browser. The page shows the services,
your models, blocked attempts to reach the internet and the logs. It can run
the security check, turn game mode on and off, and open the chat. Ctrl-C
stops the page; the stack keeps running.

For charts over time, see [dashboards.md](dashboards.md).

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
  download models, or start and stop the stack.
- **Text from containers stays text.** It is never turned into HTML, and the
  page may load nothing from elsewhere.

Programs running as you can read your browser's data, and so this page too.
They could also run `hobkeep` themselves.
