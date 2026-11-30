# The collab proxy image, kagent-collab:<git-sha>. Build it with `make proxy-image`,
# which passes the pinned images from hack/tool.sh. Plain `docker build`: no buildx,
# no BuildKit-only syntax, no Go or Node on the host.
ARG NODE_IMAGE
ARG GO_IMAGE
ARG RUNTIME_IMAGE

# 1. UI: build the visualizer into /src/ui/dist.
FROM ${NODE_IMAGE} AS ui
ENV COREPACK_ENABLE_DOWNLOAD_PROMPT=0
WORKDIR /src/ui
COPY ui/package.json ui/yarn.lock ui/.yarnrc.yml ./
RUN corepack yarn install --immutable
COPY ui/ ./
RUN corepack yarn build

# 2. Proxy: embed the UI and build a static binary.
FROM ${GO_IMAGE} AS proxy
ENV GOTOOLCHAIN=local CGO_ENABLED=0 GOFLAGS=-buildvcs=false
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
COPY --from=ui /src/ui/dist/ internal/admin/uidist/
# The git sha of the build, reported as service.version (make proxy-image passes
# it). Declared here, so a new sha doesn't invalidate the module download layer.
ARG VERSION=dev
RUN go build -trimpath -ldflags="-s -w -X kagent-collab/proxy/internal/telemetry.Version=${VERSION}" -o /out/collab-proxy ./cmd/collab-proxy

# 3. Runtime: distroless, non-root.
FROM ${RUNTIME_IMAGE}
COPY --from=proxy /out/collab-proxy /collab-proxy
EXPOSE 8090
# Numeric (distroless nonroot), so the kubelet can verify runAsNonRoot.
USER 65532:65532
ENTRYPOINT ["/collab-proxy"]
