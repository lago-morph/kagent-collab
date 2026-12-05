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

# 2a. Go modules, downloaded once per go.mod/go.sum change.
FROM ${GO_IMAGE} AS modules
ENV GOTOOLCHAIN=local CGO_ENABLED=0 GOFLAGS=-buildvcs=false
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download

# 2b. The list of third-party packages the proxy imports. This stage reruns on
# every source change, but its output changes only when the imports do.
FROM modules AS deplist
COPY . .
RUN go list -e -deps -f '{{if not .Standard}}{{if not .Module.Main}}{{.ImportPath}}{{end}}{{end}}' ./cmd/collab-proxy > /deps.txt

# 2c. Proxy: compile those packages first, in a layer the classic builder keeps
# while /deps.txt is unchanged (no BuildKit cache mounts here), so a source
# change recompiles only our own packages (bead kc-ef8.22). Same flags as the
# final build, so its build cache hits. Then embed the UI and build a static
# binary.
FROM modules AS proxy
COPY --from=deplist /deps.txt /deps.txt
RUN xargs go build -trimpath < /deps.txt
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
