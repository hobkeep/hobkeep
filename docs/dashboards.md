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
Below that are the load of the GPU (NVIDIA only), processor and memory, the
GPU's temperature and power, and the free space for models. Logs are not
there yet. The numbers come from [the edge](edge.md#metrics).

The engine looks at the machine every 15 seconds, only while the dashboards
are on, and does not ask the GPU during game mode. On Windows, processor and
memory are what WSL sees, not all of Windows, and the free space is the
distro's virtual disk unless the models are on another drive. Without the
engine service (a development setup) there is no load to show.

## Alerts

The top of the dashboard, **Needs attention**, names problems as they happen:

| Alert | When |
|---|---|
| hobkeep-edge does not answer | For 2 minutes |
| The hobkeep engine stopped measuring the machine | For 5 minutes, if it measured it in the last day |
| The models cannot be reached | More than 5 failed requests in 15 minutes |
| Less than 10% free space for models | For 5 minutes |
| Memory is nearly full | Less than 5% available for 5 minutes |
| The GPU is at 90 °C or more | For 5 minutes |
| Many requests without a valid API key | More than 20 in 15 minutes: a guess, or an app set up with an old key or none |
| Another website tried to use hobkeep | One refused request in 15 minutes. It was blocked; a page open in your browser sent it |

Alerts are shown, not sent: hobkeep has no internet access to send email or
push messages with. You see them only while you look at the dashboard, and
nothing is checked while the dashboards are off.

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
- **No container sees the machine.** The engine writes the load to one small
  file of numbers, and the edge reads it. There is no monitoring agent with
  access to the host or to Docker.
- **No prompts or answers** are in the numbers. They do show when you use the
  AI and how much, for up to 30 days or 1 GB. They are in `state/prometheus`
  and are deleted by `hobkeep uninstall`.
- Grafana is a large program with frequent security fixes. hobkeep takes new
  versions 14 days after their release, so leave the dashboards off if you do
  not use them.
- Containers in the stack can reach Prometheus and Grafana's login page. They
  could already reach each other.
