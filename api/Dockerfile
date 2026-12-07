FROM golang:1.23.12-alpine AS builder
WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-w -s" -o /api .

FROM docker:27.5.1-cli AS dockercli
FROM debian:bookworm-slim AS runtime
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates git curl tar && rm -rf /var/lib/apt/lists/*
ARG RAILPACK_VERSION=0.40.1
ARG TARGETARCH
# Pin the selected release; production builds should additionally pin image digests
# and verify the release checksum against your approved dependency manifest.
RUN set -eu; arch="${TARGETARCH}"; if [ "$arch" = "amd64" ]; then arch=x86_64; elif [ "$arch" != "arm64" ]; then exit 1; fi; \
    curl --fail --location --retry 3 "https://github.com/railwayapp/railpack/releases/download/v${RAILPACK_VERSION}/railpack-v${RAILPACK_VERSION}-${arch}-unknown-linux-musl.tar.gz" -o /tmp/railpack.tar.gz; \
    tar -xzf /tmp/railpack.tar.gz -C /usr/local/bin; rm /tmp/railpack.tar.gz; railpack --version
COPY --from=dockercli /usr/local/bin/docker /usr/local/bin/docker
COPY --from=builder /api /usr/local/bin/uptech
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/uptech"]
