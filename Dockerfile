# syntax=docker/dockerfile:1.7

# Build on the native platform and cross-compile, which is much faster than emulating the
# target architecture under QEMU for multi-arch builds.
FROM --platform=$BUILDPLATFORM golang:1.26 AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY api/ api/
COPY cmd/ cmd/
COPY internal/ internal/
COPY web/ web/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/clusterview ./cmd

# distroless/static: no shell or package manager, runs as UID 65532.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/clusterview /clusterview
USER 65532:65532
EXPOSE 8080 8081 8082
ENTRYPOINT ["/clusterview"]
