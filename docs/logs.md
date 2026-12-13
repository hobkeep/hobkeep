# Logs

```bash
hobkeep logs                     # the last 50 lines of every service
hobkeep logs open-webui -f       # one service, and keep showing new lines
hobkeep logs --since 10m -n 500
hobkeep logs --json
```

Each service's last 30 MB are kept, until `hobkeep down` removes its
container. The hobkeep engine's own log is in the system journal:
`sudo journalctl -u hobkeep-engine`. Attempts to reach the internet have
their own log: `hobkeep egress watch`.

## Security

- **You don't need access to Docker.** Under the system service, the engine
  reads the logs and hands them over its socket. That works for members of the
  `hobkeep` group, and only for hobkeep's own containers.
- **Text from a container can't control your terminal.** Colours are dropped,
  and other escape sequences, control characters and invisible or
  text-reversing characters are shown as codes.
- **Logs can be private.** They can hold file names, addresses and parts of
  what you wrote, depending on the service. They stay on this machine; read
  them before you share them.
