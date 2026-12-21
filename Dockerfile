# Go image index checked on 19 December 2026 (go1.27.5, GO-2026-7037/7038); runtime pin checked on 9 October.
# Both pinned digests are OCI image indexes that include linux/amd64 and linux/arm64
# (the Go index's manifest list was read from the registry on 19 December 2026,
# the runtime's on 24 November 2026). The build stage runs on the build host's own
# architecture and cross-compiles: the binary is static pure Go, so arm64 images do
# not need to compile under emulation.
FROM --platform=$BUILDPLATFORM golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
COPY go.mod go.sum ./
# Optional enterprise/proxy CA bundle is mounted only for the download step.
# Neither the bundle nor proxy credentials are copied into the runtime image.
RUN --mount=type=secret,id=ca-certificates \
    set -e; \
    if [ -f /run/secrets/ca-certificates ]; then export SSL_CERT_FILE=/run/secrets/ca-certificates; fi; \
    go mod download && go mod verify
COPY . .
ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH
RUN GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/sep47idx ./cmd/sep47idx \
    && mkdir -p /out/data && chown 65532:65532 /out/data
RUN set -eu; mkdir -p /out/licenses; cp LICENSE /out/licenses/PROJECT-LICENSE; \
    cp "$(go env GOROOT)/LICENSE" /out/licenses/Go-LICENSE; \
    GOOS=${TARGETOS} GOARCH=${TARGETARCH} go list -deps -f '{{if .Module}}{{.Module.Path}} {{.Module.Version}} {{.Module.Dir}}{{end}}' ./cmd/sep47idx | sort -u | \
    while read -r module version directory; do \
      if [ -n "$directory" ]; then \
        target="/out/licenses/$module@$version"; mkdir -p "$target"; \
        find "$directory" -maxdepth 1 -type f \( -iname 'license*' -o -iname 'copying*' -o -iname 'notice*' \) -exec cp -t "$target" {} +; \
      fi; \
    done

FROM gcr.io/distroless/static-debian13:nonroot@sha256:e2e927ec666bae08560abb3c55d0659eceabb657f56b6782ab500a9fc7f555e3
WORKDIR /app
COPY --from=build /out/sep47idx /app/sep47idx
COPY --from=build --chown=65532:65532 /out/data /app/data
COPY --from=build /out/licenses /app/licenses
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/app/sep47idx"]
CMD ["serve", "--network", "testnet", "--addr", ":8080"]
