# Toolchain image for scripts/build-fixtures.sh (#322).
#
# The golden Wasm in testdata/wasm are only meaningful if anyone can rebuild
# them byte for byte. Every input that can change those bytes is fixed here:
#
#   - the base image, pinned by its multi-arch index digest, which brings
#     Rust 1.98.1 (the channel in rust-toolchain.toml);
#   - the wasm32v1-none target, installed by rustup from 1.98.1's own
#     manifest, which rustup verifies by checksum;
#   - stellar-cli 28.0.0, whose version `stellar contract build` writes into
#     every Wasm's meta (`cliver`), downloaded and checked against the SHA-256
#     GitHub publishes for the release asset;
#   - Go 1.27.5 (go.mod's toolchain) for scripts/fixturetool, checked against
#     the SHA-256 on go.dev/dl.
#
# curl comes from Debian's archive unpinned: it only fetches the two files
# above, and their checksums are verified before either is unpacked. So do
# libdbus-1-3 and libudev1, shared libraries the stellar binary loads at
# start-up; they are not linked into anything it builds.
#
# Build it through scripts/build-fixtures.sh, which also runs the build in it;
# see testdata/contracts/README.md. It needs no build context.
FROM rust:1.98.1-slim-bookworm@sha256:ff521445a372125ed4f76e1453a1f8098f2d05332d1601d30db1c1f62757e730

ENV STELLAR_CLI_VERSION=28.0.0 \
    GO_VERSION=1.27.5

RUN apt-get update \
 && apt-get install -y --no-install-recommends curl libdbus-1-3 libudev1 \
 && rm -rf /var/lib/apt/lists/*

RUN rustup target add --toolchain 1.98.1 wasm32v1-none

RUN set -eu; \
    case "$(dpkg --print-architecture)" in \
      amd64) cli_arch=x86_64; go_arch=amd64; \
             cli_sha256=207544486734fccb4df1afc4a7745478f9f1e21688b2f9506f0ef36f60ce3fdc; \
             go_sha256=174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91 ;; \
      arm64) cli_arch=aarch64; go_arch=arm64; \
             cli_sha256=8d8e5ea9bb441a19e99a7a7a4809df3f758c9654265c76953436fb7e9288b9ff; \
             go_sha256=6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb ;; \
      *) echo "unsupported architecture $(dpkg --print-architecture)" >&2; exit 1 ;; \
    esac; \
    curl -fsSLo /tmp/stellar.tar.gz \
      "https://github.com/stellar/stellar-cli/releases/download/v${STELLAR_CLI_VERSION}/stellar-cli-${STELLAR_CLI_VERSION}-${cli_arch}-unknown-linux-gnu.tar.gz"; \
    echo "${cli_sha256}  /tmp/stellar.tar.gz" | sha256sum -c -; \
    tar -xzf /tmp/stellar.tar.gz -C /usr/local/bin; \
    curl -fsSLo /tmp/go.tar.gz "https://go.dev/dl/go${GO_VERSION}.linux-${go_arch}.tar.gz"; \
    echo "${go_sha256}  /tmp/go.tar.gz" | sha256sum -c -; \
    tar -xzf /tmp/go.tar.gz -C /usr/local; \
    rm /tmp/stellar.tar.gz /tmp/go.tar.gz; \
    stellar --version; \
    /usr/local/go/bin/go version

# The build runs as the caller's uid so the files it writes into the mounted
# checkout belong to them; give that user writable homes for cargo and Go.
ENV PATH=/usr/local/go/bin:$PATH \
    HOME=/tmp/home \
    CARGO_HOME=/tmp/cargo \
    GOTOOLCHAIN=local \
    GOFLAGS=-buildvcs=false \
    SOROINDEX_FIXTURE_BUILD=in-container

RUN mkdir -m 1777 /tmp/home /tmp/cargo
