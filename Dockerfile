# Built on the build host's platform and cross-compiled, so a multi-architecture build needs no emulation. The base is
# pinned by digest (#27; golang:1.27-alpine, go1.27.5 on Alpine 3.24, of 2026-12-08: GO-2026-7037/7038/7039/7049/7051/
# 7052, fixed in go1.27.5, tacplus#1169): a fixed Alpine package or Go patch arrives when the digest moves to a rebuilt
# image (`docker buildx imagetools inspect golang:1.27-alpine` prints it).
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:cf2fc05a29c7c40e7e14c6528ed5ca016d2b82daa1104c8004d9679589c7ed4d AS build
# This digest ships OpenSSL 3.5.9-r0; Alpine's 3.5.9-r1 fixes five CVEs (#29), and no rebuilt image has it yet. The
# security run scans the FROM image by name, so it lists them until the digest moves; this stage builds on the fix.
RUN apk upgrade --no-cache libssl3 libcrypto3
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY api api
COPY cmd cmd
COPY internal internal
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags=-s -o /deploymentproxy ./cmd/deploymentproxy

# The runtime base is pinned by digest too (#32; the nonroot tag's index of 2026-11-24, linux/amd64 and linux/arm64
# among its platforms): a rebuild ships the base the security run scanned. Nightly maintenance moves the digest.
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
# Set by the release (.github/workflows/release.yml).
ARG VERSION=dev
ARG REVISION=unknown
LABEL org.opencontainers.image.source="https://github.com/tacplus-dev/deploymentproxy" \
      org.opencontainers.image.version="$VERSION" \
      org.opencontainers.image.revision="$REVISION"
COPY --from=build /deploymentproxy /deploymentproxy
USER 65532:65532
ENTRYPOINT ["/deploymentproxy"]
