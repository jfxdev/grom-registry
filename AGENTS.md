# Grom agent guide

Read `docs/architecture.md` before making architectural, cross-module,
deployment or application-shell changes. Read
`docs/data-and-disaster-recovery.md` before backup, restore,
persistent-volume recovery, Distribution storage, or garbage-collection
changes. Read `docs/rbac.md` before changing identity, credentials,
authorization, project membership, or registry access.

The platform is implemented.
Keep this file aligned with the code that actually exists.

## Commands

- Generate Go and TypeScript OpenAPI models: `make generate`
- Run backend and frontend checks: `make test`
- Run the backend suite against PostgreSQL: `make test-postgres GROM_TEST_POSTGRES_URL=postgres://...`
- Generate backend and frontend coverage reports: `make test-coverage`
- Run the isolated real-Docker registry, real-ORAS generic-artifact, session-revocation, and restart-preservation journeys: `make test-registry-e2e`
- Run the network-dependent Docker Hub/GHCR pull-through journey: `make test-pull-through-e2e`
- Upgrade a tagged GHCR release to a locally built candidate while preserving SQLite/local-registry state: `make test-release-upgrade-e2e`
- Run the isolated browser-driven administrative first-push journey: `make test-admin-e2e`
- Run the isolated boot, migration, readiness, and API-documentation journey: `make test-boot-acceptance`
- Run the isolated destructive backup/restore journey: `make test-backup-restore-e2e`
- Run the isolated destructive PostgreSQL backup/restore journey: `make test-backup-restore-postgres-e2e`
- Build the clean-checkout production image and smoke-test its public runtime: `make test-production-image-smoke`
- Exercise the low-level offline backup compatibility tool: `make backup BACKUP_DIR=/absolute/path`
- Inspect a backup with the development tool: `make backup-inspect BACKUP_PATH=/absolute/path/to/backup`
- Exercise low-level empty-volume restore: `make restore BACKUP_PATH=/absolute/path/to/backup`
- Build both applications: `make build`
- Build and publish a local Docker image using `.env`: `make image-publish-local`
- Start backend and frontend together: `cp .env.example .env && make dev`
- Start backend and frontend with a local PostgreSQL service: `cp .env.example .env && make dev-postgres`
- Start the full local stack: `cp .env.example .env && make compose-up`
- Start the local stack with PostgreSQL: `make compose-up-postgres`
- Stop the local stack: `make compose-down`
- Fully reset the local stack and delete its data: `make reset-local`
- Backend only: `cd backend && GROM_DEPLOYMENT_PROFILE=development GROM_BOOTSTRAP_ADMIN_PASSWORD=change-this-password go run ./cmd/grom`
- Frontend only: `cd frontend && npm run dev`

Keep the exact Go patch version in `backend/go.mod` and the Dockerfile builder
image aligned. Go 1.26.11 is the current minimum because earlier 1.26 patch
releases are affected by reachable standard-library vulnerabilities in
`net/http`, `net/url`, `net/textproto`, `crypto/tls`, `crypto/x509`,
`encoding/asn1`, and `html/template` fixed between 1.26.6 and 1.26.11. Keep
`github.com/klauspost/compress` at v1.20.2 or later because earlier releases are
affected by `GO-2026-6865`. Keep `github.com/getkin/kin-openapi` at v0.149.0 or
later (spec-loader and `openapi3filter` panics), `github.com/go-chi/chi/v5` at
v5.4.0 or later, and `go.opentelemetry.io/otel` at v1.47.0 or later; otel is
pulled in only by `bun/driver/pgdriver`, which still requires an older release,
so it must stay an explicit requirement in `backend/go.mod`.
`frontend/package.json` `overrides` pin patched transitive versions of
`brace-expansion`, `glob`, `js-yaml`, `minimatch`, `postcss-selector-parser`,
and `source-map-js`. `minimatch` is forced to the 11.x line because no patched
10.x release exists; remove an override only after every consumer resolves a
patched version on its own.
The runtime `grom` account is fixed at UID 100 and GID 101. Keep the Dockerfile,
restored-volume ownership, and backup-agent socket group aligned; changing these
IDs requires an explicit volume-ownership migration. Both runtime stages create
the account before `apk upgrade`: busybox 1.37.0-r32 adds a `klogd` system
account on the next free IDs, which on a bare Alpine 3.24 base are 100/101, so
upgrading or installing first makes `addgroup -g 101` fail. The
`registry-maintenance` stage keeps the `bin/registry` binary from the upstream
`registry:3` image; its Go dependencies, such as `golang.org/x/net`, are only
updated by a newer upstream Distribution image.

`make test-registry-e2e`, `make test-pull-through-e2e`, and `make test-admin-e2e`
require an accessible Docker daemon and Docker Compose. The pull-through journey
also requires access to public Docker Hub and GHCR; keep it separate from the
network-independent registry journey. Each owns only its unique Compose project,
loopback port, temporary Docker credential directories, and exact test image tags;
never replace cleanup with a broad Docker prune. The administrative journey drives
the frontend embedded in the container through Playwright; it disables browser
traces, screenshots, and video because it handles a reveal-once access key.
Keep its scenarios independent and wait for each browser-visible state caused
by a mutation before navigating or starting the next action. In particular,
wait for sign-in to reach the Projects page before invoking another protected
route, and blur/await a generated form value before replacing it in Playwright.
This prevents a navigation from cancelling an in-flight session request or a
slug field from receiving both its generated and test-entered values. Give each
scenario distinct project, account, and credential names; do not rely on state
left by a preceding scenario.
Docker daemon permission failures are reported before startup. Distribution
applies clock-skew tolerance to expired JWTs, so the expiry assertion is bounded
but can take about one minute. Authenticate E2E principals immediately before
their scenario because the shared Docker daemon may cache bearer tokens for one
registry address. The registry journey restarts only the exact isolated Grom and
Distribution services after a pushed fixture; it must prove public state and
blob preservation with a fresh Docker credential directory, and must never
recreate or inspect its volumes directly. It also streams an authenticated OCI
blob upload for longer than the short-lived registry JWT and verifies the
committed blob, so do not introduce body-read or response-write server timeouts
that would terminate long uploads.

The generic-artifact journey in `backend/tests/registrye2e/generic_artifact_e2e_test.go`
drives the real `oras` CLI, installed by `.github/workflows/registry-e2e.yml`
from a checksum-pinned release. It uses `--plain-http` against the loopback
stack and its own `--registry-config` file, never the shared Docker credential
store; keep those two flags on every `oras` invocation. A real `tofu init` is
deliberately not part of this journey: the isolated stack is plain-HTTP loopback
and OpenTofu's OCI client expects HTTPS, so the journey proves the artifact ORAS
publishes and OpenTofu consumes, and the README documents the OpenTofu side
instead. Do not add TLS to the E2E stack just to run OpenTofu.
Keep `oras repo ls` and `oras manifest delete` out of scope: external clients
never receive `delete`, and catalog scope is deliberately dropped because
Distribution's catalog cannot be filtered per token.
The garbage-collection journey must delete and collect a fixture, republish the
same digest under the same tag, prove it is listed and pullable with fresh Docker
credentials, then repeat with a different digest. The maintenance process must
stop its supervised Distribution child before local-storage GC and start a fresh,
ready child afterward; never run the collector concurrently with Distribution or
replace this with Docker-socket process control.
`make test-release-upgrade-e2e` is a separate, non-ruleset release-acceptance
journey: it pulls the image in `GROM_UPGRADE_FROM_IMAGE` (defaulting to
`ghcr.io/jfxdev/grom-registry:1.0.0`) for `GROM_UPGRADE_PLATFORM` (defaulting to
`linux/amd64`), deploys it on fresh SQLite/local-storage volumes,
then upgrades those volumes to a candidate built from the checkout. It must
preserve the administrator, project, Writer access key, repository inventory,
and pushed blobs across the upgrade and a subsequent restart. Keep it outside
the network-independent registry journey and do not mark supported upgrades as
accepted until the tagged-release evidence has passed in CI.
`PostgreSQL Backup Restore E2E` runs the same destructive recovery journey
through the PostgreSQL Compose overlay. Its first CI run passed in PR #33, so
PostgreSQL with local Distribution storage is supported for one active Grom
instance. Keep its status check required by the `main` branch ruleset; this
does not add S3, multi-instance, or a PostgreSQL upgrade path from a release
that did not advertise PostgreSQL.
The mandatory GitHub status checks are `Backend Tests`, `PostgreSQL Tests`,
`Frontend Tests`, `Go Lint`, `Go Vulnerability Check`, `Registry E2E (Docker)`,
`Admin Journey E2E (Docker)`, `Boot Acceptance E2E (Docker)`,
`Backup Restore E2E`, `PostgreSQL Backup Restore E2E`, and
`Production Image Smoke (Docker)`, and `OpenAPI Compatibility`, defined under
`.github/workflows`. Keep these job names stable and require all twelve in the
`main` branch ruleset; the workflows also handle merge queues through
`merge_group`. Keep govulncheck's output in `text` mode because its JSON and
SARIF modes do not fail the job when vulnerabilities are found.
Every workflow pins `runs-on: ubuntu-24.04` instead of `ubuntu-latest`. On
ubuntu-26.04 Playwright cannot install Chromium, and Docker's containerd image
store changes push denial messages and index-based storage accounting that the
registry E2E asserts. Move to a newer runner only in a dedicated change that
adapts those journeys.
`.github/workflows/codeql.yml` scans Go and JavaScript/TypeScript separately
with CodeQL on pull requests, `main`, merge queues, and a weekly schedule. It
must retain `security-events: write`, scan both languages, and use a manual Go
build from `backend`; its two matrix jobs are advisory until an explicit branch
ruleset change makes them required.
`Production Image Smoke (Docker)` builds the root Dockerfile from a clean
checkout, verifies the final image declares the non-root `grom` user, and
checks health, readiness, API documentation, the registry bearer challenge,
that `/mcp` rejects an unauthenticated request with a bearer challenge, and that
the public listener answers `/metrics` with 404 while the in-container metrics
listener refuses a scrape without its bearer token and serves one with it,
through an isolated public Compose stack.
`.github/workflows/release.yml` runs through manual dispatch for a manually
created stable `vMAJOR.MINOR.PATCH` draft GitHub Release. It publishes the
application image and the dedicated
`grom-registry-maintenance:vMAJOR.MINOR.PATCH` image to GHCR, then uploads both
digest references, SPDX SBOMs, Trivy reports, and checksums to that draft.
Publication remains a separate manual action after the upload, so all assets
are attached before an immutable release is published. The workflow never
creates or publishes a GitHub Release. It uses the repository
`GITHUB_TOKEN`; do not replace it with a long-lived registry credential or make
a mutable image tag the canonical deployment reference. Install Trivy through
the direct, retrying GitHub Releases download with its pinned SHA-256, keeping
`skip-setup-trivy` enabled so scans do not use the failure-prone
`get.trivy.dev` installer path.
`OpenAPI Compatibility` uses a commit-pinned `oasdiff` action to compare a
pull request or merge-queue revision with its `main` baseline and fails on
potential or definite breaking changes. It does not upload the API contract.
The release workflow repeats the check against the immediately preceding stable
tag; `v1.0.0` deliberately establishes the first compatibility baseline, while
all later stable releases must compare successfully before their assets are
uploaded.
The `Backend Tests` and `Frontend Tests` jobs upload separate `backend` and
`frontend` coverage and JUnit test-result reports to Codecov. They require the
repository Actions secret `CODECOV_TOKEN`; never commit or log its plaintext
value. `codecov.yml` requires at least 70% patch coverage with 1% tolerance and
excludes only generated OpenAPI code and static frontend assets; do not lower
the target or broaden exclusions to hide untested production code.

Do not edit generated files under `backend/internal/generated/openapi` or `frontend/src/shared/api/generated`.

The installed backup interface is the administrator web UI. Disaster
recovery uses the `recovery` mode of the same Grom image and its local web UI.
Never make a source checkout, `make`, a host shell script, or Docker-socket
access a requirement of the product flow. The backup agent must remain
network-isolated, read source volumes only, and communicate with Grom only over
its dedicated Unix socket. Backup quiescence must drain and block management
mutations, token exchanges, and registry traffic; Distribution upload purging
must remain disabled for this profile. Recovery must remain loopback-only by
default and must refuse non-empty target volumes.
Backup listings use stable cursor pagination with exactly five recovery points
per page. Local snapshot deletion is administrator-only, requires UI
confirmation, resolves only a validated backup UUID, and must remain serialized
against creation and download. Deleting a local snapshot must never affect an
already downloaded bundle.

Prometheus metrics live in `backend/internal/platform/telemetry` and are served
only by the dedicated listener in `cmd/grom` (`GROM_METRICS_ENABLED`,
`GROM_METRICS_ADDRESS`), never by the public router, which must keep answering
`/metrics` with a JSON 404. Configuration is environment-only.
`GROM_METRICS_AUTH_TOKEN` or `GROM_METRICS_AUTH_TOKEN_FILE` (never both) sets a
static scrape bearer token. The `strict` profile must refuse metrics without
one, and the other metrics variables are rejected while metrics are disabled.
Keep only the token's SHA-256 digest, from configuration onward
(`MetricsConfig.AuthTokenDigest`), and compare it in constant time. Stat the
token file and reject non-regular files before opening it.
Never log it, return it, persist it, or include it in backups. Never put file
contents in configuration errors. Keep label values bounded: closed enums
normalised in the telemetry package. On request metrics, a `project` label
comes only from `TokenService.GrantedProject` (a verified JWT grant for that
exact repository), capped at `MaxMetricsProjectLabels`. On accounted storage it
comes from existing project slugs, with the top `MaxMetricsProjectLabels` by
size and the rest summed into `_other`. Never add tag, digest,
token, username, address, or path labels. A scrape must not query the
database, Distribution, or storage. Read migration state once at startup and
pool state from `sql.DBStats`. Storage gauges come only from the background
`RunStorageRefresh` (`GROM_METRICS_STORAGE_INTERVAL`, at least one minute). It
must hold a `maintenance.Controller.Enter` admission for the whole
measurement, so backup and garbage collection drain it rather than overlap
it. It is skipped when admission is refused. It must stay bounded by
`MetricsStorageMeasureTimeout`, below the two-minute drain. It must not emit a
gauge before its first successful measurement: never report an unmeasured
value as zero. Export only `ready` accounted snapshots and fail the refresh on
an `unavailable` read. The `/v2` instrumentation stays inside
`maintenanceGate`, records only after the request completes (in a `defer`, so
an `http.ErrAbortHandler` abort is counted as `canceled` and still re-panics),
attributes with the token as of the request's start time, counts bytes
without buffering, and keeps `Flush` and `Unwrap` on its response writer. A
streaming test guards this. Domain and application packages must not import
Prometheus; they report through optional callbacks or narrow interfaces such
as `TokenService.SetScopeDecisionObserver`, `registryapp.OperationMetrics`, and
`automation.GarbageCollectionMetrics`. Keep their outcome constants identical
to the telemetry labels; `cmd/grom/metrics_test.go` checks this. Report a
lifecycle run, deletion, or collection once, after its final status is known. Keep `github.com/prometheus/client_golang`
pinned and covered by `govulncheck`.

Installation diagnostics stay administrator-only, read-only, and uncached. They
must perform fresh, independent checks per request so one unavailable component
does not hide the others. Expose only safe status metadata: never return raw
errors, connection strings, paths, credentials, certificates, or signing-key
material. Physical registry storage remains used regular-file bytes only; free
or total capacity belongs to host/provider monitoring.

## Architecture

- Backend: Go with pragmatic DDD and vertical bounded contexts under `backend/internal`.
- Contexts: Identity, Projects, Registry, and Audit.
- Domain packages must not depend on Bun, HTTP frameworks, generated transport types, or another context's infrastructure.
- Repository interfaces express domain capabilities; Bun implementations live under the owning context's `infrastructure/persistence/bun`.
- Cross-context behavior uses narrow application interfaces, never direct access to another context's tables.
- Fundamental cross-context structs belong in `backend/internal/foundation`.
- Stable named backend constants belong in `backend/internal/constants`, split into concern-specific files.
- Do not create a generic repository, generic `utils` package, or abstraction without current behavior requiring it.

## Database and migrations

- SQLite and PostgreSQL are supported through Bun.
- Shared models and queries must remain portable between both databases.
- Pending, reviewed migrations run automatically during boot before HTTP readiness.
- Do not use ORM `AutoMigrate` or model-driven runtime schema diffing.
- A migration failure must fail startup.
- Test repository and migration changes against both SQLite and PostgreSQL.
- Test every migration with a minimal pre-migration table in both engines. A
  PostgreSQL test may skip only when `GROM_TEST_POSTGRES_URL` is absent; use a
  single connection and temporary tables when the migration names fixed tables
  or indexes, so it neither collides with nor mutates shared test state.
  The `PostgreSQL Tests` CI job provisions this database and sets the URL so
  these checks cannot be skipped in CI.

## HTTP and OpenAPI

- `backend/api/openapi.yaml` is the source of truth for `/api/v1/*` and `/auth/token`.
- Change the OpenAPI contract before implementing an endpoint change.
- Generated Go transport code belongs in `backend/internal/generated/openapi`.
- Generated frontend API code belongs in `frontend/src/shared/api/generated`.
- Never edit generated files manually.
- Request schemas must reject retired and unknown properties with
  `additionalProperties: false` when their fields are closed. Keep the handler
  decoder equally strict, regenerate types, and test the rejection.
- Domain entities must not be generated from or coupled to OpenAPI transport schemas.
- CI must validate the contract, generated-code freshness, implementation compatibility, and frontend types.
- OpenAPI 3.0.x is intentional while `oapi-codegen` stable generation targets that version.
- `/mcp` follows the Model Context Protocol, not OpenAPI, like `/v2/*`; the
  route-contract test exempts it explicitly.
- Authentication failure limiting is bounded and in-process; do not add Redis
  for this single-instance MVP.
- Never restore unconditional real-IP middleware. Forwarded client addresses
  are trusted only when the immediate peer matches `GROM_TRUSTED_PROXIES`.
- Cookie-authenticated state changes require an allowed `Origin`; requests with
  a session cookie and no `Origin` are rejected.
- Non-local `GROM_PUBLIC_URL` values require HTTPS and
  `GROM_SECURE_COOKIES=true`.
- `GROM_DEPLOYMENT_PROFILE` defaults to `strict`; local development must set
  `development` explicitly. Private-LAN HTTP is accepted only in `permissive`
  with `GROM_ALLOW_INSECURE_PRIVATE_HTTP=true` and always produces operator and
  UI warnings.

## Frontend

- Use Vue 3, TypeScript, Vite, Vue Router, shadcn-vue, and feature-oriented modules.
- TanStack Query owns server state; Pinia is only for genuinely shared client state.
- shadcn-vue primitives belong in `frontend/src/shared/components/ui`.
- Product-specific icons and logos belong in `frontend/src/assets/icons` and `frontend/src/assets/logos`; prefer Lucide for generic interface icons.
- Files under `frontend/src/assets/raw` are source material and must not be imported by production UI code.
- Buttons use relief and press travel through transforms; decorative crystals are never placed inside buttons.
- Frontend-wide constants belong in `frontend/src/shared/constants`.
- Server-owned roles, statuses, actions, and enum values come from generated OpenAPI types; do not duplicate them manually.
- Keep strict TypeScript and cover critical flows with Vitest/Vue Testing Library and Playwright.
- For focus-managed components, test the actual focused element and its
  restoration path (for example Escape from a dropdown item returning focus to
  its trigger), not only whether markup disappears.

## Product constraints

- CNCF Distribution remains the unmodified OCI/Docker registry engine.
- Grom is the only public entry point; the Distribution port stays private.
- The first repository path segment is the immutable project authorization boundary.
- Only administrators create projects. In a standard project, when a Writer or Admin registry principal requests push scope, Grom idempotently creates a missing empty logical repository and grants push in the same token so the first push can succeed. Pull never creates repositories through the token flow. Existing Distribution repositories are reconciled as active repositories without policies.
- Docker Hub and GHCR pull-through projects are read-only for all external principals. An authorized manifest pull may synchronously import the full OCI image or index into private Distribution storage and create its logical repository with `pull_through` origin. Preserve media types and digests, serialize duplicate imports, serve an existing local tag when upstream refresh fails, and never add TTL-based or automatic retention. Optional upstream credentials come only from paired deployment environment variables and must never enter API responses, logs, audit metadata, or backups. Register the logical repository only after content exists locally, never delete it to compensate for a failed audit write (a concurrent pull may already have observed manifests into it), keep the import concurrency bound and the in-flight-import project deletion guard, and detect missing inventory by querying it rather than remembering failures in memory.
- Only administrators delete projects. Project deletion is allowed only when no logical repositories remain; never orphan Distribution content or erase repository inventory through project deletion.
- Repository archival blocks future pushes but preserves pull access and OCI content. Removing an archived logical repository must verify both empty live inventory and absence from Distribution's catalog; it never deletes OCI content and must be audited.
- Repository behavior policies are isolated through their owning repository and project. Global policy presets are read-only form recommendations and never inherited runtime rules.
- Repository policy sets are replaceable by project administrators under the repository's optimistic `policyVersion`; never silently overwrite a stale policy set.
- External registry clients never receive `delete`. Manual artifact deletion resolves and deletes a manifest by digest through the authenticated control plane; blob garbage collection remains a separate operation, run by an administrator or by the opt-in scheduled collection.
- Retention policy configuration supports an inventory-backed dry-run, an explicit, audited manual execution, and opt-in scheduled execution. Selecting retention never deletes content by itself: unattended deletion needs both `GROM_SCHEDULED_RETENTION_ENABLED=true` for the installation and the repository's `retentionSchedule.enabled`, which is stored with the policy set under the same `policyVersion` and defaults off, including on legacy repositories.
- Scheduled maintenance lives in `backend/internal/platform/automation`: a plain one-minute ticker inside the Grom process, not a job framework. Each job (`retention:<repositoryID>` and `garbage_collection`) is claimed once per maintenance window through a conditional update of its `automation_jobs` row, so a restart or a second replica never repeats it; rows left `running` at boot become `interrupted`. A scheduled retention run takes the same per-repository gate and `lifecycle_locks` row as a manual run, creates a fresh reconciled preview as the system principal (`system`/`grom`), deletes at most the smaller of the repository and installation limits, oldest eligible first, and leaves the rest for a later window. It goes through the same `execute` path as a manual run, so revalidation, protections, referrer blocking, per-digest results, and audit stay identical; the run and its audit carry `trigger: scheduled` and the window. It does not run, and retries later in the window, when backup or garbage-collection maintenance is active, another lifecycle run holds the lock, or the policy version changes between evaluation and execution. Never let it bypass `LifecycleService.execute` or delete without a fresh preview.
- Scheduled garbage collection uses the same `automation.GarbageCollector` as the administrator button (bounded drain, maintenance agent, audit, `garbage_collection_runs` history). It waits until every due retention job of the window has finished and no lifecycle lock is held, skips when no manifest was deleted since the last completed collection, and requires `GROM_REGISTRY_MAINTENANCE_SOCKET`; startup fails when `GROM_SCHEDULED_GC_ENABLED=true` without it. Keep it inside the window and never run it while a backup, restore, or other maintenance is active.
- Lifecycle execution must reconcile with Distribution, revalidate every candidate immediately before deletion, and skip changed content. Saved previews bind to the current evaluator and policy versions and record the exact child digest set. A live index child cannot be selected independently, and an active untagged grace period prevents its inclusion in index deletion. Share the per-repository policy gate between lifecycle execution and both policy write paths for the single active Grom process. Read the repository's policies and policy version from the same database snapshot.
- OCI subject/referrer relationships are inventoried and block lifecycle deletion in the current implementation. Do not add cascade deletion without an explicit policy and roadmap decision.
- Deleting an image index may additionally delete only its untagged child manifests proven unreferenced by another live index, tag, or OCI referrer. Keep this distinct from forbidden OCI subject/referrer cascade deletion, expose the exact child set in the preview, and revalidate every digest before deletion.
- Manual artifact deletion also blocks subjects with referrers and referrer artifacts. It must persist the operation, update inventory, and audit the outcome; do not bypass the application service from an HTTP handler.
- Lifecycle manifest deletion and Distribution blob garbage collection remain separate operations; scheduling only orders them inside the same window.
- Grom is a generic OCI registry, not only a container registry. OpenTofu
  modules, Helm charts, SBOMs, signatures, and arbitrary ORAS artifacts are
  supported first-class content. The `/v2/*` gateway must stay a transparent
  stream with no method allowlist, media-type check, or body size limit, and
  `deploy/distribution/config.yml` must not gain a manifest `validation` block
  that would reject arbitrary artifact types.
- `RepositoryProfile` and `ArtifactKind` are closed enums. No stable release
  exists yet, so their values are still free to change; once the first tag ships
  they are frozen, and adding or renaming a value becomes a breaking change
  under the compatibility policy. Until then, a contract change to these enums
  needs a `.github/oasdiff-warn-ignore.txt` entry because `OpenAPI
  Compatibility` compares against `main`, not against a release.
- Profiles cover container images, OpenTofu modules, Helm charts, WebAssembly,
  and SBOMs; anything else is `generic_oci` with its exact type in the
  per-manifest `artifactType` and `observedKind`. Add a profile only for a
  family a user would organise a repository around, and keep the profile and
  kind names identical where one kind covers the whole family. WebAssembly
  modules and components deliberately share one `wasm` kind: Grom does not read
  the binary and the media types do not reliably separate them.
- The classifier matches both `opentofu` and `terraform` in artifact and media
  types. OpenTofu is the product language and the enum value is
  `opentofu_module`, but terraform-named artifact types such as
  `application/vnd.cncf.oras.terraform.module.v1` exist in the wild and must
  keep classifying as module packages.
- Repository profiles are inferred passively from tagged primary OCI manifests. Referrers such as SBOMs and signatures never change the repository profile. Neither do sigstore's tag-based fallback artifacts (`sha256-<digest>.sig`, `.att`, `.sbom`), which are tagged primary manifests describing other content; `IsFallbackSignatureTag` excludes them from profile voting.
- Passive profile inference must not enable policies or reject pushes. Conflicting specific primary types produce the `mixed` profile with `profileNeedsReview=true`. `mixed` stays absorbing for a single push; only a full inventory reconciliation may reset and recompute it, which is the supported escape from `mixed`.
- Every leaf manifest records one self-referencing platform row so generic
  artifacts report a content size. Operating system and architecture are read
  from the image config blob only for container images; keep them empty for
  other artifacts rather than inventing a platform, and keep the UI's OS/ARCH
  column conditional on a real platform being present.
- Registry token scopes accept both the repeated-parameter form Docker sends and
  the single space-delimited parameter oras-go sends. Keep both working;
  dropping the space-delimited form silently strips `push` and loses every scope
  after the first.
- Registry clients use API tokens, never web passwords.
- `/mcp` exposes metadata and repository retention configuration to agents. It authenticates only an
  existing access key (service-account key or Viewer profile token) as
  `Authorization: Bearer`, never a web session, shares the `/auth/token`
  failure limiter, audits failures as `identity.registry_auth_failed` with
  `channel: mcp`, and is drained by backup quiescence for credential last use
  and policy changes. Only `replace_retention_config` writes business state.
  It requires a service-account key issued with the separate
  `lifecycleConfig: true` grant, plus current project Admin membership. The
  grant combines with `access: registry` or `access: metadata` and never
  changes the key's `/auth/token` behaviour: metadata keys stay refused and
  registry keys keep exactly their role-based pull/push. It uses an additive
  field rather than expanding the closed access enum, and defaults off on
  legacy keys. The `api_tokens.lifecycle_config` CHECK allows it only on
  service-account keys.
  Commit grant issuance and the issuing administrator's audit event together
  before revealing the credential.
  Commit the repository-wide version check, editable retention replacement,
  and audit together. Preserve retention rules that also exclude tags from
  lifecycle and all other policies. The optional `schedule` argument of
  `replace_retention_config` and `simulate_retention` reads and writes the
  repository's opt-in scheduled-retention setting under the same version;
  omitting it keeps the saved value so older clients behave as before. No
  destructive or administrative tools: the agent never triggers a run.
  Visibility is explicit membership only (`systemAdmin=false`); retention
  configuration, simulation, lifecycle and deletion history require project
  Admin. Simulation uses recorded inventory and the shared evaluator, without
  creating a stored preview or reconciling Distribution. Tools in
  `backend/internal/mcp` call application services through narrow interfaces
  and return transfer types scoped to each tool. Hidden and missing
  projects must produce identical errors, and service error text is logged,
  never returned. Inside that package the SDK is imported as `mcpsdk`. Keep
  the SDK version pinned and keep `Stateless`, `JSONResponse`, the 1 MiB body
  limit, and `DisableLocalhostProtection` (its loopback Host check breaks a
  same-host reverse proxy; the bearer key and Origin guard cover rebinding).
  Unknown `/mcp/*` and `/.well-known/*` paths return JSON 404, not the SPA,
  because MCP clients probe for OAuth metadata there.
  Tool names, arguments, and structured output fields are a public contract per
  the README compatibility policy; `TestToolsAreExactlyTheMetadataAndRetentionConfigurationSet`
  pins the tool list.
- Access-key Argon2id verification is cached in process for 60 seconds and at
  most 1,024 keys, bound to the stored hash and keyed by token ID, holding only
  a SHA-256 digest of the secret. The token row and owner must still be read on
  every request so revocation, expiry, and disabled owners apply immediately;
  never cache the authentication result itself, and never extend the cache to
  web sessions or passwords.
- Bootstrap creates the only initially defined administrator. The sign-in
  form must never prefill an email or password. Every
  later user is created as a regular user with a reveal-once registration link
  to choose an initial password and remains disabled until the link is consumed;
  only an active administrator may promote a user to administrator. The account
  and registration token must be created atomically;
  registration tokens may enable pending users, while password-reset tokens
  must not re-enable disabled users.
- User password changes require the current password. Administrator resets use
  a system-generated reveal-once magic URL whose token is hashed, expires after
  30 minutes, and is carried in the URL fragment. Completing the reset revokes
  the target user's sessions. Authenticated users cannot access or consume reset
  links; they must change the password from their profile or sign out first.
  Never log or persist the plaintext reset token. Optional SMTP supports only
  certificate-validated STARTTLS or implicit TLS. When SMTP accepts an
  administrator-created reset, do not expose the URL to that administrator; on
  disabled or failed delivery, return the same new reveal-once link as a manual
  fallback. SMTP credentials, reset URLs, tokens, email bodies, and recipients
  must never enter logs or audit metadata. Registration links remain manual
  unless an explicit product decision changes that scope.
- OpenID Connect sign-in is optional, configured only by `GROM_OIDC_*`
  environment variables, and creates the same web session as a password
  login; it never authenticates `/auth/token` or `/mcp`. Keep authorization
  code + PKCE S256 + nonce (stored only as a digest), a single-use state
  stored only as a hash and bound
  to the `grom_oidc` HttpOnly cookie (Path `/auth/oidc`, also stored only as a
  hash), the shared login failure limiter, and backup quiescence on
  `/auth/oidc/*`. Redirect targets must stay same-origin paths. Match identities
  by issuer and subject; link by email only when the provider marks it
  verified, and keep the explicit profile link bound to the session user who
  started it so administrators can always link. Never auto-create users unless
  `GROM_OIDC_AUTO_CREATE_USERS=true`, never reactivate a disabled user, and
  refuse to unlink an account that has no password. The client secret,
  codes, tokens, state, and nonce never enter logs, audit metadata, API
  responses, the database, or backups; provider errors are reduced to a
  category and HTTP status in `identity/infrastructure/oidc` because provider
  response text can echo the code. Discovery stays lazy so an unreachable
  provider never blocks startup.
- OIDC group mappings are administrator-only and map a group to the
  administrator role, the Viewer role, or one project role. They are applied on
  every sign-in and re-applied to every linked user's stored groups when a
  mapping changes. Grants carry `users.system_role_source` or
  `project_memberships.source`; sync may change or revoke only `oidc_group`
  grants, never `manual` ones, and must never demote the last active
  administrator. A manual role change or promotion converts a grant to
  `manual`. Identity applies project grants only through the Projects
  application service, and project deletion deletes its mappings. Every link
  change and group sync runs under `OIDCService.syncMu` and re-reads the link
  and groups inside it (single active instance; PostgreSQL advisory locks
  also serialize mapping inserts and per-principal membership syncs). A
  mapping change syncs linked users first and commits only on success,
  otherwise it reverts and returns `503 oidc_sync_incomplete`; unlink revokes
  before deleting the link. Audit every committed effect, including those
  before a failure, and only membership changes that affected a row.
- API tokens are normally credentials owned by service accounts. The sole exception is a Viewer's profile-scoped, reveal-once registry token: it is revocable by that Viewer and must always grant only `pull` from projects with explicit membership. It must never grant `push` or `delete`, even if the Viewer has a Writer or Admin project membership. Do not add tokens for other user roles or a global user-token page.
- A service account may have at most three active access keys. Keep enforcement
  and the paginated list's active/max counts server-authoritative; the UI must
  never infer the limit from only the current history page.
- Avoid Redis, message brokers, dependency-injection frameworks, and background-job frameworks in the MVP.

## Required documentation maintenance

- Update `docs/architecture.md` when architectural types, ownership,
  relationships, paths, modules, routes, repositories, entry points, or
  supported platform behavior changes.
- Update `docs/rbac.md` when principals, credentials, roles, permissions, or
  authorization behavior changes.
- Update `docs/data-and-disaster-recovery.md` when backup, recovery,
  Distribution-storage measurement, storage accounting, or garbage collection
  changes.
- Update this `AGENTS.md` whenever future agents need a new command, constraint, generated-file rule, workflow, pitfall, or compatibility note.
- Remove stale instructions instead of appending contradictory guidance.
- Every structural change must explicitly assess whether these three documents
  and this file need updates.
