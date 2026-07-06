# syntax=docker/dockerfile:1

# Tiny static webhook sink for the local smoke test. Standard-library only, so
# there is no go.sum and no module download. Build context is deploy/receiver.

# --- build stage -------------------------------------------------------------
FROM golang:1.26.4-bookworm AS build

ENV CGO_ENABLED=0 \
    GOOS=linux \
    GOTOOLCHAIN=local

WORKDIR /src
COPY go.mod ./
COPY main.go ./
RUN --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags="-s -w" -o /out/receiver .

# --- runtime stage -----------------------------------------------------------
FROM gcr.io/distroless/static-debian12:nonroot AS runtime

COPY --from=build /out/receiver /usr/local/bin/receiver

USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/receiver"]
