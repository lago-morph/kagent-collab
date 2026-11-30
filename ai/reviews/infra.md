# Infrastructure specialist review of spec v0.2

Lens: can the prototype and its demo actually run on the host it will be built on: ai-sandbox, a persistent WSL2 VM on a Windows machine that other work shares. How long can it stay up, how do maintainers reach it, and what does it cost? Host facts below come from read-only inspection on 2026-11-28. Reference claims come from `/tmp/ref/kagent` (v1.0.1) and `/tmp/ref/substrate`.

## Verdict

The design is buildable, and one kagent cluster fits on this host. I would not start phase 0 from §9 as written, though:

- The documented install path (`make create-kind-cluster` + `make kagent-cli-deploy`) is a from-source developer build. It needs three tools the host lacks (`kind`, `go`, `docker buildx`) and a `make build` step the spec never mentions.
- The controller port in the spec is wrong.
- The spec has no answer for where the shared demo runs, how maintainers reach it, how it survives a restart, or what bounds model spend.

Confidence is high on the verified build and deploy facts and medium on the sizing numbers, which are estimates.

## Strengths

- One-replica, SQLite-on-PVC proxy with `Recreate` (§9.2) is the right weight for a single-node kind. It needs no extra infrastructure such as NATS, S3 or a second database.
- The scripted stub model (§11.0) is the most important cost and reliability control in the spec. It keeps e2e runs off paid APIs.
- The loop guard is on from phase 1 (§5.5), and the spec says why: real spend, sessions owned by a real human.
- Model API keys never reach the runtime. Egress injects them, as the proxy's actor JWT is injected (verified: `go/core/internal/translator/credentials.go`, `CredentialPlaceholder`). The spec can lean on this when it discusses key safety.
- Open question 12 is already answered by the source: `scripts/kind/kind-config.yaml` enables `ClusterTrustBundle`, `ClusterTrustBundleProjection` and `PodCertificateRequest`. Close it.

## Host facts (read-only inspection)

| Item | Observed | Relevance |
| --- | --- | --- |
| CPU / RAM | 14 cores; 30 GiB RAM, 13 GiB used, 17 GiB available; swap 8 GiB, 5.3 GiB already used | Memory is the binding constraint, not CPU |
| Disk | 1007 G volume, 931 G free (`/` and `/var/lib/docker` on the same device) | Not a constraint |
| OS / kernel | Ubuntu 26.04, WSL2 kernel 6.18.58.1-microsoft; `/etc/wsl.conf` has `systemd=true` and `hostname = laptop`; NAT IP 172.30.x; `/mnt/c` mounted | A Windows machine, probably a laptop: it sleeps, reboots for updates, and is not reachable from outside |
| Docker | 29.1.3, cgroup v2, systemd driver, overlayfs; socket mode 0666 (user not in `docker` group); no `daemon.json`; live-restore off; **no buildx plugin** | `make build` uses `docker buildx build --push` |
| Tools | `kubectl` 1.35.5, `helm` 3.16.4, `jq`, `make`, `envsubst`; **no `kind`, no `go`**, no podman, no tailscale/cloudflared | Install path is blocked until these are added |
| Existing state | 0 containers; `kind` docker network already exists (172.18.0.0/16); two old `kindest/node` images; `~/.kube/config` absent | Another repo (k8s-platform `tests/chainsaw/run.sh`) creates and deletes kind clusters on the same `kind` network |
| inotify | `max_user_instances=128`, `max_user_watches=524288`, `max_queued_events=16384`; `ulimit -n` 1048576 | 128 instances is the kind "too many open files" trap; kind's guidance is 512+ |
| Shared tenants | Shared Dolt on 127.0.1.1:3307; 7 `rc@*` Claude Remote Control units, with about 10 Claude processes at 250-370 MiB RSS each; beads sync timer | The demo must not starve these, or be killed by them |
| Ports | Nothing on 5001, 8082, 8083 or 8090 today | `kind-registry` would bind 127.0.0.1:5001 |

## Findings

1. **[blocker] `make kagent-cli-deploy` is a from-source dev build with unstated prerequisites** — §9.1 step 1.
   - Problem: the spec presents the two targets as "create the cluster and install kagent 1.0.1". In fact `kagent-cli-deploy` depends on `use-kind-cluster build-cli-local helm-dev` (`Makefile:612-619`).
     - `build-cli-local` runs `make -C go …`, which needs a Go toolchain. The host has none.
     - `helm-dev` fails immediately unless `build/runtime-images/` exists: "Run make build before preparing development charts." (`Makefile:454`).
     - `make build` (`Makefile:303`) builds and pushes six images from source with `docker buildx build --push` to `localhost:5001`: UI, golang-adk, claude-harness, codex-harness, sandbox-guest and controller. The host has no buildx plugin. The UI and harness images are heavy builds, likely tens of minutes and many GB.
     - The generated values set `imagePullPolicy: Always` against that local registry (`Makefile:615`). If the registry is empty or down, every pod restart breaks.
   - Suggestion: install the **released** v1.0.1 artifacts instead. Use `scripts/get-kagent` (release CLI), then `kagent install` against the kind cluster. The planner installs Substrate, Substrate CRDs, the pod-cert signer, atelet, the bundled Postgres, a WorkerPool and the default Harnesses (`go/core/pkg/install/plan.go:22-25,111-134,149-164`). Keep `make create-kind-cluster` only for the kind config, feature gates and registry. Keep the from-source path as a documented alternative for the case where the spec needs a patched kagent, which it says it does not. State the tool prerequisites explicitly:
     - `kind`: a release whose default supports `kindest/node:v1.35.0` (`KIND_IMAGE_VERSION`, `Makefile:65`).
     - `kubectl`, `helm`, `jq`.
     - Network access to `raw.githubusercontent.com` (MetalLB manifest, `setup-metallb.sh`) and `ghcr.io`.
   - On this host, tools should be added through the ai-sandbox repo (`lib/steps/10-packages.sh` / `versions.toml`), not ad hoc, because the machine is self-managed.

2. **[major] Wrong controller port everywhere** — §2 (A2A entry point row), §3.4, §9.3 `kagent.controllerURL`, §9.5.
   - Problem: chart default `controller.service.ports.port` and `targetPort` are **8083** (`helm/kagent/values.yaml:312-316`). The controller's bind address is taken from `targetPort` (`templates/controller-configmap.yaml:11`). 8080 is the **UI** service (`values.yaml:494`). The Makefile forwards `service/kagent-controller 8083:8083` and `service/kagent-ui 8082:8080` (`Makefile:623-631`).
   - Suggestion: fix to `http://kagent-controller.kagent.svc.cluster.local:8083`. Better, have the proxy read the controller URL from the controller's own `runtimeDefaults.controlPlaneUrl` in its ConfigMap so the two cannot drift. Ask the kagent expert to recheck §2's "port 8080 in chart defaults".

3. **[major] No answer to "where does the shared demo run and how do maintainers get in"** — §9.5, §11, §12.3. (This is the gap I was asked to own.)
   - Problem: §9.5 says `kubectl port-forward svc/kagent-collab 8090` and leaves it there. On this host:
     - Port-forwards bind 127.0.0.1 inside a NAT'd WSL VM. That is reachable from the Windows desktop through WSL localhost forwarding, but not from any maintainer's laptop.
     - MetalLB LoadBalancer IPs come from the docker `kind` bridge (172.18.255.0-231, `setup-metallb.sh`). They are reachable only from inside the WSL VM.
     - There is no tunnel tooling installed.
     - The machine is a laptop that sleeps.
   - Exposure risk if someone solves this naively: the controller runs in `insecure` mode, where any request can claim any user via `X-User-Id` (§4.5). The kagent UI's nginx proxies `/api/`, `/a2a/` and `/mcp` to the controller (`helm/kagent/files/nginx.conf:99-140`). So **exposing the UI exposes the full controller API**. Anyone who reaches it can impersonate any user, open sessions and spend the model budget. The collab proxy's `/v1/*` is protected only by one shared viewer token.
   - Suggestion: add a §9.6 "Demo environment and access" that picks one of three modes explicitly.
     - **(a) Presenter-driven (recommended default).** The demo runs on this host. The presenter drives the kagent UI and `/ui` from the Windows desktop browser over `localhost`, and maintainers watch via screen share. Zero exposure, nothing new to install.
     - **(b) Hands-on, private overlay.** Install Tailscale (owner decision, via ai-sandbox) and publish only the kagent UI and the proxy's `/ui` + `/v1/events` + `/v1/state` with `tailscale serve`, restricted by tailnet ACL to named maintainers. Never publish controller :8083 or the proxy's `/mcp`. State that every visitor is the same `admin@kagent.dev` user in insecure mode and sees every session, unless the UI is told otherwise. The chart's optional oauth2-proxy (`values.yaml` ~840-915) pairs with `trusted-proxy` mode, which the spec rejects, so it does not fix identity here.
     - **(c) Cloud VM** running the same kind recipe, for a demo that must stay up for days without depending on a laptop. Same exposure rules as (b).
   - In every mode, port-forwards run as systemd user units with `Restart=always` (the host convention), not as interactive shells. Bind addresses stay 127.0.0.1 unless the chosen mode says otherwise.

4. **[major] No capacity plan; the kind node can take the whole VM** — §9.1, §5.5, §10.
   - Problem: a kind node container has no memory limit, and its kubelet sees all 30 GiB. Substrate placement is effectively unconstrained:
     - The chart's WorkerPool sets no `template.resources` (`helm/kagent/values.yaml:405-433`).
     - "A worker that declares no CPU/memory limit reports zero capacity … treated as unconstrained" (`substrate/docs/reference/api-guide.md:95`).
     - Each session actor defaults to a 1 CPU / 1 GiB limit (`values.yaml` `runtimeDefaults`, ~line 210).
   - Rough budget (estimates, to verify in phase 0):

     | Item | Estimate |
     | --- | --- |
     | Control plane plus CNI, local-path and MetalLB | ~1.5 GiB |
     | kagent controller (limit 512 MiB) and UI | ~1 GiB |
     | Bundled Postgres (limit 512 MiB, `bundled_postgres.yaml`) | ~0.5 GiB |
     | Substrate api, router, egress gateway, idp, atelet, worker pod, pod-cert signer, RustFS (limit 1 GiB) | ~2-3 GiB |
     | Proxy and stub model | ~0.2 GiB |
     | **Baseline** | **~5-6 GiB** |
     | Actors: about 10 demo agents, 10-12 concurrent at peak (A: seed, analyst, orchestrator, 2 reviewers; C: alert-source, triage, k8s, logs, rag; plus test sessions), 0.3-1 GiB each with Claude/Codex harnesses at the high end | 4-12 GiB |
     | **Peak** | **~10-18 GiB** |
     | Loop guard ceiling: up to 20 sessions per root, each booking 1 GiB | could book 20 GiB from one runaway chain |

     The VM has 17 GiB available and is already 5 GiB into swap.
   - Suggestion: add a sizing table to §9.1 and pin the numbers:
     - Cap the node, either with `docker update --memory 14g --memory-swap 14g <cluster>-control-plane` after create, or better with kubelet `systemReserved`/`kubeReserved` via a kind `kubeadmConfigPatches` overlay, so eviction happens inside Kubernetes rather than as a cgroup OOM that can hit etcd.
     - Set `substrateWorkerPool.template.resources.limits` (e.g. 8 CPU / 9 GiB) so the scheduler refuses actors visibly instead of OOMing the node.
     - Lower the demo loop-guard defaults (`maxSessionsPerRoot` 8).
     - Record the measured idle and peak usage in phase 0.

5. **[major] inotify limit 128 will likely break kind on this shared host** — §9.1.
   - Problem: kind node containers run as host root. Every kubelet, containerd and pod watcher in every kind cluster counts against root's `fs.inotify.max_user_instances=128`, together with host root's own users. kind's known-issues page recommends 512 or more. Two clusters at once (the demo plus an e2e or dev cluster, or k8s-platform's chainsaw cluster) make it more likely still. The symptom is pods failing with "too many open files" or kubelet watch errors.
   - Suggestion: make `fs.inotify.max_user_instances>=1024` a stated prerequisite. Apply it through an ai-sandbox setup step (`/etc/sysctl.d/`) with the owner's agreement, not by hand from a session. Add a preflight check to whatever `make demo-up` becomes.

6. **[major] gVisor-in-kind-on-WSL2 is the real phase-0 risk and it is not listed** — §13, §11.1.
   - Problem: all 12 open questions assume session actors start. On this host they run under gVisor (`runsc`) inside atelet inside a kind node container on a Microsoft WSL kernel. The default sandbox class is `gvisor` (`helm/kagent/values.yaml:415`; `setup-kind.sh` `KIND_SANDBOX_CLASS:-gvisor`). The microvm class needs nested KVM and is not an option to plan on. Nothing in either repo mentions WSL.
   - Suggestion: add open question 0 ("Does a kagent-harness session start, run a tool and suspend/resume on this host?"), needed by phase 0 day 1. Fallback: run the cluster on a cloud Linux VM (mode (c) in finding 3).

7. **[major] Model API keys: the safe path exists, but the spec doesn't choose it** — §9.1, §10, §11.0.
   - Problem: the live demo mixes harnesses, so it needs at least an OpenAI key (kagent/Codex; `kagent install` defaults to `gpt-5-mini`, `helm/README.md`) and an Anthropic key (Claude). Two of the obvious ways in leak:
     - `make helm-install-provider` puts keys on the helm command line (`Makefile:494-497`). They are visible in `ps` to every process on this multi-session host and end up in helm release Secrets.
     - `kagent install` passes them via `--set-file`, so they also land in the helm release Secret.
     - Separately, kind etcd is unencrypted, and anyone with the kubeconfig can read them.
   - Suggestion:
     - Pre-create the Secrets `kagent-openai` / `kagent-anthropic` from the host secret store, e.g. `ai-sandbox-secret get … | kubectl create secret generic kagent-openai --from-file=OPENAI_API_KEY=/dev/stdin`. Leave `providers.*.apiKey` unset. The chart then references the existing Secret and does not render one (`templates/modelconfig-secret.yaml:6`).
     - Use **dedicated, demo-only provider projects/keys** with hard spend caps. Rotate them after any period of exposure.
     - Never pass keys as make variables or `--set`.
     - The stub model needs no key. Say e2e must not have one in scope.

8. **[major] No cost control beyond the per-root loop guard** — §5.5, §8.4.
   - Problem: the guard bounds a chain, not the deployment. With defaults, one notify entry can open 10 sessions/hour, each root can fan out to 20, and nothing caps the total. A channel left publishing overnight (scenario C, §11.4) is a ~210 sessions/hour worst case per notify entry. Sessions linger for `sessions.idleTtl: 604800s` (7 days, `values.yaml:191`).
   - Suggestion:
     - Add a global `limits.maxProxySessionsPerHour` (e.g. 60) and a global `notify.enabled` kill switch, default `false` outside demo windows.
     - Rely primarily on provider-side budget caps (finding 7).
     - Use cheap models for every agent except the one being showcased.
     - Add a `make demo-pause` that scales `kagent-collab` to 0, which stops all collab traffic, notify included.
     - Log a per-hour proxy-created-session count to `/v1/state`.

9. **[major] Restart and long-run behaviour is unspecified** — §6.5 (only "proxy restarts" is covered).
   - Problem: a host sleep or reboot, `wsl --shutdown`, or a docker restart is likely during a day-plus demo on a laptop. What survives:
     - Docker is enabled at boot, and `kind-registry` has `--restart=always` (`setup-kind.sh`).
     - kind node containers normally come back under their restart policy, and PVCs (collab DB, Postgres 500 Mi PVC `bundled_postgres.yaml:50-58`, RustFS PVC `substrate/charts/substrate/templates/rustfs.yaml:25-34`) live on local-path inside the node's `/var` volume. So data should survive a container restart, and is lost on `kind delete`.
     - Lost: running actors' in-memory state (the session resumes from its last snapshot, if any), every port-forward, the event ring buffer (an empty `/ui` after restart), and any in-flight `a2a_send` polls.
     - WSL2 clock skew after host sleep is a known issue. It breaks JWT `exp`/`nbf`/`iat` checks (§4.1 step 1) and kube certs until the clock resyncs.
     - Local-path does not enforce PVC sizes, so RustFS snapshots and the collab `objects/` directory grow without bound. That is fine for disk here, but it should be known.
   - Suggestion: add a §9.7 "Restart and long-run" table: what survives, what is lost, and how to recover (`make demo-up` idempotent re-run; port-forward units restart themselves). Add JWT clock-skew leeway (e.g. 60 s) to §4.1. Add a phase-0 check: reboot WSL, confirm the cluster, sessions and collab data come back, and record the time.

10. **[major] Coexistence with other workloads on this host** — §9.1.
    - Problem:
      - **kubeconfig hijack.** `kind create cluster` writes `~/.kube/config` and switches current-context. `use-kind-cluster` merges into `~/.kube/config` and sets the default namespace (`Makefile:413-418`). Every other session on this host that runs bare `kubectl`, including k8s-platform work, would then hit the kagent cluster.
      - **Name collisions.** `KIND_CLUSTER_NAME` defaults to `kagent`, and `create-kind-cluster` silently reuses an existing cluster (`setup-kind.sh`, "already exists; skipping"). A second worktree of this repo (this repo already runs multiple Claude sessions) running e2e or `kagent install` would mutate the live demo cluster.
      - **MetalLB pool collisions.** `setup-metallb.sh` computes the same `<subnet>.255.0-231` range for every cluster on the shared `kind` network, so two MetalLB clusters hand out overlapping IPs.
      - **Host memory.** See finding 4. The Claude sessions and the Dolt server are the tenants that suffer under swap.
    - Suggestion:
      - Separate, named clusters: `kagent-demo` (long-lived) and `kagent-e2e` (ephemeral), each with its own `KUBECONFIG` file under the repo or `~/.kube/kagent-*.yaml`. Never use the default kubeconfig.
      - Skip MetalLB (nothing in the spec needs a LoadBalancer), or give each cluster a distinct pool.
      - Label docker objects and document that no one runs `docker system prune` / `kind delete clusters --all` on this host.

11. **[minor] Image pipeline for the proxy and stub model is unstated** — §9.2, §11.0.
    - Problem: the spec never says how `kagent-collab` and the stub model get into the cluster.
    - Suggestion: build with a multi-stage `docker build` (no host Go needed), push to the already-running `localhost:5001` registry (`setup-kind.sh`), and reference `localhost:5001/kagent-collab:<git-sha>` with immutable tags rather than `:latest` + `Always`.
    - Prefer the registry over `kind load`. The proxy and stub are ordinary pods, so either works for them, but **actor images are pulled by atelet** (with `--localhost-registry-replacement=kind-registry:5000`, `Makefile:71,616`), not by the node's containerd. Any demo agent image (e.g. a reviewer image with `git` preinstalled) only works through the registry.
    - Note that a classic `docker build` works without buildx on this host.

12. **[minor] Test driver placement** — §11.0.
    - Problem: the driver calls the controller A2A endpoint and `/v1/events` but runs "somewhere".
    - Suggestion: run it as an in-cluster Job (image via the same registry). That avoids port-forwards, makes e2e reproducible on a cloud VM or in CI, and can't collide with the demo's forwarded ports.

13. **[minor] §9.1 step 3 is redundant on the release path** — `kagent install` already sets `harnesses.enabled: true` and creates the WorkerPool (`go/core/pkg/install/plan.go:111-134`). Keep the line only for direct-helm installs.

14. **[minor] Teardown and reset are undefined** — §6.5, §11.
    - Problem: `make delete-kind-cluster` removes only the cluster. Left behind:
      - the `kind-registry` container (restart=always) and its images,
      - the `kind` network,
      - the buildx builder container (`kagent-builder-v0.23.0`) if the source path was used,
      - kubeconfig entries.
    - Between demo runs there is also no "reset data but keep the cluster".
    - Suggestion: define three targets.
      - `demo-reset`: delete and recreate the collab CRDs (new UIDs, so fresh data per §6.5), wipe the proxy PVC, and delete proxy-created sessions through the controller.
      - `demo-down`: delete the cluster and its kubeconfig file.
      - `demo-purge`: also remove the registry, images and builder.
    - State the expected rebuild time, measured in phase 0. My estimate: 10-20 min on the release path, mostly image pulls of the harness and worker images.

15. **[minor, outside lens] Viewer token and browsers** — §7.6, §12.2. Browser `EventSource` cannot set an `Authorization` header, so `/ui` → `/v1/events` needs the token in a cookie or query string. Pick one; query-string tokens end up in logs and browser history. The UI designer should own this. It also bears on exposure (finding 3).

## Gaps and question menu

1. **Where does the demo live?**
   - Suggested: this host for build and presenter-driven demos (mode (a)). A cloud VM (4-8 vCPU, 32 GiB) for any demo that must stay up unattended for more than a day or be hands-on for remote maintainers.

2. **Who are the demo's users, and how do they authenticate?**
   - Suggested: one presenter identity (`admin@kagent.dev`). Hands-on visitors get read-only `/ui` access only, behind tailnet ACLs. The kagent UI is never published, because it fronts the insecure controller.

3. **Which install path is canonical?**
   - Suggested: `make create-kind-cluster` (kind config + registry) plus the release `kagent` CLI v1.0.1 `install`, with a checked-in config/values file. The from-source path is documented as an alternative.

4. **What are the host prerequisites, and who installs them?**
   - Suggested: kind, inotify ≥ 1024 and optionally Tailscale, all added through ai-sandbox steps with the owner's OK. Go is not needed on the host if images build in Docker.

5. **What is the resource budget?**
   - Suggested: node capped at 14 GiB, WorkerPool capacity 8 CPU / 9 GiB, `runtimeDefaults` 1 CPU / 1 GiB kept, demo `maxSessionsPerRoot` 8. Measured numbers are recorded in phase 0.

6. **What is the global spend ceiling, and who gets alerted?**
   - Suggested: provider project caps (e.g. $50/month per provider), proxy `maxProxySessionsPerHour: 60`, and notify disabled by default.

7. **How do keys enter the cluster?**
   - Suggested: pre-created Secrets from `ai-sandbox-secret`, never via helm values or make variables. Demo-only keys, rotated after exposure windows.

8. **What survives a host sleep, reboot or `wsl --shutdown`, and what is the recovery procedure?**
   - Suggested: a §9.7 table plus an idempotent `make demo-up`, and a phase-0 reboot test.

9. **How long must the demo stay up unattended, and what keeps it alive?**
   - Suggested: systemd user units for port-forwards and an optional health-check timer that runs `demo-up` on failure. Channel retention of 24h is already bounded; set a session cleanup policy shorter than the 7-day `idleTtl` for proxy-created sessions.

10. **How do dev, e2e and demo clusters coexist?**
    - Suggested: distinct cluster names, per-cluster kubeconfig files, no MetalLB, e2e clusters created and deleted per run.

11. **Is gVisor viable on this WSL kernel?**
    - Suggested: open question 0, run on day 1. The fallback is a cloud VM.

12. **What does the RemoteMCPServer/egress path need to reach in-cluster plain-HTTP services, including the stub model's `ModelConfig` base URL?**
    - Suggested: fold this into open questions 2 and 3. The stub model has the same egress question as the proxy.

13. **What is the reset story between rehearsals and the real demo?**
    - Suggested: the `demo-reset` target in finding 14, with its expected runtime.

14. **Where do logs and the decision log go for after-the-fact review, given the ring buffer is lost on restart?**
    - Suggested: `kubectl logs` is enough for the prototype. Optionally tee stdout JSON to a file on the PVC with size rotation.

## Likely tensions with other roles

- **Demo/sales expert:** wants maintainers clicking around live and remotely, plus Claude and Codex harnesses with strong models. I want presenter-driven access, no published UI and cheap models. The compromise is mode (b) for `/ui` only, with one showcase agent on a strong model.
- **Tester/k8s-admin:** wants ephemeral clusters per e2e run and possibly parallel runs. Every extra cluster doubles the baseline (~5-6 GiB) and the inotify pressure on a host with 17 GiB available. Agree on at most one e2e cluster alongside the demo, under distinct names.
- **Kagent expert:** the release-CLI install path versus `make kagent-cli-deploy` from source. Confirm that nothing in the prototype needs unreleased images, and confirm the 8083 port fix.
- **Substrate expert:** gVisor on WSL, WorkerPool capacity limits, snapshot storage growth in RustFS, and what triggers actor suspension (it decides real memory use).
- **Architect:** global rate limits and a notify kill switch add proxy config surface beyond the "target size" in §1. I'd argue they are operational necessities, not features.
- **UI designer:** the viewer-token transport for SSE (finding 15), and whether `/ui` is the only surface exposed beyond the presenter.
- **Agent developer:** a lower `maxSessionsPerRoot` and per-actor memory caps may constrain scenario A fan-out and large-repo clones inside a 1 GiB actor.
