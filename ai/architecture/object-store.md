# Object store and claim check

Objects behind the `ObjectStore` CRD, moved by **claim check**: the proxy decides, then hands the session a short-lived presigned URL, and the session downloads the bytes itself straight from RustFS (`object_fetch`, a presigned GET), or posts them to a short-lived claim URL on the proxy, which writes them to RustFS (`object_upload`). Object bytes never pass through the model. Phase 5 (objects) adds it with open policy; phase 6 (enforcement for object stores) enforces `spec.access`. Names follow [../glossary.md](../glossary.md).

Related files: `crds.md` (the `ObjectStore` type), `policy.md`, `identity.md`, `mcp-layer.md` (tool registration, error object), `agents-and-harness.md` (who fetches what), `observability.md` and `ui.md` (loaded-object boxes), `deployment-spec.md` (install steps).

## Platform facts (verified)

| Fact | Source |
| --- | --- |
| Substrate's chart deploys RustFS as Deployment + Service `rustfs` in the release namespace (`ate-system`), S3 API on port 9000, console on 9001, one 1 GiB PVC. | `substrate/charts/substrate/templates/rustfs.yaml`; `values.yaml` `rustfs.storageSize: 1Gi` |
| Default credentials are `rustfsadmin` / `rustfsadmin`; the chart's own bucket is `ate-snapshots` (Substrate snapshots, shared with kagent's Harness `snapshotLocation: s3://ate-snapshots/kagent/`). | `substrate/charts/substrate/values.yaml` `rustfs.*`; `kagent/helm/kagent/values.yaml` `harnesses.snapshotLocation` |
| `kagent install` writes the credentials into Secret `ate-system/kagent-rustfs-credentials` with keys `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, and points Atelet at `http://rustfs.ate-system.svc:9000`, region `us-east-1`, path-style. | `kagent/go/core/pkg/install/substrate_init.go` `prepareRustFSCredentials`; `substrate_values.go` `resolveAteletValues` |
| RustFS has a **NetworkPolicy** that admits ingress on the API port only from pods labelled `app` in (`ate-api-server`, `atelet`) and from the bucket-init Job. The egress gateway, the proxy and any seed Job are not admitted. | `rustfs.yaml`, last document |
| All actor TCP leaves through the Substrate egress gateway (`atenet-egress`, an agentgateway). DNS resolves only hostnames in the actor's egress policy. Cleartext HTTP is proxied per request; a request denied by policy gets 403. Credential injection only happens when a destination has `authentication` and the request carries the header. | `substrate/docs/guides/network-egress.md`; `substrate/charts/substrate/templates/atenet-egress.yaml` (internal HTTP listener with `substrateEgress`) |
| Measured in phase 0: inside the sandbox, **short Service names don't resolve** (`bad address rustfs.ate-system.svc`), so every host a session uses is the FQDN `<svc>.<ns>.svc.cluster.local`. And the egress gateway **strips the port from the `Host` header** when it forwards (`rustfs.ate-system.svc.cluster.local`, not `…:9000`). SigV4 signs the host with its port, so a URL presigned for `:9000` gets 403 through egress, while the same URL works from a plain pod. Hence our own Service `collab-rustfs` on port 80 (below). | phase-0 spike ([../spikes/README.md](../spikes/README.md)) |
| `EgressPolicy` grants extra origins (`http://host:port` allowed), referenced from `Agent.spec.egressPolicyRefs`. | `kagent/go/api/v1alpha3/egresspolicy_types.go`, `agent_types.go` |
| The kagent harness image `golang-adk` is `alpine:3.24` plus `bash ca-certificates git`, user 65532. Measured in phase 0: BusyBox 1.37.0 `wget`, `tar`, `gzip`, `base64` and `sha256sum` are present; curl, python and node are not. Workspace is `/data/workspace` on the durable `/data` volume. | `kagent/go/Dockerfile`; phase-0 image check ([../spikes/README.md](../spikes/README.md)) |
| Commands run through the kagent harness's `bash` tool (`bash -c`), with a **60 s default timeout** per call (up to 600 s if the call passes `timeout_seconds`) and output capped at 64 KiB. | `go/adk/pkg/tools/builtin.go`, `command.go:97-104` |
| `/data` survives the quiesce after every turn, and is uploaded to and restored from snapshot storage on each suspend and resume. `/tmp` does not survive. | `ai/reviews/substrate.md` finding 4 (verified there) |

## Bucket and key layout

- Our own bucket **`kagent-collab`** on the bundled RustFS. We never touch `ate-snapshots`.
- One RustFS object per `ObjectStore` object, always a gzipped tar:

  `s3://kagent-collab/objectstores/<namespace>/<store>/<object>.tar.gz`

- Keyed by namespace and name, **not** UID, because `make demo-seed` uploads before or independently of the CRD.
- Object metadata `x-amz-meta-sha256` holds the hex sha256 of the tarball, set at seed time or by the upload command.
- Object names: 1 to 128 bytes, `[a-z0-9._-]`, must start with a letter or digit.
- One version per name. A seeded object is replaced only by re-running `make demo-seed`; an upload to an existing name replaces it (last write wins). No versions, no retention.
- Size: hard limit 16 MiB per object (`limits.objects.maxBytes`; seed refuses larger, and the upload policy's `content-length-range` enforces it). Demo objects are a few KiB to about 100 KiB, because every session's `/data` is snapshotted after each turn and the RustFS PVC (1 GiB) is shared with Substrate snapshots.

An object exists for the proxy if the key exists in the bucket. The proxy does not keep an index; it calls `HeadObject` on each fetch and `ListObjectsV2` (prefix `objectstores/<ns>/<store>/`) when `collab_list` asks for a store's objects (shape in `mcp-layer.md`).

## Demo stores

```yaml
apiVersion: collab.kagent.dev/v1alpha1
kind: ObjectStore
metadata: {name: pr-context, namespace: kagent}
spec:
  description: Context for PR reviews of the fictional repos A and B. Each object is a tar.gz; expand it into your workspace.
  access:
  - verbs: [read]
    subjects:
    - {kind: Agent, name: pr-reviewer}
---
apiVersion: collab.kagent.dev/v1alpha1
kind: ObjectStore
metadata: {name: incident-reports, namespace: kagent}
spec:
  description: Incident reports written by specialists, one object per incident and specialty, for example inc-0001-kubernetes.
  access:
  - verbs: [write]
    subjects:
    - kind: Agent
      selector: {matchLabels: {collab.kagent.dev/role: specialist}}
  - verbs: [read]
    subjects:
    - kind: Agent
      selector: {matchLabels: {collab.kagent.dev/role: responder}}
```

The policy mode is proxy config (`policy.mode.object`), not a field on the store ([policy.md](policy.md)).

`pr-context`, seeded by `make demo-seed`:

| Object | Contents (made up) |
| --- | --- |
| `repo-a-snapshot` | A small source tree for repo A (a Go HTTP service, ~10 files) |
| `repo-a-architecture` | `ARCHITECTURE.md` for repo A |
| `repo-b-snapshot` | A small source tree for repo B (a TypeScript UI, ~10 files) |
| `repo-b-architecture` | `ARCHITECTURE.md` for repo B |
| `coding-standards` | `CODING-STANDARDS.md`, shared by both repos |

Sources live in the repo under `demo/objects/pr-context/<object>/`.

`incident-reports` starts empty. In scenario C a specialist that handles an incident writes `report.md` into its upload directory and uploads it as `<incident_id>-<specialty>` (for example `inc-0001-kubernetes`), then names the object in its reply ([agents-and-harness.md](agents-and-harness.md)). Any responder may fetch it; the scripted responder prompts don't, to keep turns short.

## object_fetch

Params: `store` (`ns/name` or bare name), `object`.

Returns:

```json
{
  "url": "http://collab-rustfs.ate-system.svc.cluster.local/kagent-collab/objectstores/kagent/pr-context/repo-a-snapshot.tar.gz?X-Amz-Algorithm=AWS4-HMAC-SHA256&...",
  "expires_at": "2026-11-29T10:05:00Z",
  "bytes": 48213,
  "sha256": "9f2c...",
  "target_dir": "/data/workspace/context/pr-context/repo-a-snapshot",
  "command": "<one shell line, below>"
}
```

`command` is a ready-to-run busybox line, so a small model does not have to compose it:

```sh
set -e; d=/data/workspace/context/pr-context/repo-a-snapshot; f=/tmp/collab-repo-a-snapshot.tgz; \
wget -q -O "$f" '<url>'; echo '<sha256>  '"$f" | sha256sum -c -s; \
rm -rf "$d"; mkdir -p "$d"; tar -xzf "$f" -C "$d"; rm -f "$f"; \
printf '{"store":"kagent/pr-context","object":"repo-a-snapshot","sha256":"<sha256>"}\n' > "$d/.collab-object.json"; echo loaded "$d"
```

- The URL is single-quoted because the query string contains `&`.
- The tarball goes to `/tmp` (discarded at quiesce); only the expanded tree lands in `/data/workspace/context/<store>/<object>/`, which persists across turns of the same session.
- `.collab-object.json` is the marker the agent checks to know an object is already loaded (`test -f <target_dir>/.collab-object.json`). The prompt does this check before calling `object_fetch`.
- No `Authorization` header is sent (see the egress section).
- The agent runs the line with the `bash` tool, which stops it after 60 s by default. At demo object sizes (a few hundred KB; `limits.objects.maxBytes` is 16 MiB) download and expansion take well under that; the measured 300 KB upload finished inside one call. If an object ever needs longer, the prompt tells the agent to pass `timeout_seconds`.

### Steps inside the proxy

```
received
  -> validate args (store name, object name)        fail: invalid_argument
  -> identity: verify actor JWT, resolve session -> Agent (identity.md)   fail: unauthenticated / unavailable
  -> resolve ObjectStore ns/name (Ready)            missing: not_found
  -> policy check: read                             deny: permission_denied (phase 6, enforce)
  -> HeadObject objectstores/<ns>/<store>/<object>.tar.gz
                                                    404: not_found(details.object)
                                                    network / 5xx: unavailable (retryable)
  -> presign GET, SigV4 query auth, expiry 300 s (limits.objects.presignSeconds)
  -> record claim (direction fetch, session, agent, store, object, sha256, bytes, issued_at, trace_id)
  -> report to liveview.Sink; log collab.object.fetch (decision=allow)
  -> return {url, expires_at, bytes, sha256, target_dir, command}
```

A denied call is reported as a denial and logged as `collab.object.fetch` with `decision=deny`; no URL is minted.

### Presigning

- aws-sdk-go-v2 `s3.PresignClient.PresignGetObject`, endpoint `http://collab-rustfs.ate-system.svc.cluster.local` (port 80, so no port in the URL), path-style, region `us-east-1`, expiry 300 s. The proxy's own S3 calls (`HeadObject`, `PutObject`) use the same endpoint.
- Presigning is a local computation (HMAC over the request), so only `HeadObject` needs the network.
- The signed host is exactly `collab-rustfs.ate-system.svc.cluster.local`, with no port: the same string as the `EgressPolicy` origin, the FQDN the session resolves, and the `Host` the egress gateway forwards. A port in the URL, or a short name such as `.svc`, breaks the signature (403) or the DNS lookup in the sandbox.
- Credentials: the proxy reads `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` from Secret `kagent/collab-rustfs-credentials`, which the deployment copies from `ate-system/kagent-rustfs-credentials` (a Secret cannot be mounted across namespaces). These are RustFS root credentials; acceptable for a throwaway demo, and they never reach a session.

### Errors

| Code | When |
| --- | --- |
| `invalid_argument` | Bad store or object name |
| `unauthenticated` | Identity failures (`identity.md`) |
| `not_found` | Store missing or not `Ready`; object key missing in the bucket |
| `permission_denied` | `enforce` and no rule grants `read` |
| `unavailable` | RustFS or the controller unreachable or 5xx (retryable) |
| `internal` | Presign failure, proxy bug |

Download failures happen in the session's shell, not in the tool: an expired URL gives HTTP 403 from RustFS, a blocked egress gives 403 from the gateway, a missing DNS entry fails to resolve. `wget` exits non-zero and `set -e` stops before anything is expanded. The prompt tells the agent to call `object_fetch` again once on failure, then report the error.

## object_upload


Params: `store` (`ns/name` or bare name), `object` (same name rules as above).

Returns:

```json
{
  "url": "http://kagent-collab.kagent.svc.cluster.local:8090/v1/claims/3q2-7w...",
  "expires_at": "2026-11-29T10:05:00Z",
  "source_dir": "/data/workspace/upload/incident-reports/inc-0001-kubernetes",
  "max_bytes": 16777216,
  "command": "<one shell line, below>"
}
```

The **upload claim check** is a short-lived URL **on the proxy**, not on RustFS. Measured in phase 0 on both harness images (`golang-adk` for the kagent harness, and the Claude harness image): busybox `wget`, `tar`, `gzip`, `base64`, `git` and `bash`, and no curl, python or node. busybox `wget` can only GET, or POST a raw body (`--post-file`), so it can neither PUT to a presigned RustFS URL nor send the multipart form an S3 presigned POST needs. So the session posts the tarball to the proxy, and the proxy writes it to RustFS with its own credentials. The tarball is **base64-encoded** first: busybox `wget --post-file` reads the file as a C string and stops at the first NUL byte, so a raw `.tgz` arrived as 3 bytes, while the base64 form arrived intact (measured in phase 0 on both harnesses: 405,649 bytes intact through the kagent harness's `bash` tool, [../spikes/README.md](../spikes/README.md)). The kagent harness has the same BusyBox `wget`, so the base64 step is still needed.

- `token` is 128 random bits (base64url), valid for `limits.objects.presignSeconds` (300 s), single use, and bound to the session, store and object it was minted for.
- `command` packs the upload directory, base64-encodes the tarball and posts it. The core is `tar -czf f.tgz -C <dir> . && base64 f.tgz > f.b64 && wget -q --post-file=f.b64 --header='Content-Type: application/base64' -O- <claim-url>`, run in `/tmp` (discarded at quiesce):

```sh
cd /tmp && tar -czf f.tgz -C /data/workspace/upload/incident-reports/inc-0001-kubernetes . && base64 f.tgz > f.b64 && \
wget -q --post-file=f.b64 --header='Content-Type: application/base64' -O- '<url>' && rm -f f.tgz f.b64
```

The proxy renders the exact line; the agent runs it as given, after writing its files into `source_dir` (the prompt says so). `wget` prints the proxy's JSON answer `{"object": "...", "bytes": n, "sha256": "..."}`; a non-2xx answer makes it exit non-zero.

The proxy's origin is already in every agent's egress, because kagent adds the RemoteMCPServer origin automatically. So the claim URL uses exactly that origin, the FQDN `http://kagent-collab.kagent.svc.cluster.local:8090` (short names don't resolve in the sandbox). `wget` sends no `Authorization` header, so the egress gateway injects no actor JWT, and the token alone authorizes the upload. (`/v1/claims/*` is exempt from the actor-JWT accident guard on `/v1/*`, [ui.md](ui.md).)

### Steps inside the proxy

```
object_upload (MCP tool)
  -> validate args                                  fail: invalid_argument
  -> identity (identity.md)                         fail: unauthenticated / unavailable
  -> resolve ObjectStore ns/name (Ready)            missing: not_found
  -> policy check: write                            deny: permission_denied (phase 6, enforce)
  -> mint token (300 s, single use)
  -> record claim (direction upload, state issued, session, agent, store, object, issued_at, trace_id)
  -> report to liveview.Sink; log collab.object.upload (decision=allow)
  -> return {url, expires_at, source_dir, max_bytes, command}

POST /v1/claims/{token} (Content-Type: application/base64)
  -> token unknown, used or expired                 403
  -> Content-Type not application/base64            415, nothing stored
  -> base64-decode the body (busybox wraps lines at 76 characters; newlines are ignored)
                                                    invalid base64: 400, nothing stored
  -> check size: decoded bytes over limits.objects.maxBytes   413, nothing stored
  -> compute sha256 of the decoded bytes
  -> write the decoded tarball to RustFS PutObject objectstores/<ns>/<store>/<object>.tar.gz
     with x-amz-meta-sha256; mark the token used
  -> claim state uploaded (bytes, sha256); report to liveview.Sink
  -> 200 {object, bytes, sha256}
```

The proxy sees the upload itself, so there is no polling. An upload claim that expires unused stays `issued`; the visualizer shows the box as "upload claim check issued". Tool errors are the same codes as `object_fetch`, with `write` in place of `read`.

## Download path from the session

Downloads go straight from RustFS (measured in phase 0: a presigned GET returns the object; a tampered signature gets 400, an expired URL 403). Uploads go to the proxy instead (above).

```
session shell (busybox wget)
  -> atunnel (mTLS CONNECT)  -> atenet-egress (agentgateway, ate-system)
       policy: Agent's EgressPolicy collab-rustfs allows http://collab-rustfs.ate-system.svc.cluster.local
       no authentication on that destination; Host forwarded without a port
  -> Service collab-rustfs.ate-system:80 -> rustfs pod :9000   (admitted by NetworkPolicy collab-rustfs-ingress)
       validates SigV4 query signature and expiry, streams the object
```

What is needed:

1. **EgressPolicy** in `kagent`, referenced by every Agent that downloads objects: `pr-reviewer` and the two responders (phase 5, objects). The specialists only upload, which goes to the proxy, so they don't need it:

   ```yaml
   apiVersion: api.kagent.dev/v1alpha3
   kind: EgressPolicy
   metadata: {name: collab-rustfs, namespace: kagent}
   spec:
     destinations:
     - origin: http://collab-rustfs.ate-system.svc.cluster.local     # FQDN, port 80; no authentication block
   ```

   This also makes the hostname resolvable through the actor's DNS relay.

2. **Service** `collab-rustfs` in `ate-system`, our own, next to Substrate's `rustfs`. It listens on port 80, so the presigned URL has no port and the signed `Host` matches the portless `Host` the egress gateway forwards:

   ```yaml
   apiVersion: v1
   kind: Service
   metadata: {name: collab-rustfs, namespace: ate-system}
   spec:
     selector: {app: rustfs}
     ports:
     - {name: s3, protocol: TCP, port: 80, targetPort: 9000}
   ```

3. **NetworkPolicy** `collab-rustfs-ingress` in `ate-system`, confirmed necessary in phase 0: Substrate's own policy admits only ate-api-server, atelet and the bucket-init Job. NetworkPolicies are additive, so this opens RustFS without editing Substrate's chart. It matches the pod port 9000, which is what traffic through Service `collab-rustfs` arrives on:

   ```yaml
   apiVersion: networking.k8s.io/v1
   kind: NetworkPolicy
   metadata: {name: collab-rustfs-ingress, namespace: ate-system}
   spec:
     podSelector: {matchLabels: {app: rustfs}}
     policyTypes: [Ingress]
     ingress:
     - from:
       - podSelector: {matchLabels: {app: atenet-egress}}
       - namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: kagent}}
         podSelector: {matchLabels: {collab.kagent.dev/rustfs-client: "true"}}
       ports: [{protocol: TCP, port: 9000}]
   ```

   The proxy pod and the seed Job carry `collab.kagent.dev/rustfs-client: "true"`.

**How a presigned GET survives the egress gateway:**

- The query string carries the whole credential, and a forward HTTP proxy passes the request target through. Nothing in the egress config rewrites paths or queries.
- SigV4 signs the `Host` header. The gateway forwards `Host` **without the port** (measured in phase 0), so the URL must not carry one: that is why the proxy presigns against Service `collab-rustfs` on port 80. Extra headers the gateway may add (for example `X-Forwarded-For`) are not in `SignedHeaders`.
- The one real hazard is an `Authorization` header: S3 rejects a request that carries both query auth and an `Authorization` header. So the `collab-rustfs` destination has **no** `authentication` block, and the command sends no `Authorization` header.

## Tracking what each session fetched and uploaded

- The proxy mints every claim check, so it records each one in memory: `map[session_id][]Claim{direction, store, object, state, sha256, bytes, issued_at, trace_id}`. A repeat fetch of the same object by the same session updates `issued_at` and does not add a box.
- Each new or changed claim is reported to the live view in-process (`liveview.Sink`); the visualizer draws loaded-object boxes on PR sessions and uploaded-object boxes on specialist sessions ([ui.md](ui.md)). The same facts are logged as `collab.object.fetch` and `collab.object.upload` for Grafana.
- `GET /v1/objects` returns `[{session_id, agent, store, object, direction, state, sha256?, bytes?, issued_at, trace_id}]`, newest first. Browser alias (same handler): `GET /ui/api/objects`.
- States: a fetch is `issued` (the proxy does not see the download; confirming it is optional, [../spec.md](../spec.md)); an upload is `issued`, then `uploaded` when the proxy has written the body to RustFS.
- Lost on proxy restart, like everything else.

## make demo-seed

Idempotent; safe to run any number of times. Depends on the deployment steps that copy the credentials Secret and apply the NetworkPolicy.

1. Build `demo/objects/<store>/<object>/` into `<object>.tar.gz` locally (`tar -czf`, reproducible: `--sort=name --mtime=@0 --owner=0 --group=0`), and compute sha256.
2. Put the tarballs into ConfigMap `kagent/collab-demo-objects` (`binaryData`; total stays under 1 MiB).
3. Run Job `kagent/collab-demo-seed` (image: the same `aws-cli` image Substrate uses for its bucket-init Job, label `collab.kagent.dev/rustfs-client: "true"`, env from `collab-rustfs-credentials`):
   - `aws s3api head-bucket --bucket kagent-collab || aws s3api create-bucket --bucket kagent-collab`
   - for each tarball: `aws s3 cp <file> s3://kagent-collab/objectstores/<ns>/<store>/<object>.tar.gz --metadata sha256=<hex>`
4. Apply the `ObjectStore` manifests (`pr-context` and the empty `incident-reports`) and the `KVStore` manifests, and render the KV seed entries into the proxy ConfigMap (`kv-store.md`, seed entries).
5. Wait for the Job, print the object list.

`make demo-reset` clears KV stores (`kv-store.md`), the visualizer's caches and the uploaded objects under `objectstores/kagent/incident-reports/`; seeded objects stay. Existing sessions keep their `/data`, so "already loaded" boxes for old sessions disappear from the UI but the files remain.

## Integration tests

Run the proxy's `internal/objects` package and the MCP handler against a real RustFS container (the same image as Substrate's chart; MinIO only if RustFS cannot run in CI), with identity and policy stubbed.

Happy paths:
- Seeded object: `object_fetch` returns a URL; a plain HTTP GET of that URL returns the exact bytes; sha256 matches the returned `sha256` and the object metadata.
- The returned `command`, run in an `alpine:3.24` container on the same network (busybox only, matching `golang-adk`), produces `target_dir` with the expected files and the marker, and leaves nothing in `/tmp`.
- Bare store name resolves in the caller's namespace.
- Claim recorded: `GET /v1/objects` shows the entry with `direction: fetch`; a repeat fetch updates `issued_at` without a second entry; the sink gets one event per call.
- Upload: `object_upload` returns a proxy claim URL; the returned `command`, run in an `alpine:3.24` container (busybox only) after writing `source_dir/report.md` plus a binary file, posts the base64-encoded tarball; the stored object is byte-identical to the tarball (no truncation at a NUL byte); the proxy creates the key with `x-amz-meta-sha256` matching the tarball, answers `{object, bytes, sha256}`, and the claim moves to `uploaded`; `object_fetch` of that object by another subject then returns it with the same sha256.
- Upload token reused, unknown or expired → 403 and nothing stored; missing `Content-Type: application/base64` → 415; invalid base64 → 400; decoded body over `limits.objects.maxBytes` → 413; nothing stored in each case, and the claim stays `issued`.

Errors and edges:
- Unknown store, store not `Ready` → `not_found`; missing object key → `not_found`.
- Bad names (uppercase, `/`, 129 bytes) → `invalid_argument`.
- `enforce` with no `read` rule → `permission_denied` for `object_fetch`; no `write` rule → `permission_denied` for `object_upload`; a deny event, no URL, nothing recorded.
- RustFS stopped → `unavailable` with `retryable: true`.
- URL used after expiry (test clock with 2 s expiry) → 403 from RustFS; tampered signature → 403; URL for object A cannot fetch object B.
- A request with the presigned URL plus an `Authorization` header is rejected by RustFS (documents why the egress destination has no authentication).
- Command with a wrong sha256 fails before expansion and leaves any previous `target_dir` intact.
- Seed: running `make demo-seed` twice gives the same keys and sha256s; an object over 16 MiB is refused.

End-to-end (acceptance for phase 5 (objects) and phase 6 (enforcement for object stores), real Haiku, real cluster):
- A PR request for repo A in a new session causes `object_fetch` for the routing-table objects, and the session's `/data/workspace/context/pr-context/` contains them (checked through the session's file API or a follow-up tool call, not the reply text).
- A second request to the same session issues no new claim checks for the same objects.
- From inside a session, `wget` of the presigned URL succeeds through egress; without the `collab-rustfs` EgressPolicy it fails (DNS or 403).
- In the incident script, a specialist that handles the incident uploads `<incident_id>-<specialty>` to `incident-reports`, and the claim reaches `uploaded`.
- Phase 6: an agent without a `read` rule gets `permission_denied` from `object_fetch`; a responder gets `permission_denied` from `object_upload`; no URL is minted.
