# Corral web UI image — runs `corral web` in-cluster.
# corral, kubectl and virtctl are cross-compiled/downloaded into build/<arch>/
# first (see CI); corral-auth is built here from source.
# BuildKit supplies BUILDPLATFORM, and TARGETARCH for each requested target
# platform.

# corral-auth, the optional OIDC gateway (ADR-0006). Cross-compiled on the
# build platform, so an arm64 image needs no emulated Go toolchain. The Go
# version must not be older than go.mod's (cmd/deployment_modes_test.go).
FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27.5-alpine AS gateway
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY pkg ./pkg
COPY cmd/corral-auth ./cmd/corral-auth
RUN CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/corral-auth ./cmd/corral-auth

FROM docker.io/library/alpine:3.25
ARG TARGETARCH

# qemu-img powers compressed qcow2 disk exports (the default raw.gz export
# works without it). One RUN step — runs in the target arch, hence the
# --arch/binfmt note above for local cross-builds.
RUN apk add --no-cache qemu-img

COPY --chmod=755 build/${TARGETARCH}/corral   /usr/local/bin/corral
COPY --chmod=755 build/${TARGETARCH}/kubectl  /usr/local/bin/kubectl
COPY --chmod=755 build/${TARGETARCH}/virtctl  /usr/local/bin/virtctl
# Not run by default: deploy/corral-auth.yaml overrides the command.
COPY --from=gateway --chmod=755 /out/corral-auth /usr/local/bin/corral-auth

ENV HOME=/tmp
EXPOSE 8006
ENTRYPOINT ["/usr/local/bin/corral", "web", "--addr", "0.0.0.0:8006"]
