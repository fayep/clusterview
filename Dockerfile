# syntax=docker/dockerfile:1.7

# The build stage runs on the build platform and cross-compiles for TARGETOS/TARGETARCH. No
# stage may RUN a target-architecture binary: multi-arch builds have no emulation.
FROM --platform=$BUILDPLATFORM golang:1.26 AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_DATE=unknown
WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

# Third-party license texts are copied to /licenses. go-licenses runs for the build platform,
# which assumes the dependency set doesn't differ between linux architectures.
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go install github.com/google/go-licenses/v2@v2.0.1

COPY LICENSE ./
COPY api/ api/
COPY cmd/ cmd/
COPY internal/ internal/
COPY web/ web/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -o /out/clusterview \
      -ldflags="-s -w \
        -X github.com/example/clusterview/internal/version.Version=${VERSION} \
        -X github.com/example/clusterview/internal/version.Commit=${COMMIT} \
        -X github.com/example/clusterview/internal/version.BuildDate=${BUILD_DATE}" \
      ./cmd
RUN --mount=type=cache,target=/go/pkg/mod \
    go-licenses save ./cmd --save_path=/out/licenses/third_party --ignore github.com/example/clusterview 2>/dev/null \
    && cp LICENSE /out/licenses/LICENSE

# distroless/static: no shell or package manager, runs as UID 65532.
FROM gcr.io/distroless/static-debian12:nonroot
ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_DATE=unknown
LABEL org.opencontainers.image.title="clusterview" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}" \
      org.opencontainers.image.created="${BUILD_DATE}" \
      org.opencontainers.image.licenses="MIT"
COPY --from=build /out/clusterview /clusterview
COPY --from=build /out/licenses /licenses
USER 65532:65532
EXPOSE 8080 8081 8082
ENTRYPOINT ["/clusterview"]
