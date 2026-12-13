# Dashboards

```bash
hobkeep up --dashboards          # on, and remembered for the next up
hobkeep up --dashboards=false    # off again; the collected numbers stay
```

This adds Prometheus, which collects numbers, and Grafana, which draws them.
They are off by default because they use about 400 MB of memory.

Open `http://dash.hobkeep.localhost:7000`. The user is `admin`, and
`hobkeep up --dashboards` prints the first password. Change it after signing
in.

The hobkeep dashboard shows, per model, the speed, the tokens read and
written, and how long answers take to start and to finish. It also shows API
requests by key, refused requests by reason, and whether game mode is on.
GPU, memory and container load, logs and alerts are not there yet. The numbers
come from [the edge](edge.md#metrics).

## Security

- **No new port.** Grafana is reached only through the edge on 127.0.0.1, with
  the same Host and Origin checks as the chat app, and needs its own login.
  Prometheus has no login, so it is not reachable from outside the stack at
  all.
- **Same lockdown as the rest:** no internet, read-only root, no capabilities,
  your own user, images pinned by digest.
- **Nothing is sent out.** Grafana's usage reports, update checks, news,
  Gravatar, plugin installs, public dashboards and snapshots are off.
- **Prometheus cannot control anything.** It holds a token that reads the
  edge's metrics and nothing else.
- **No prompts or answers** are in the numbers. They do show when you use the
  AI and how much, for up to 30 days or 1 GB. They are in `state/prometheus`
  and are deleted by `hobkeep uninstall`.
- Grafana is a large program with frequent security fixes. hobkeep takes new
  versions 14 days after their release, so leave the dashboards off if you do
  not use them.
- Containers in the stack can reach Prometheus and Grafana's login page. They
  could already reach each other.
