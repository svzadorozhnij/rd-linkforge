# Linkforge

A URL shortener with real-time click analytics, built incrementally as the course project for **Golang for developers**.

The design is specified in the project TDD; this repository implements the homework assignments so far on top of the course skeleton.

## Current state

Homework 2 implements `link.Service`, the `Shortener` backed by an in-memory store. It creates links with generated base62 codes or custom aliases, validates requests, checks expiration when resolving links, lists an owner's links with cursor pagination, and restricts deletion to the owner.

Homework 3 adds context cancellation, a configurable first link ID, validated environment configuration, JSON Lines persistence, CSV export, and the `linkctl` operator CLI with structured logging.

Homework 4 adds a concurrency-safe generic LRU, a byte-ordered trie, a bounded top-N heap, and a six-character code generator with an injected random reader. The generator combines 19 random bits with a wrapping 16-bit counter; it remains separate from the Service's sequential ID-derived codes. `link.WithCache` optionally enables lookup caching: successful store lookups populate the cache, hits still undergo expiry checks, and successful deletions invalidate cached entries. Shorten and List do not touch the cache.

Homework 6 adds the `linkforged` service binary with a line-based TCP resolver and graceful shutdown, the `linkctl resolve` client command, and a Docker image.

Homework 7 moves links and users into PostgreSQL and click events into MongoDB. `linkforged` now serves links from PostgreSQL, and with `link.WithCodeGenerator` the Service takes random codes from the generator while the database assigns IDs.

The final project adds live clicks over a WebSocket, statistics that survive a restart, Prometheus metrics and pprof on a separate admin listener, Swagger UI, request logs, rate limits, a sharded cache, `linkctl ping` and an import into a running service. [Demo](#demo) walks through all of it.

Run `make test` to test both modules with the race detector.

The skeleton interfaces and their no-op implementations remain in place. Types shared by several interfaces live in the package's `model.go`.

## Demo

Needs Docker, Go, `curl` and `jq`. Start the service: PostgreSQL and MongoDB first, and the app once both are healthy.

```bash
docker compose up -d --build --wait
curl -i localhost:8080/readyz                      # 200 {"status":"ready"}
```

**1. Register and log in.** The access token lasts 15 minutes; repeat the login when it expires.

```bash
export LF_CLI_EMAIL=ann@example.com LF_CLI_PASSWORD='correct horse'
ACCOUNT=$(jq -n '{email: env.LF_CLI_EMAIL, password: env.LF_CLI_PASSWORD}')
curl -s localhost:8080/api/v1/auth/register -d "$ACCOUNT"
TOKEN=$(curl -s localhost:8080/api/v1/auth/login -d "$ACCOUNT" | jq -r .access_token)
AUTH="Authorization: Bearer $TOKEN"
```

**2. Create links**, then the two errors. The same works in Swagger UI at <http://localhost:8080/api/docs> after *Authorize* with the token.

```bash
curl -s localhost:8080/api/v1/links -H "$AUTH" -d '{"target":"https://go.dev"}'                      # generated code
curl -s localhost:8080/api/v1/links -H "$AUTH" -d '{"target":"https://go.dev","alias":"hello1"}'     # own alias
curl -s localhost:8080/api/v1/links -H "$AUTH" -d '{"target":"https://go.dev","alias":"hello1"}'     # 409 alias_taken
curl -s localhost:8080/api/v1/links -H "$AUTH" -d '{"target":"http://127.0.0.1:6060"}'               # 400 validation_failed
curl -s localhost:8080/api/v1/links -H "$AUTH" -d "$(jq -n '{target: "https://go.dev", alias: "brief1", expires_at: (now + 5 | todate)}')"
```

**3. Open the live stream.** Print the token with `echo $TOKEN`, open the browser console on the Swagger UI page and leave it visible for the next step:

```js
const ws = new WebSocket('ws://localhost:8080/ws/live', ['linkforge', 'bearer.' + prompt('token')]);
ws.onmessage = (m) => console.log(m.data);
```

**4. Follow the links.** The clicks on `hello1` appear in the console at once.

```bash
curl -i localhost:8080/hello1                      # 302
curl -i localhost:8080/unknown                     # 404
sleep 5; curl -i localhost:8080/brief1             # 410, it has expired
```

**5. Statistics** by hour and by day, and the top links. A click is counted within about a second.

```bash
curl -s "localhost:8080/api/v1/links/hello1/stats?granularity=hour" -H "$AUTH"
curl -s "localhost:8080/api/v1/links/hello1/stats?granularity=day" -H "$AUTH"
curl -s localhost:8080/api/v1/stats/top -H "$AUTH"
```

**6. The CLI** imports a file into the service and talks to the TCP resolver.

```bash
printf 'https://example.com\nhttps://example.org\n' > targets.txt
go run ./cmd/linkctl import -in targets.txt -api http://localhost:8080
go run ./cmd/linkctl resolve hello1                # https://go.dev
go run ./cmd/linkctl ping                          # PONG
```

**7. Load, metrics and a profile.** The results are in [Load test](#load-test).

```bash
make load URL=http://localhost:8080/hello1
curl -s localhost:6060/metrics | grep ^linkforge
go tool pprof -top 'http://localhost:6060/debug/pprof/profile?seconds=10'
```

**8. Graceful shutdown.** The last click is written before the process ends.

```bash
curl -s -o /dev/null localhost:8080/hello1; docker compose stop app
docker compose logs app | tail -n 1                # "msg":"stopped"
docker compose ps -a app                           # Exited (0)
docker compose exec mongo mongosh --quiet linkforge --eval 'db.clicks.countDocuments({code: "hello1"})'
docker compose start app                           # the statistics are still there
```

**9. Tests and coverage.** They empty the tables, so they come last. [Databases](#databases) explains the variables.

```bash
export LF_TEST_PG_DSN=postgres://postgres:linkforge@localhost:5432/linkforge LF_TEST_MONGO_URI=mongodb://localhost:27017
make test
make cover
docker compose down -v                             # removes everything
```

## Concurrency

- **Counters** are owned by one goroutine started in `NewCounters`; the count map lives only inside it. `Add`, `Series` and `Top` send it work over a channel, queries get their result back on a reply channel, and every wait also gives up on `ctx.Done()` or `Close`.
- **The `Pipeline` mutex** (`sync.RWMutex`) protects the `closed` and `started` flags and the closing of the queue channel, so no one ever sends on a closed channel.
- **`Submit` takes only the read lock**: many redirects may submit at once, the non-blocking `select` keeps the hold short, and `Shutdown` cannot take the write lock to close the queue while any send is in progress.
- **Only `Shutdown` closes the queue**, under the write lock and exactly once; workers only read from it.
- **The cache is sharded**: even `Get` of an LRU writes, because it reorders the entries, so a single LRU makes every redirect wait for one mutex. `Sharded` spreads the codes over 16 LRUs with a lock each; in exchange the eviction order holds only within a shard.
- **Shutdown order**: set `closed` (from now on `Submit` returns `false`) → close the queue → workers drain it, flush their last batches and exit → a watcher goroutine closes `done` after `WaitGroup.Wait` → `Shutdown` returns. If its `ctx` ends first, it cancels the workers' context so a stuck `Append` returns, and reports `ctx.Err()`.

## Operator CLI

Build the CLI and import a text file, then export the database as CSV:

```bash
go build -o ./bin/linkctl ./cmd/linkctl

cat > targets.txt <<'EOF'
# One target per line; blank lines and comments are ignored.
https://example.com
https://go.dev
EOF

./bin/linkctl import -in targets.txt -db links.jsonl
# imported: 2
# skipped: 0

./bin/linkctl export -db links.jsonl -out links.csv
./bin/linkctl export -db links.jsonl  # CSV to stdout
./bin/linkctl version
```

With `-api` instead of `-db`, the import creates the links in a running service. They belong to a registered account, which comes from the environment so that the password stays out of the shell history and the process list:

```bash
read -rs LF_CLI_PASSWORD && export LF_CLI_PASSWORD
LF_CLI_EMAIL=ann@example.com ./bin/linkctl import -in targets.txt -api http://localhost:8080
./bin/linkctl ping               # PONG and the time it took; checks the TCP resolver
```

This import is not atomic: if the service fails midway, the links created so far stay. When the service answers that the rate limit is reached, the import waits and goes on.

With `-db`, the database is a local JSON Lines file; import and export do not connect to PostgreSQL or MongoDB. A missing import database starts empty. Existing links are preserved, and each subsequent import starts at the largest existing ID plus one. Imported links belong to `cli`. Invalid targets are skipped while valid targets are saved. An interrupted import leaves the database file untouched. Export requires an existing database.

Results go to stdout; logs, diagnostics, and usage messages go to stderr. Exit codes are `0` for success, `1` for a runtime failure or an import with skipped targets, and `2` for invalid usage, including an invalid `LF_LOG_LEVEL`.

Set `LF_LOG_LEVEL=debug` to see a log entry for each imported target. The default `info` level includes import start and finish; skipped targets are logged at `warn`. Target URLs are omitted from logs because they may contain credentials or tokens.

## Environment configuration

Configuration uses only these environment variables. Surrounding whitespace is trimmed; unset, empty, or whitespace-only values use the default, or produce a missing-variable error for required values.

| Variable | Default | Validation |
|---|---|---|
| `LF_HTTP_ADDR` | `:8080` | `host:port`, port `1–65535` |
| `LF_ADMIN_ADDR` | `127.0.0.1:6060` | `host:port`, port `1–65535` |
| `LF_TCP_ADDR` | `:7070` | `host:port`, port `1–65535` |
| `LF_PG_DSN` | Required | Non-empty; no connection or format check |
| `LF_MONGO_URI` | Required | Non-empty; no connection or format check |
| `LF_JWT_SECRET` | Required | At least 32 bytes after trimming |
| `LF_CACHE_SIZE` | `100000` | Integer greater than zero |
| `LF_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, or `error`, case-insensitive |

Check configuration with development example values:

```bash
LF_PG_DSN='postgres://localhost/linkforge' \
LF_MONGO_URI='mongodb://localhost/linkforge' \
LF_JWT_SECRET='development-only-secret-at-least-32-bytes' \
./bin/linkctl config
# config ok
```

The `config` command reports all validation problems together. On success it logs the configuration with `pg_dsn`, `mongo_uri`, and `jwt_secret` replaced by `[redacted]`. Import, export, and version require only a valid log level; they do not require the database credentials or JWT secret.

## TCP resolver and Docker

`linkforged` takes no arguments: it connects to PostgreSQL (`LF_PG_DSN`) and MongoDB (`LF_MONGO_URI`), applies the schema, serves HTTP on `LF_HTTP_ADDR` and answers on `LF_TCP_ADDR` (default `:7070`) with one line per request:

| Request | Answer |
|---|---|
| `PING` | `PONG` |
| `RESOLVE <code>` | `OK <target>`, `ERR not_found` (unknown or expired), or `ERR internal` |
| `QUIT` | the server closes the connection |
| anything else | `ERR bad_request`; a line over 4096 bytes gets `ERR line_too_long` and the connection is closed |

```bash
docker compose up -d --build --wait
go run ./cmd/linkctl ping
go run ./cmd/linkctl resolve hello1 # a link created through the API, see Demo
```

`docker stop` sends `SIGTERM` straight to `linkforged`, because the `ENTRYPOINT` uses the exec form. The server stops accepting connections and closes idle ones at once. A command already in progress is finished and answered before its connection closes, all within a 15-second shutdown limit.

## HTTP API, live clicks and metrics

| Address | What it is |
|---|---|
| `http://localhost:8080/api/docs` | Swagger UI, embedded in the binary; the document itself is `/openapi.yaml` |
| `ws://localhost:8080/ws/live` | the clicks on your own links, live |
| `http://localhost:6060/metrics` | Prometheus metrics |
| `http://localhost:6060/debug/pprof/` | profiles: `go tool pprof 'http://localhost:6060/debug/pprof/profile?seconds=10'` |

`/ws/live` needs the same token as the API, in the `Authorization` header. A browser cannot set headers on a WebSocket, so it offers the token as a subprotocol, which keeps it out of URLs and logs:

```js
const ws = new WebSocket('ws://localhost:8080/ws/live', ['linkforge', 'bearer.' + token]);
ws.onmessage = (m) => console.log(m.data);
```

Every click is one JSON message. A client that falls more than 64 clicks behind loses clicks, so it can never slow a redirect down. The server closes the stream when the token expires (1008) and when it shuts down (1001). The live view covers the clicks of one process: with several instances each shows only its own.

At startup the counters are filled from the clicks in MongoDB (up to 90 days of them), so the statistics survive a restart.

The admin listener (`LF_ADMIN_ADDR`) has no authentication. It listens on `127.0.0.1` by default, and `compose.yaml` publishes it to the local machine only.

## Protection and logs

- **Rate limits**, per minute: 20 registrations and logins from one client address, 300 new links of one owner. Beyond them the answer is `429 rate_limited` with `Retry-After`. The counts live in the process. The address is that of the connection, because `X-Forwarded-For` can be forged; behind a proxy all clients would share one limit.
- **Internal targets** are refused: loopback, private and link-local addresses in any spelling that a browser understands, and names such as `localhost` and `*.internal`. Names are not looked up: the service never opens a target itself, and a name may change after the check.
- **Request logs** are JSON lines with `request_id`, method, path, status and duration. The client gets the same ID in `X-Request-ID`. Queries, headers and bodies are never logged.

## Load test

Goal: p99 of a redirect up to 5 ms at 5,000 requests per second on one node. Recorded on 2026-12-17 with Go 1.27.4, macOS/arm64, Apple M4 Pro (14 cores), [vegeta](https://github.com/tsenart/vegeta) at a constant rate for 30 seconds:

| Service runs | Requests | Success | p50 | p95 | p99 | max |
|---|---|---|---|---|---|---|
| as a local process, the slowest of 3 runs | 150,000 | 100 % | 0.06 ms | 0.12 ms | **0.26 ms** | 13.3 ms |
| in Docker Desktop | 150,000 | 100 % | 0.11 ms | 0.16 ms | **1.18 ms** | 11.7 ms |

No click was dropped. The test follows one link that is already in the cache, and the load generator shares the machine with the service and the databases, so it measures the redirect path and not the network or a cache miss.

```bash
make load URL=http://localhost:8080/hello1   # an existing link; RATE=5000 DURATION=30s by default
```

## Databases

PostgreSQL keeps links and users: they change rarely, and its unique indexes settle a race for the same code or email at the moment of insert. MongoDB keeps click events: there are far more of them, they arrive in batches, never change, and a TTL index drops them after 90 days without a cleanup job.

- `links` — `id bigserial`, unique `code`, index `(owner_id, id)` for an owner's list, one page at a time.
- `users` — `id uuid`, unique index on `lower(email)`, so `Ann@x.com` and `ann@x.com` are one account.
- `clicks` (MongoDB) — index `(code, ts)` for a link's clicks in a window, TTL index on `ts`.

```bash
docker compose up -d --wait postgres mongo
export LF_TEST_PG_DSN=postgres://postgres:linkforge@localhost:5432/linkforge
export LF_TEST_MONGO_URI=mongodb://localhost:27017
go test -race -cover -p 1 ./...     # -p 1: the packages share one database; skipped without the variables
docker compose up -d --build --wait # the whole service
```

## Layout

```
cmd/      linkforged/       service binary — HTTP, TCP and admin listeners
          linkctl           operator CLI   — import, export, resolve, ping, config, version

pkg/                        reusable libraries — a separate Go module
  shortid/  Codec           base62 codec contract                      M1
            Generator       code issuing contract                      M4
            CodeGenerator   19 random bits + 16-bit counter, base62     M4
  cache/    Cache[K,V]       bounded cache contract                     M4
            LRU[K,V]        map + doubly linked list                   M4
            Sharded[K,V]    16 LRUs, each with a lock of its own       M10
  trie/     Trie            byte-ordered alias autocomplete            M4
  topk/     TopK, Item      bounded heap, best counts first            M4

internal/                   application code
  link/     Store           link persistence, declared by its consumer M1 / M7
            Shortener       the domain service behind every transport  M2
            Cache           optional Resolve lookup cache contract     M4
  store/                    in-memory link persistence                 M1 / M2
  store/postgres/           LinkStore, UserStore, Migrate              M7
  store/mongodb/            ClickStore with a 90-day TTL index         M7
  base62/                   base62 encoding and decoding               M1 / M2
  click/    Ingester        non-blocking submission from the hot path  M5
            Store           append-only raw event persistence          M7
            Aggregator      time series and top-N queries              M5
            Publisher, Hub  fan-out to live WebSocket subscribers      M9
  auth/     Issuer          access token minting                       M9
            Verifier        token validation for middleware            M9
            UserStore       account persistence                        M7
  transport/Server          uniform listener lifecycle                 M6 / M8
  transport/tcp/            line-based TCP resolver, graceful shutdown M6
  transport/rest/           REST API, redirect, /ws/live, Swagger UI   M8 / M9
  transport/admin/          /metrics and pprof                         M10
  config/   Loader          environment-only configuration             M3
  linkio/                   target files, JSON Lines, CSV               M3
  observability/Metrics     counters and histograms                    M10

Dockerfile                  multi-stage build of linkforged, distroless M6
compose.yaml                PostgreSQL, MongoDB and the app            M7
```

The `pkg/` tree is a second module so that reusable libraries stay free of any dependency on application code; `go.work` ties the two together for local development.

## Complexity

Here `n` is the number of stored entries or words, `N` is the heap capacity, `w` is the input word length, `L` is the prefix length, and `W` is the longest stored word length, all measured in bytes. For prefix queries, `k` is the number of returned words, `v` is the number of subtree nodes actually visited, and `B` is the number of output bytes copied (`B <= kW`). Key hashing and comparisons are treated as constant-time; mutex contention and random-reader latency are excluded.

| Operation | Average time | Worst-case time |
|---|---|---|
| `LRU.Get` | O(1) | O(n), if map lookups degenerate |
| `LRU.Put` | O(1) amortized | O(n), due to map growth or degenerate lookups |
| `LRU.Delete` | O(1) | O(n), if map lookups degenerate |
| `LRU.Len` | O(1) | O(1) |
| `LRU.Keys` | O(n) | O(n) |
| `Trie.Insert`, `Contains`, `Delete` | O(w) | O(w) |
| `Trie.WithPrefix` | O(L + v + B) | O(L + nW + B) |
| `TopK.Add` | O(log N) | O(log N) |
| `TopK.Result` | O(n log n), with n <= N | O(n log n), with n <= N |
| `CodeGenerator.Next` | O(1) | O(1) |

`LRU.Get` uses a map to find the list element in average O(1) time. The doubly linked list then moves that element to the front by updating a fixed number of pointers, so this extra step is O(1). Together the map and list avoid scanning entries or shifting an array.

Trie nodes have at most 256 byte edges. Prefix traversal visits these edges in byte order and stops immediately after `k` matches when a positive limit is set; it never sorts the results. Its cost includes traversing the matching branches and copying whole output words, so prefix queries are not generally O(L + k). The heap reserves capacity for N items at construction so Add does not need to grow its backing slice; Result copies the retained items before sorting them.

## Benchmarks

Recorded on 2026-11-16 with Go 1.25.6, macOS/arm64, Apple M4 Pro. The trie contains 10,000 distinct aliases; each query requests the first 20 matches for `alias09`. Setup is outside the timed `b.Loop`, and both benchmarks call `b.ReportAllocs()`.

```text
$ make bench
cd pkg && go test -run '^$' -bench . -benchmem ./...
goos: darwin
goarch: arm64
pkg: github.com/skskuzan/rd-linkforge/pkg/cache
cpu: Apple M4 Pro
BenchmarkLRUGetHit-14    154417390         7.760 ns/op        0 B/op        0 allocs/op
PASS
ok      github.com/skskuzan/rd-linkforge/pkg/cache    1.398s
PASS
ok      github.com/skskuzan/rd-linkforge/pkg/shortid  0.229s
PASS
ok      github.com/skskuzan/rd-linkforge/pkg/topk     0.224s
goos: darwin
goarch: arm64
pkg: github.com/skskuzan/rd-linkforge/pkg/trie
cpu: Apple M4 Pro
BenchmarkWithPrefix-14     148870          8027 ns/op     1328 B/op       26 allocs/op
PASS
ok      github.com/skskuzan/rd-linkforge/pkg/trie     1.433s
```

`BenchmarkParallelGet` shows why the cache is sharded. With 14 goroutines reading at once (2026-12-17, Go 1.27.4, same machine), a lookup takes 144 ns in one LRU and 52 ns in `Sharded`.

A cache hit allocates no memory; the prefix query allocates the returned strings and result slice. These measurements describe this machine and workload, rather than a speed guarantee. Run `cd pkg && go test -cover ./...` to check the required 85% package coverage, and `make test` to include race detection in both modules.

## Design rules

These hold for every milestone.

1. **Interfaces are declared by the consumer.** `link.Store` lives in `internal/link` because the shortener is what needs it — not beside any implementation. Constructors return concrete types.
2. **The dependency arrow points inwards.** `internal/link` and `internal/click` may not import a transport or a storage package.
3. **Analytics never blocks a redirect.** `Ingester.Submit` drops events under saturation rather than applying backpressure.
4. **Every listener shares one lifecycle contract**, which is what makes a single coordinated graceful shutdown possible.

## Working on it

```bash
make            # vet, lint and test — the same gates CI runs
make build
make test
make cover
make bench
make tidy
```

Requires Go 1.25+. Linting uses [golangci-lint](https://golangci-lint.run) (`brew install golangci-lint`).

## Milestones

| # | Lessons | Scope |
|---|---|---|
| M0 | 1 | Toolchain, module layout, CI |
| M1 | 2–3 | base62 codec, `Link` model, in-memory store |
| M2 | 4–5 | Methods, interfaces, generics, error values |
| M3 | 6–7 | Files and `context`, CLI, `slog`, tests |
| M4 | 8–9 | LRU, trie, top-N heap, code generator, Service cache |
| M5 | 10–11 | Ingestion pipeline, worker pool, synchronisation |
| M6 | 12–13 | TCP resolver, graceful shutdown, Docker |
| M7 | 14 | PostgreSQL and MongoDB stores |
| M8 | 15–16 | `net/http` first, then a framework; REST and Swagger |
| M9 | 17–19 | Validation, JWT and middleware, WebSockets |
| M10 | 20–21 | Production hardening and project defence |
