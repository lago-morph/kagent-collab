# Object store and claim check

Static, seeded objects behind the `ObjectStore` CRD, delivered by **claim check**: the proxy decides, then hands the session a short-lived presigned URL, and the session downloads the bytes itself. Object bytes never pass through the model or the proxy. Phase 5 adds it with open policy; phase 6 enforces `spec.access`.

Related files: `crds.md` (the `ObjectStore` type), `policy.md`, `identity.md`, `mcp-layer.md` (tool registration, error object), `agents-and-harness.md` (who fetches what), `observability.md` and `ui.md` (loaded-object boxes), `deployment-spec.md` (install steps).

## Platform facts (verified)

| Fact | Source |
| --- | --- |
| Substrate's chart deploys RustFS as Deployment + Service `rustfs` in the release namespace (`ate-system`), S3 API on port 9000, console on 9001, one 1 GiB PVC. | `substrate/charts/substrate/templates/rustfs.yaml`; `values.yaml` `rustfs.storageSize: 1Gi` |
| Default credentials are `rustfsadmin` / `rustfsadmin`; the chart's own bucket is `ate-snapshots` (Substrate snapshots, shared with kagent's Harness `snapshotLocation: s3://ate-snapshots/kagent/`). | `substrate/charts/substrate/values.yaml` `rustfs.*`; `kagent/helm/kagent/values.yaml` `harnesses.snapshotLocation` |
| `kagent install` writes the credentials into Secret `ate-system/kagent-rustfs-credentials` with keys `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, and points Atelet at `http://rustfs.ate-system.svc:9000`, region `us-east-1`, path-style. | `kagent/go/core/pkg/install/substrate_init.go` `prepareRustFSCredentials`; `substrate_values.go` `resolveAteletValues` |
| RustFS has a **NetworkPolicy** that admits ingress on the API port only from pods labelled `app` in (`ate-api-server`, `atelet`) and from the bucket-init Job. The egress gateway, the proxy and any seed Job are not admitted. | `rustfs.yaml`, last document |
| All actor TCP leaves through the Substrate egress gateway (`atenet-egress`, an agentgateway). DNS resolves only hostnames in the actor's egress policy. Cleartext HTTP is proxied per request; a request denied by policy gets 403. Credential injection only happens when a destination has `authentication` and the request carries the header. | `substrate/docs/guides/network-egress.md`; `substrate/charts/substrate/templates/atenet-egress.yaml` (internal HTTP listener with `substrateEgress`) |
| `EgressPolicy` grants extra origins (`http://host:port` allowed), referenced from `Agent.spec.egressPolicyRefs`. | `kagent/go/api/v1alpha3/egresspolicy_types.go`, `agent_types.go` |
| The Claude harness image is `alpine:3.22` plus `bash ca-certificates git`: busybox `wget`, `tar`, `gzip` and `sha256sum` are present; curl is not. Workspace is `/data/workspace` on the durable `/data` volume. | `kagent/go/harness/claude/Dockerfile`; `harness/claude/executor/executor.go` |
| `/data` survives the quiesce after every turn, and is uploaded to and restored from snapshot storage on each suspend and resume. `/tmp` does not survive. | `ai/reviews/substrate.md` finding 4 (verified there) |

## Bucket and key layout

- Our own bucket **`kagent-collab`** on the bundled RustFS. We never touch `ate-snapshots`.
- One RustFS object per `ObjectStore` object, always a gzipped tar:

  `s3://kagent-collab/objectstores/<namespace>/<store>/<object>.tar.gz`

- Keyed by namespace and name, **not** UID, because `make demo-seed` uploads before or independently of the CRD. Deleting an `ObjectStore` makes every call return `not_found`; the bytes stay (`objects.Store.Drop` is a no-op).
- Object metadata `x-amz-meta-sha256` holds the hex sha256 of the tarball, set at seed time.
- Object names: 1 to 128 bytes, `[a-z0-9._-]`, must start with a letter or digit.
- Objects are immutable in the demo: one version per name, replaced only by re-running `make demo-seed`. No versions, no retention.
- Size: hard limit 16 MiB per object (seed refuses larger). Demo objects are a few KiB to about 100 KiB, because every session's `/data` is snapshotted after each turn and the RustFS PVC (1 GiB) is shared with Substrate snapshots.

An object exists for the proxy if the key exists in the bucket. The proxy does not keep an index; it calls `HeadObject` on each fetch and `ListObjectsV2` (prefix `objectstores/<ns>/<store>/`) when `collab_list` asks for a store's objects (shape in `mcp-layer.md`).

## Demo store

```yaml
apiVersion: collab.kagent.dev/v1alpha1
kind: ObjectStore
metadata: {name: pr-context, namespace: kagent}
spec:
  description: Context for PR reviews of the fictional repos A and B. Each object is a tar.gz; expand it into your workspace.
  policy: enforce          # phase 6; open before that (field defined in crds.md)
  access:
  - verbs: [read]
    subjects:
    - {kind: Agent, name: pr-reviewer}
```

| Object | Contents (made up) |
| --- | --- |
| `repo-a-snapshot` | A small source tree for repo A (a Go HTTP service, ~10 files) |
| `repo-a-architecture` | `ARCHITECTURE.md` for repo A |
| `repo-b-snapshot` | A small source tree for repo B (a TypeScript UI, ~10 files) |
| `repo-b-architecture` | `ARCHITECTURE.md` for repo B |
| `coding-standards` | `CODING-STANDARDS.md`, shared by both repos |

Sources live in the repo under `demo/objects/pr-context/<object>/`.

## object_fetch

Params: `store` (`ns/name` or bare name), `object`.

Returns:

```json
{
  "url": "http://rustfs.ate-system.svc:9000/kagent-collab/objectstores/kagent/pr-context/repo-a-snapshot.tar.gz?X-Amz-Algorithm=AWS4-HMAC-SHA256&...",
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
  -> record claim (session, agent, store, object, sha256, bytes, issued_at, trace_id)
  -> emit collab.object.fetch (decision=allow)
  -> return {url, expires_at, bytes, sha256, target_dir, command}
```

A denied call emits `collab.object.fetch` with `decision=deny` and no URL.

### Presigning

- aws-sdk-go-v2 `s3.PresignClient.PresignGetObject`, endpoint `http://rustfs.ate-system.svc:9000`, path-style, region `us-east-1`, expiry 300 s.
- Presigning is a local computation (HMAC over the request), so only `HeadObject` needs the network.
- The signed host is exactly `rustfs.ate-system.svc:9000`, the same string as the `EgressPolicy` origin and the DNS name the session resolves. Using `.svc.cluster.local` in one place and `.svc` in another would break the signature or the egress match.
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

## Download path from the session

```
session shell (busybox wget)
  -> atunnel (mTLS CONNECT)  -> atenet-egress (agentgateway, ate-system)
       policy: Agent's EgressPolicy collab-rustfs allows http://rustfs.ate-system.svc:9000
       no authentication on that destination: request forwarded untouched
  -> rustfs.ate-system.svc:9000   (admitted by NetworkPolicy collab-rustfs-ingress)
       validates SigV4 query signature and expiry, streams the object
```

What is needed:

1. **EgressPolicy** in `kagent`, referenced by every Agent that fetches objects (only `pr-reviewer`):

   ```yaml
   apiVersion: api.kagent.dev/v1alpha3
   kind: EgressPolicy
   metadata: {name: collab-rustfs, namespace: kagent}
   spec:
     destinations:
     - origin: http://rustfs.ate-system.svc:9000     # no authentication block
   ```

   This also makes the hostname resolvable through the actor's DNS relay.

2. **NetworkPolicy** `collab-rustfs-ingress` in `ate-system` (pending kc-5yj.12.15). NetworkPolicies are additive, so this opens RustFS without editing Substrate's chart:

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

**Does the egress gateway interfere with a presigned request?** Expected not, but it is a phase-0 spike (already on the owner's list):

- The query string carries the whole credential, and a forward HTTP proxy passes the request target through. Nothing in the egress config rewrites paths or queries.
- SigV4 signs the `Host` header. The PEP must route to the authorized hostname and does not rewrite `Host` (`network-egress.md`, trust boundary). Extra headers the gateway may add (for example `X-Forwarded-For`) are not in `SignedHeaders`, so they do not break the signature.
- The one real hazard is an `Authorization` header: S3 rejects a request that carries both query auth and an `Authorization` header. So the `collab-rustfs` destination has **no** `authentication` block, and the command sends no `Authorization` header.
- If the spike fails, use the fallback below.

### Fallback if presigning or the egress path fails (pending kc-5yj.12.16)

RustFS presign support is documented upstream but not verifiable in the reference source. If the spike fails:

- The proxy serves the bytes itself at `GET /v1/claims/{token}` on its own origin, which sessions already reach through egress for MCP.
- `token` is 128 random bits, valid 300 s, bound to the store and object; the proxy streams from RustFS with its own credentials.
- `object_fetch` keeps the same contract; only the `url` host changes. The command adds `--header 'Authorization: Bearer x'` only if the proxy origin requires an actor JWT on that path; the token alone is enough, so the default is no header.
- `collab-rustfs` EgressPolicy and the `atenet-egress` rule in the NetworkPolicy are then unnecessary.

## Tracking what each session loaded

- The proxy mints every claim check, so it records each one in memory: `map[session_id][]Claim{store, object, sha256, bytes, issued_at, trace_id}`. A repeat fetch of the same object by the same session updates `issued_at` and does not add a box.
- `GET /v1/objects/loaded` returns `[{session_id, agent, store, object, sha256, bytes, issued_at, state, trace_id}]`, newest first. The visualizer draws one box per entry in the session's node. Browser alias (same handler, for the EC2 ALB which routes only `/ui/*`): `GET /ui/api/objects/loaded`.
- Event `collab.object.fetch` (span event and log line) with attributes `collab.session_id`, `collab.agent`, `collab.store`, `collab.object`, `collab.bytes`, `collab.sha256`, `collab.decision` (`allow` · `deny`), `trace_id`. The live-view aggregator refetches the list on each event (`observability.md`).
- `state` is `issued`. The proxy does not see the download itself. It becomes `downloaded` only if the phase-0 spike shows a usable signal: the harness trace's Bash tool span with exit status, or the egress gateway's access log line for the URL in Loki. If neither works, the UI shows "claim check issued".
- Lost on proxy restart, like everything else. The session's `/data` still has the files, so the marker check keeps working.

## make demo-seed

Idempotent; safe to run any number of times. Depends on the deployment steps that copy the credentials Secret and apply the NetworkPolicy.

1. Build `demo/objects/<store>/<object>/` into `<object>.tar.gz` locally (`tar -czf`, reproducible: `--sort=name --mtime=@0 --owner=0 --group=0`), and compute sha256.
2. Put the tarballs into ConfigMap `kagent/collab-demo-objects` (`binaryData`; total stays under 1 MiB).
3. Run Job `kagent/collab-demo-seed` (image: the same `aws-cli` image Substrate uses for its bucket-init Job, label `collab.kagent.dev/rustfs-client: "true"`, env from `collab-rustfs-credentials`):
   - `aws s3api head-bucket --bucket kagent-collab || aws s3api create-bucket --bucket kagent-collab`
   - for each tarball: `aws s3 cp <file> s3://kagent-collab/objectstores/<ns>/<store>/<object>.tar.gz --metadata sha256=<hex>`
4. Apply the `ObjectStore` and `KVStore` manifests, and render the KV seed entries into the proxy ConfigMap (`kv-store.md`, seed entries).
5. Wait for the Job, print the object list.

`make demo-reset` does not delete objects; it clears KV stores (`kv-store.md`) and the visualizer's caches. Existing sessions keep their `/data`, so "already loaded" boxes for old sessions disappear from the UI but the files remain.

## object_upload (pending kc-5yj.12.17)

Not in the prototype (recommended). Nothing in scenarios A or C writes objects, and an upload claim check needs a PUT client that the Claude image lacks (busybox `wget` cannot PUT), so it would force a custom image. The `write` verb stays in `ObjectStore` access rules so the model is complete, and "claim checks for writes" is listed as a maintainer discussion point. If the owner wants it: `object_upload{store, object}` returns a presigned PUT URL with the same flow and policy `write`, and the harness image gains curl.

## Integration tests

Run the proxy's `internal/objects` package and the MCP handler against a real RustFS container (the same image as Substrate's chart; MinIO only if RustFS cannot run in CI), with identity and policy stubbed.

Happy paths:
- Seeded object: `object_fetch` returns a URL; a plain HTTP GET of that URL returns the exact bytes; sha256 matches the returned `sha256` and the object metadata.
- The returned `command`, run in an `alpine:3.22` container on the same network (busybox only), produces `target_dir` with the expected files and the marker, and leaves nothing in `/tmp`.
- Bare store name resolves in the caller's namespace.
- Claim recorded: `GET /v1/objects/loaded` shows the entry; a repeat fetch updates `issued_at` without a second entry; `collab.object.fetch` emitted once per call.

Errors and edges:
- Unknown store, store not `Ready`, store deleted → `not_found`; missing object key → `not_found`.
- Bad names (uppercase, `/`, 129 bytes) → `invalid_argument`.
- `enforce` with no `read` rule → `permission_denied`, deny event, no URL, nothing recorded.
- RustFS stopped → `unavailable` with `retryable: true`.
- URL used after expiry (test clock with 2 s expiry) → 403 from RustFS; tampered signature → 403; URL for object A cannot fetch object B.
- A request with the presigned URL plus an `Authorization` header is rejected by RustFS (documents why the egress destination has no authentication).
- Command with a wrong sha256 fails before expansion and leaves any previous `target_dir` intact.
- Seed: running `make demo-seed` twice gives the same keys and sha256s; an object over 16 MiB is refused.

End-to-end (phase 5 and 6 acceptance, real Haiku, real cluster):
- A PR request for repo A in a new session causes `object_fetch` for the routing-table objects, and the session's `/data/workspace/context/pr-context/` contains them (checked through the session's file API or a follow-up tool call, not the reply text).
- A second request to the same session issues no new claim checks for the same objects.
- From inside a session, `wget` of the presigned URL succeeds through egress; without the `collab-rustfs` EgressPolicy it fails (DNS or 403).
- Phase 6: an agent without a `read` rule gets `permission_denied`; the visualizer shows a deny and no box.
