# hobkeep-edge

hobkeep-edge is the only process in the stack with a published port
(`127.0.0.1:7000`). It is our own Go reverse proxy, shipped inside the
`hobkeep` binary and run in its container as `hobkeep edge serve`.

| Host | Upstream | Who authenticates |
|---|---|---|
| `chat.hobkeep.localhost` | Open WebUI | Open WebUI (its own login) |
| `api.hobkeep.localhost` | llama-swap (our own gateway from v0.4) | The edge, with a per-app key |
| `admin.hobkeep.localhost` | llama-swap admin API | The edge, with the engine's bearer token |

## Request policy, in order

1. **Host allowlist.** The Host must be one of the names above, exactly (no
   trailing dot, no IP literal), with no port or a configured public port.
   Anything else gets **421** and is counted. This is the DNS-rebinding
   defence: a hostile page that rebinds its own name to 127.0.0.1 still
   sends its own name as Host.
2. **Method and path.** `CONNECT` and `TRACE` are refused. Paths with `.` or
   `..` segments are refused. On api and admin, percent-encoded paths are
   refused, so the edge and the upstream can't disagree on the path.
3. **Origin.** An `Origin` header, if present, must be this exact host.
   State-changing and WebSocket requests to the chat host must carry one
   (browsers always send it there). `Sec-Fetch-Site: cross-site` is refused,
   except a top-level GET navigation to the chat host.
4. **Auth.** See below. Every failure gets the same 401 body. The access log
   records the reason.
5. **Scope, rate limit, body checks** (api only).
6. **Proxy.** Client credentials (`Authorization`, `X-Api-Key`, `Api-Key`,
   `Cookie`, `Proxy-Authorization`) are stripped before forwarding, and so
   are incoming `X-Forwarded-*` headers. The api route then gets the
   gateway's master key. `Access-Control-*` response headers from the API
   are dropped, so a web page can't read API responses even if the gateway
   is configured to allow CORS.

## Per-app keys

Format: `hobkeep_<12 hex id>_<43 base62 chars>`, which is 32 random bytes.
Only SHA-256 of the secret is stored, in `<hobkeep dir>/state/edge/keys.json`
(mode 0600). The secret has 256 bits of entropy, so a slow KDF would add
latency and no protection.

```bash
hobkeep keys create --label vscode --models qwen3-coder --expires 90d
hobkeep keys list
hobkeep keys rotate vscode --grace 1h
hobkeep keys revoke vscode
```

- **Scope.** Models (default all) and routes: `chat`, `completions`,
  `embeddings`, `models`. `/v1/models` is filtered to the key's models, and
  `/v1/models/<id>` outside scope is 404. No other API path is reachable
  through the edge, so the gateway's own admin and key routes are not.
- **Rate limit.** Token bucket per key, 60 a minute by default, with a burst
  of one minute's worth. Over the limit returns 429 with `Retry-After`.
- **Revocation.** The edge re-reads the key file every 250 ms and compares
  its contents. This works on every filesystem and bind mount, unlike mtime
  or inotify. A revoked key gets 401 within a second, with no restart.
- **Fail closed.** If the key file can't be read or doesn't validate, every
  key is refused until it is fixed, because a broken file might be hiding a
  revocation. The CLI refuses to overwrite a file it can't parse.
- **Writers.** The CLI takes an exclusive lock on `keys.json.lock`, then
  writes atomically (temp file, fsync, rename). The edge container mounts the
  directory, not the file, so it sees the new inode.
- **Leak detection.** `.gitleaks.toml` has a rule for the format, and CI
  checks that it catches a key from `hobkeep keys create`.

### Body checks on POST routes

The edge has to read the model name to enforce scope, so it must parse the
body the same way the gateway will:

- `Content-Type` must be `application/json`. Bodies are capped at 32 MiB.
- The body must be a single JSON object. Exactly one top-level key may
  case-fold to `model`, and it must be spelt `model` with a string value.
  This blocks duplicate-key and case tricks, where Go and Python parsers
  would pick different values.
- Top-level gateway control fields are refused: fallbacks, client-supplied
  `api_base`/`api_key`, `user_config`/`model_list`, `mock_*`, `litellm_*`,
  cloud credential prefixes and others. Any of them could make the gateway
  call a model or endpoint outside the key's scope.

**Known limit:** that last check is a denylist of known gateway parameters
(LiteLLM's, as the most common) and does not inspect nested objects. v0.1
runs no gateway: the edge talks straight to llama-swap, which ignores these
fields, so the list is defence in depth. The v0.4 gateway turns it into an
allowlist we control.

## Admin route

A bearer token generated at install, compared in constant time, and held
only by the engine. It is never forwarded upstream; the edge sends the runtime's upstream key instead. `GET /metrics` on the
admin host serves per-key counters in Prometheus text format. Label values
come only from hobkeep's own vocabulary (host, key id, status class,
reason), never from the client.

## Access log

The log is JSON lines on stdout, one per request: host, method, path
(without the query string), status, bytes, duration, key id, refusal
reason, and remote address. It never includes secrets, headers or bodies.

## Metrics

`GET /metrics` on the admin host, in Prometheus text format:

| Metric | Meaning |
|---|---|
| `hobkeep_edge_requests_total`, `..._response_bytes_total`, `..._rejected_total` | Traffic by host and API key id; refusals by reason |
| `hobkeep_model_first_byte_seconds`, `hobkeep_model_request_seconds` | Time until an answer starts and until it is complete, per model |
| `hobkeep_model_prompt_tokens_total`, `..._output_tokens_total`, `..._output_seconds_total` | Tokens read and written, and the time spent writing: output tokens divided by seconds is the speed |
| `hobkeep_model_requests_in_flight`, `hobkeep_game_mode` | What is going on now |

- **No prompts or answers.** The edge keeps the last 8 KB of an answer in
  memory until it ends, to read llama.cpp's token counts from it. Only numbers
  are kept.
- A client cannot add series: labels are key ids, hobkeep's own words, and
  names of models that answered. Open WebUI counts as one key, so its users
  are not told apart.
- `metrics_token_file` names a second token that can read `/metrics` and
  nothing else, so a metrics collector does not need the admin token.
- The counters start at zero when the edge restarts.

## Models outside Docker

Nothing turns this on yet; it is for macOS, where models run outside Docker to
use the GPU. With `link_token_file` set, the edge dials nothing for the API and
admin hosts. A native hobkeep process connects to the admin host's `/link`
instead and keeps a few idle connections there, and the edge sends model
requests back through them. So the edge's container needs no way out.

Both sides prove that they know the token with an HMAC over two random values,
and the token is never sent. A program that takes the edge's port while the
edge is down gets no token, no prompts and no connection to the models. The
native process connects the edge to one fixed address on 127.0.0.1, whatever
the edge asks for.

With `require_offline` set, the edge also reads its container's routing table
before every request. If any route leads off the container's own networks, or
the table can't be read, it answers 503 and logs the route. Docker puts the
default route back whenever a container restarts, so checking once at the
start is not enough. Nothing turns this on yet either.
