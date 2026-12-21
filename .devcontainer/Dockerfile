# Contributor environment. Versions match the CI pins in .github/workflows/ci.yml
# (GO_VERSION, GOLANGCI_LINT_VERSION, CHECK_JSONSCHEMA_VERSION) and docs/requirements.txt;
# the devcontainer job in ci.yml fails if they drift. The Go image is the same
# pinned index digest as the root Dockerfile.
FROM golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e

ARG GOLANGCI_LINT_VERSION=v2.14.0

ENV GOTOOLCHAIN=local \
    CGO_ENABLED=0 \
    GOBIN=/usr/local/bin

# make for the targets, python3 for the docs and rules-check, git for version stamping.
RUN apt-get update \
    && apt-get install -y --no-install-recommends make git python3 python3-pip python3-venv \
    && rm -rf /var/lib/apt/lists/*

# The mounted checkout belongs to the host user; let git (and go build) read it.
RUN git config --system --add safe.directory /workspaces/soroindex

# Built from source with the pinned Go, as CI does (install-mode: goinstall).
RUN go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@${GOLANGCI_LINT_VERSION}

# The docs toolchain, pinned by docs/requirements.txt, in its own virtualenv.
COPY docs/requirements.txt /tmp/docs-requirements.txt
RUN python3 -m venv /opt/docs-venv \
    && /opt/docs-venv/bin/pip install --no-cache-dir -r /tmp/docs-requirements.txt \
    && rm /tmp/docs-requirements.txt
ENV PATH=/opt/docs-venv/bin:${PATH}
