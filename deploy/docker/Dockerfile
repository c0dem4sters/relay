# syntax=docker/dockerfile:1

# Multi-stage build for the relay `api` and `worker` binaries. One Dockerfile
# produces both images, parameterized by the BIN build-arg (api | worker):
#
#   docker build -f deploy/docker/Dockerfile --build-arg BIN=api    -t relay-api    .
#   docker build -f deploy/docker/Dockerfile --build-arg BIN=worker -t relay-worker .
#
# The build context is the repository root.

# --- build stage -------------------------------------------------------------
FROM golang:1.26.4-bookworm AS build

# CGO_ENABLED=0  => a fully static binary that runs on distroless/static.
# GOTOOLCHAIN=local => build with THIS image's Go, never silently download another.
ENV CGO_ENABLED=0 \
    GOOS=linux \
    GOTOOLCHAIN=local

WORKDIR /src

# Download modules first so this layer stays cached until go.mod/go.sum change.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

# Then the source.
COPY . .

# Which cmd to build: api or worker.
ARG BIN=api
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags="-s -w" -o /out/relay ./cmd/${BIN}

# --- runtime stage -----------------------------------------------------------
# distroless/static: no shell, no package manager, tiny base; the :nonroot tag
# runs as uid/gid 65532. The final image is just the static binary + this base.
FROM gcr.io/distroless/static-debian12:nonroot AS runtime

COPY --from=build /out/relay /usr/local/bin/relay

USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/relay"]
