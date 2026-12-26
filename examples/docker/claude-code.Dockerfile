# syntax=docker/dockerfile:1
# Example: the goworker image with the Claude Code CLI, for the claude adapter.
# Build the base image first, then this one, from the repository root:
#   docker build -t goworker:local .
#   docker build -f examples/docker/claude-code.Dockerfile -t goworker:claude .
# Sign in inside the container, on a volume; never copy a sign-in into the
# image. See docs/DOCKER.md#agents.

ARG BASE=goworker:local
ARG NODE_VERSION=22

FROM node:${NODE_VERSION}-bookworm-slim AS node

FROM ${BASE}
USER root
# Claude Code runs on Node.js. Its Linux command sandbox, which edit_and_run
# steps require, needs bubblewrap and socat, and also what a default container
# does not grant: see "Commands inside a container" in docs/DOCKER.md. The .claude directory belongs to goworker,
# so a new volume mounted there does too.
COPY --from=node /usr/local/bin/node /usr/local/bin/node
COPY --from=node /usr/local/lib/node_modules /usr/local/lib/node_modules
RUN ln -s ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm \
    && apt-get update \
    && apt-get install -y --no-install-recommends bubblewrap socat \
    && rm -rf /var/lib/apt/lists/* \
    && npm install -g @anthropic-ai/claude-code \
    && npm cache clean --force \
    && install -d -m 0700 -o goworker -g goworker /home/goworker/.claude
USER goworker
