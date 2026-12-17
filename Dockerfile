# syntax=docker/dockerfile:1

# Build stage: the Go toolchain compiles a static binary.
FROM golang:1.25-alpine AS build
WORKDIR /src

# The root module needs go.work and the pkg/ module next to it.
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/linkforged ./cmd/linkforged

# Final stage: no Go toolchain, no shell, only the binary.
FROM gcr.io/distroless/static:nonroot
COPY --from=build /out/linkforged /linkforged
# The nonroot image already runs as an unprivileged user; say it explicitly.
USER nonroot:nonroot
EXPOSE 6060 7070 8080
# Exec form: docker stop sends SIGTERM to linkforged itself, not to a shell,
# so the graceful shutdown runs.
ENTRYPOINT ["/linkforged"]
