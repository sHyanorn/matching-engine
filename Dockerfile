# syntax=docker/dockerfile:1
# Needs BuildKit (the default builder), for the mounts below and for
# WORKDIR to create /data owned by the image's nonroot user.

FROM --platform=$BUILDPLATFORM golang:1.27.5@sha256:69a66737734b5ce5a8fd0d5f4a6f2cfa052d4c5771d9617947b0603680551deb AS build
ARG TARGETOS TARGETARCH
# What engine -version prints: the tag in a release. The build sees no git
# history to take it from.
ARG VERSION=
WORKDIR /src
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=bind,target=. \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /out/ ./cmd/engine ./cmd/loadgen
# The licence and notice files of the code in the binaries, which the image
# hands on with them (D062).
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=bind,target=. \
    GOOS=$TARGETOS GOARCH=$TARGETARCH bash scripts/licenses.sh /licenses

FROM gcr.io/distroless/static-debian13:nonroot@sha256:25ac8f0c3b2334a9eb05452266bd4697864a8c8ef0ef71e5e6480d7f92868329
COPY --from=build /out/engine /out/loadgen /usr/local/bin/
COPY --from=build /licenses /usr/share/licenses/matching-engine/
# All made here are owned by the nonroot user, and so are the named volumes
# mounted on them: the keys, the backups and the command logs.
WORKDIR /keys
WORKDIR /backup
WORKDIR /data
EXPOSE 8080
# The image has no shell, so the check is a program and its arguments. An
# engine answers once it has replayed its logs; the first answer ends the
# start period.
HEALTHCHECK --interval=10s --timeout=3s --start-period=5m --start-interval=1s \
    CMD ["/usr/local/bin/engine", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/engine", "-data=/data"]
