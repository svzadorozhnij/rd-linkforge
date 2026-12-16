# Linkforge

A URL shortener with real-time click analytics, built incrementally as the course project for **Golang for developers**.

The design is specified in the project TDD; this repository implements the homework assignments so far on top of the course skeleton.

## Current state

Homework 2 implements `link.Service`, the `Shortener` backed by an in-memory store. It creates links with generated base62 codes or custom aliases, validates requests, checks expiration when resolving links, lists an owner's links with cursor pagination, and restricts deletion to the owner.

Homework 3 adds context cancellation, a configurable first link ID, validated environment configuration, JSON Lines persistence, CSV export, and the `linkctl` operator CLI with structured logging.

Homework 4 adds a concurrency-safe generic LRU, a byte-ordered trie, a bounded top-N heap, and a six-character code generator with an injected random reader. The generator combines 19 random bits with a wrapping 16-bit counter; it remains separate from the Service's sequential ID-derived codes. `link.WithCache` optionally enables lookup caching: successful store lookups populate the cache, hits still undergo expiry checks, and successful deletions invalidate cached entries. Shorten and List do not touch the cache. Later course milestones retain their skeleton implementations.

Homework 6 adds the `linkforged` service binary with a line-based TCP resolver and graceful shutdown, the `linkctl resolve` client command, and a Docker image.

Homework 7 moves links and users into PostgreSQL and click events into MongoDB. `linkforged` now serves links from PostgreSQL, and with `link.WithCodeGenerator` the Service takes random codes from the generator while the database assigns IDs.

Run `make test` to test both modules with the race detector.

The skeleton interfaces and their no-op implementations remain in place. Types shared by several interfaces live in the package's `model.go`.

## Concurrency

- **Counters** are owned by one goroutine started in `NewCounters`; the count map lives only inside it. `Add`, `Series` and `Top` send it work over a channel, queries get their result back on a reply channel, and every wait also gives up on `ctx.Done()` or `Close`.
- **The `Pipeline` mutex** (`sync.RWMutex`) protects the `closed` and `started` flags and the closing of the queue channel, so no one ever sends on a closed channel.
- **`Submit` takes only the read lock**: many redirects may submit at once, the non-blocking `select` keeps the hold short, and `Shutdown` cannot take the write lock to close the queue while any send is in progress.
- **Only `Shutdown` closes the queue**, under the write lock and exactly once; workers only read from it.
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

The database is a local JSON Lines file; import and export do not connect to PostgreSQL or MongoDB. A missing import database starts empty. Existing links are preserved, and each subsequent import starts at the largest existing ID plus one. Imported links belong to `cli`. Invalid targets are skipped while valid targets are saved. An interrupted import leaves the database file untouched. Export requires an existing database.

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

`linkforged` takes no arguments: it connects to PostgreSQL (`LF_PG_DSN`), applies the schema and answers on `LF_TCP_ADDR` (default `:7070`) with one line per request:

| Request | Answer |
|---|---|
| `PING` | `PONG` |
| `RESOLVE <code>` | `OK <target>`, `ERR not_found` (unknown or expired), or `ERR internal` |
| `QUIT` | the server closes the connection |
| anything else | `ERR bad_request`; a line over 4096 bytes gets `ERR line_too_long` and the connection is closed |

```bash
docker compose up -d --build --wait
docker compose exec postgres psql -U postgres -d linkforge \
  -c "insert into links (code, target_url, owner_id) values ('hello1', 'https://go.dev', 'u1')"
go run ./cmd/linkctl resolve hello1
```

`docker stop` sends `SIGTERM` straight to `linkforged`, because the `ENTRYPOINT` uses the exec form. The server stops accepting connections and closes idle ones at once. A command already in progress is finished and answered before its connection closes, all within a 15-second shutdown limit.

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
cmd/      linkforged/       service binary — PostgreSQL links, serves the TCP resolver
          linkctl           operator CLI   — import, export, resolve, config, version

pkg/                        reusable libraries — a separate Go module
  shortid/  Codec           base62 codec contract                      M1
            Generator       code issuing contract                      M4
            CodeGenerator   19 random bits + 16-bit counter, base62     M4
  cache/    Cache[K,V]       bounded cache contract                     M4
            LRU[K,V]        map + doubly linked list                   M4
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
            Publisher       fan-out to live WebSocket subscribers      M9
  auth/     Issuer          access token minting                       M9
            Verifier        token validation for middleware            M9
            UserStore       account persistence                        M7
  transport/Server          uniform listener lifecycle                 M6 / M8
  transport/tcp/            line-based TCP resolver, graceful shutdown M6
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
