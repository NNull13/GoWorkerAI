# syntax=docker/dockerfile:1
# Runs the goworker daemon on Linux. See docs/DOCKER.md for the volumes, the
# agent CLIs, and what the sandboxes need inside a container.

ARG GO_VERSION=1.27.5
ARG DEBIAN_RELEASE=trixie

FROM golang:${GO_VERSION}-${DEBIAN_RELEASE} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY client ./client
COPY cmd ./cmd
COPY examples ./examples
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -buildvcs=false -o /out/goworker ./cmd/goworker

FROM debian:${DEBIAN_RELEASE}-slim
# git manages task worktrees; tini reaps agent processes and forwards signals.
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates git tini \
    && rm -rf /var/lib/apt/lists/*
RUN useradd --create-home --uid 10001 --shell /usr/sbin/nologin goworker \
    && install -d -m 0700 -o goworker -g goworker /home/goworker/state
COPY --from=build /out/goworker /usr/local/bin/goworker
COPY LICENCE THIRD_PARTY_NOTICES.md /usr/share/doc/goworker/
USER goworker
WORKDIR /home/goworker
ENV GOWORKER_STATE_DIR=/home/goworker/state
VOLUME ["/home/goworker/state"]
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/goworker"]
CMD ["serve"]
