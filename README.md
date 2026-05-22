# json-server-go

A configurable, observable JSON-file backed REST server in Go — inspired by
[typicode/json-server](https://github.com/typicode/json-server) and
[tkc/go-json-server](https://github.com/tkc/go-json-server). Designed to be
spun up by an AI coding agent to validate user-supplied JS code against a
predictable REST API.

## Features

- **REST CRUD on any top-level JSON key** — collections (arrays) and singletons (objects)
- **Query parameters** — `_page`, `_limit`, `_sort`, `_order`, `_start`, `_end`, `q=`, field-equality filters
- **JWT auth** (HS256) — optional, with per-method protection (reads/writes/admin)
- **Structured logging** with `log/slog` + rotated log file via lumberjack
- **Admin endpoints** — `/_admin/reset` (restore seed) and `/_admin/snapshot` (dump state) for autonomous test loops
- **chi router** with request id, request log, recoverer, CORS
- **Graceful shutdown** + debounced or immediate persistence
- **Single binary**, YAML config, env-var overrides

## Quick start

```sh
make tidy
make dev
```

Server boots on `:3000` with `db.example.json` and `config.example.yaml`.

```sh
# list resources
curl localhost:3000/

# list a collection
curl 'localhost:3000/posts?_page=1&_limit=2&_sort=title&_order=asc'

# filter
curl 'localhost:3000/posts?published=true'

# full-text search
curl 'localhost:3000/posts?q=Go'

# get one
curl localhost:3000/posts/1

# create
curl -X POST localhost:3000/posts \
  -H 'Content-Type: application/json' \
  -d '{"title":"New","body":"yo","authorId":1}'

# update (replace)
curl -X PUT localhost:3000/posts/1 \
  -H 'Content-Type: application/json' \
  -d '{"title":"Renamed","body":"x","authorId":1,"published":true}'

# patch
curl -X PATCH localhost:3000/posts/1 \
  -H 'Content-Type: application/json' \
  -d '{"published":false}'

# delete
curl -X DELETE localhost:3000/posts/1
```

## JWT auth

Set `auth.enabled: true` and `auth.jwt_secret` in config (or `JSG_AUTH_ENABLED=1`
and `JSG_JWT_SECRET=...`). The example config ships with two users whose passwords
are the literal string `password` (bcrypt cost 10) — replace before any real use.

```sh
# login
curl -s -X POST localhost:3000/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"password"}'
# => {"token":"eyJ...","token_type":"Bearer","expires_at":"...","username":"admin","roles":["admin"]}

# call protected endpoint
curl -H "Authorization: Bearer $TOKEN" localhost:3000/auth/me
curl -X POST -H "Authorization: Bearer $TOKEN" localhost:3000/_admin/reset
```

To generate a new bcrypt hash:

```go
import "golang.org/x/crypto/bcrypt"
h, _ := bcrypt.GenerateFromPassword([]byte("yourpassword"), bcrypt.DefaultCost)
fmt.Println(string(h))
```

## Generating fake data (`gendb`)

`gendb` is an offline generator that turns a YAML schema into a `db.json`
the server can serve. Generation is **fully reproducible** with `-seed N`.

```sh
go run ./cmd/gendb -schema schema.example.yaml -o db.json -seed 42
make dev   # boots the server against the new db.json
```

Schema example:

```yaml
seed: 42
order: [users, posts, comments]   # optional; sorted alphabetically otherwise

resources:
  users:
    count: 8
    fields:
      name: "{{name}}"
      email: "{{email}}"
      role: "{{oneof:admin,user,guest}}"
      age: "{{int:18,80}}"
      verified: "{{bool}}"

  posts:
    count: 20
    fields:
      slug: "post-{{seq}}"            # mixed → string "post-1"
      title: "{{sentence}}"
      authorId: "{{ref:users.id}}"    # random valid foreign key
      published: "{{bool}}"

singletons:
  profile:
    name: "demo"
    uuid: "{{uuid}}"
```

Available tokens:

| Token | Type | Notes |
|---|---|---|
| `{{seq}}` | number | 1-based row index |
| `{{int:lo,hi}}` | number | inclusive range |
| `{{float:lo,hi}}` | number | `[lo, hi)` |
| `{{bool}}` | boolean | |
| `{{oneof:a,b,c}}` | string | random pick |
| `{{ref:res.field}}` | native | random value of another resource's field |
| `{{uuid}}` | string | UUID4 — seeded, reproducible |
| `{{name}}`, `{{firstName}}`, `{{lastName}}` | string | go-faker |
| `{{email}}`, `{{username}}` | string | go-faker |
| `{{word}}`, `{{sentence}}`, `{{paragraph}}` | string | go-faker |
| `{{url}}`, `{{domain}}`, `{{ipv4}}`, `{{ipv6}}`, `{{mac}}` | string | go-faker |
| `{{phone}}`, `{{date}}`, `{{timestamp}}` | string | go-faker |

A field whose value is *exactly* one token (e.g. `"{{int:1,5}}"`) is emitted
as the native JSON type. A string with embedded tokens (e.g. `"post-{{seq}}"`)
is always a string. Field iteration is sorted by name so seeded output is
byte-stable across runs and machines.

## Network-effect simulation (`netfx`)

Optional middleware mounted on REST routes only (not on `/healthz`, `/_admin/*`,
or `/auth/*`) for validating how the client-under-test reacts to slow,
flaky, or throttled networks.

Enable in config:

```yaml
netfx:
  enabled: true
  delay: "100ms:500ms"   # fixed ("250ms") or random range
  fail_rate: 0.05        # 5% of requests get an injected failure
  fail_status: 503       # status used for injected failures
  bandwidth_kbps: 50     # throttle body throughput; 0 = unlimited
  allow_headers: true    # per-request overrides via X-Mock-* headers
```

Per-request overrides (when `allow_headers: true`):

| Header | Effect |
|---|---|
| `X-Mock-Delay: 1s` or `100ms:2s` | Override delay just for this request |
| `X-Mock-Status: 418` | Force this status (handler not invoked) |
| `X-Mock-Fail: 1` | Force `fail_status` |
| `X-Mock-Bandwidth: 10` | Throttle body to 10 KB/s |

Injected responses carry `X-Mock-Injected: true` so the client (or its test
harness) can tell synthetic responses apart from real handler output.

```sh
# 2s delay
curl -H 'X-Mock-Delay: 2s' :3000/posts

# force 502
curl -i -H 'X-Mock-Status: 502' :3000/posts

# trickle the response at 5 KB/s
curl -H 'X-Mock-Bandwidth: 5' :3000/posts
```

## For AI coding agents

Predictable surface so an agent can plan and validate:

- `GET /`               → `{"resources": ["comments","posts","users",...]}`
- `GET /_admin/snapshot` → full current state as JSON
- `POST /_admin/reset`  → restore seed (call between scenarios)
- `X-Request-Id` echoed on every response (correlate with log lines)
- `X-Total-Count`, `X-Page`, `X-Limit` headers on list responses
- Errors are always `{"error":"...","status":N}`

A typical autonomous validation loop:

```sh
TOKEN=$(curl -s -X POST :3000/auth/login -d '{"username":"admin","password":"password"}' -H 'Content-Type: application/json' | jq -r .token)
curl -X POST -H "Authorization: Bearer $TOKEN" :3000/_admin/reset    # known state
node user-supplied.js                                                # run the JS under test
curl -s :3000/_admin/snapshot | jq .                                 # check effects
```

## Config

See `config.example.yaml`. All fields have sensible defaults; the file is optional.
Env overrides: `JSG_PORT`, `JSG_HOST`, `JSG_LOG_LEVEL`, `JSG_LOG_FILE`,
`JSG_AUTH_ENABLED`, `JSG_JWT_SECRET`, `JSG_DB`.

CLI flags:

- `-config <path>` — YAML config (optional)
- `-db <path>` — override `store.file`
- `-addr host:port` — override `server.host` and `server.port`

## Logs

Logs are JSON by default, rotated by lumberjack:

```json
{"time":"...","level":"INFO","msg":"http","id":"3f9...","method":"GET","path":"/posts","status":200,"bytes":312,"dur_ms":1}
```

Set `log.format: text` for human-readable output during development.

## Layout

```
cmd/server/         main, flags, graceful shutdown
internal/config/    YAML + env config + validation
internal/logger/    slog + lumberjack
internal/store/     JSON file store, debounced persist, snapshot/reset
internal/auth/      JWT (HS256) + bcrypt + middleware
internal/handlers/  REST + auth + admin HTTP handlers
internal/middleware/ request id, request log, recoverer
internal/server/    chi router wiring
```

## Dependencies

- `github.com/go-chi/chi/v5` — router
- `github.com/go-chi/cors` — CORS middleware
- `github.com/golang-jwt/jwt/v5` — JWT
- `gopkg.in/natefinch/lumberjack.v2` — log rotation (no transitive deps)
- `github.com/goccy/go-yaml` — config
- `golang.org/x/crypto` — bcrypt

Logging uses the standard library `log/slog`. No zap, no logrus.
