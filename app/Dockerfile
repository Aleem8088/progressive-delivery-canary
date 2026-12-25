# syntax=docker/dockerfile:1

# Build stage: static binaries, no cgo, reproducible paths.
FROM golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/server ./cmd/server && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w" \
      -o /out/loadgen ./cmd/loadgen

# Runtime stage: distroless static, no shell or package manager, runs as
# the built-in nonroot user (65532).
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

LABEL org.opencontainers.image.source="https://github.com/Aleem8088/progressive-delivery-canary" \
      org.opencontainers.image.description="Demo service and load generator for Argo Rollouts canary analysis" \
      org.opencontainers.image.licenses="MIT"

COPY --from=build /out/server /server
COPY --from=build /out/loadgen /loadgen

USER 65532:65532
EXPOSE 8080

# Kubernetes ignores HEALTHCHECK (it uses the probes in the chart); this is
# for `docker run` users.
HEALTHCHECK --interval=10s --timeout=3s --start-period=5s --retries=3 \
  CMD ["/server", "-healthcheck"]

ENTRYPOINT ["/server"]
