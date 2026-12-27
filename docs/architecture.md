# Grom platform architecture

## Overview

Grom is a self-hosted OCI registry platform. It provides the control plane, web
interface, and public gateway. CNCF Distribution runs unchanged behind it,
privately, and remains the source of truth for manifests, tags, blobs, uploads,
and OCI storage. Grom does not store OCI payloads or reimplement the Docker
Registry protocol.

The supported deployment is one active Grom instance, using SQLite by default or
PostgreSQL, local Distribution storage, and push and pull of both Docker images
and generic OCI artifacts. Grom is the only public entry point.

~~~mermaid
flowchart LR
  Browser["Browser"] --> Grom["Grom: UI, API, authentication, and gateway"]
  Client["OCI client: Docker, ORAS, Helm"] --> Grom
  Grom --> DB[("SQLite or PostgreSQL")]
  Grom --> Distribution["Private CNCF Distribution"]
  Distribution --> Storage[("Local OCI storage")]
  Grom --> Backup["Backup agent over a Unix socket"]
  Backup --> Recovery["Recovery bundles"]
~~~

## Runtime components

| Component | Responsibility |
|---|---|
| Grom | Serves the embedded Vue interface, management API, sessions, optional OpenID Connect sign-in at /auth/oidc/*, /auth/token, the streaming /v2/* gateway, /mcp metadata and retention configuration, live administrator installation diagnostics, optional password-reset SMTP delivery, and optional Prometheus metrics on a separate listener. |
| CNCF Distribution | Implements the OCI distribution protocol, including the OCI 1.1 referrers API, and persists OCI content. |
| SQLite or PostgreSQL | Stores control-plane data and audit history; migrations run before readiness. |
| Backup agent | Creates and provides recovery points with no network, public ports, or Docker socket. |
| Recovery UI | A separate mode of the same image, limited to loopback, which restores only empty volumes. |

/healthz reports process health and /readyz reports readiness. A failed migration
prevents startup. Administrators can use Installation diagnostics for fresh,
component-level checks after a process is running; it does not replace readiness
or expose startup-failure details.

## Metrics

With `GROM_METRICS_ENABLED=true`, the main process opens a second HTTP listener
(`GROM_METRICS_ADDRESS`, default `:9464`) that serves only `GET`/`HEAD
/metrics`. The public router never serves metrics and answers `/metrics` with
a JSON 404. The scrape listener sits outside the public middleware chain, so
it is not subject to the Origin guard, access logging, or backup quiescence.

`backend/internal/platform/telemetry` owns a dedicated Prometheus registry,
the metric definitions, label normalisation, and the scrape handler. Other
packages record through nil-safe methods, so a disabled installation runs the
same code paths. Domain and application packages do not import Prometheus.
The registry `TokenService` reports scope decisions through an optional
callback, and the HTTP layer instruments the gateway, token exchange,
authentication failures, the failure limiters, and maintenance rejections.

The `/v2/*` instrumentation wraps the gateway inside `maintenanceGate`. It
counts bytes as they pass through the request and response streams. It
forwards flushes and exposes `Unwrap`, so the reverse proxy's immediate flush
still works. It records only after the request completes and never delays
the start of a transfer. Recording is deferred, so a transfer that the reverse
proxy aborts with `http.ErrAbortHandler` is still counted, as `canceled`, and
the panic keeps propagating. Only after completion does it attribute the
request to a project, through `TokenService.GrantedProject`. That method
verifies the bearer JWT as of the request's start time and requires a grant for
that exact repository. A transfer that outlives the token keeps its
attribution. Arbitrary paths therefore
never become labels, and at most 1,000 distinct project labels exist per
process.

Application services report operations through narrow, optional interfaces:
`registryapp.OperationMetrics` for lifecycle runs, manual artifact deletions,
and pull-through resolutions and imports, and
`automation.GarbageCollectionMetrics` for every garbage-collection outcome,
including `busy` and `not_started`. `cmd/grom` sets them only when metrics are
enabled. Their outcome constants must match the telemetry labels, and a test in
`cmd/grom` checks that they do. Artifact-level pulls and pushes come from the
`/v2` instrumentation: a manifest `GET` is a pull and a manifest `PUT` is a
push.

Storage gauges come from `telemetry.RunStorageRefresh`, a goroutine started in
`cmd/grom`. It runs every `GROM_METRICS_STORAGE_INTERVAL` (default 15 minutes,
minimum one minute). Physical usage comes from the registry maintenance agent.
Accounted usage is read from the stored per-project snapshots through the
Projects and Registry application services. Only `ready` snapshots are
exported; an `unavailable` read fails the refresh. Each refresh takes a
maintenance admission through `maintenance.Controller.Enter`, like a request,
and holds it until both measurements finish. It is skipped while a backup or
garbage collection is active, and maintenance that starts meanwhile drains it.
A refresh is limited to one minute (`MetricsStorageMeasureTimeout`), well
inside the two-minute drain. The agent stops its walk when the request is
canceled. After a failure or skip, the next attempt comes within a minute. A completed garbage
collection also updates the physical value. Gauges are not emitted until they
have been measured.

A scrape reads only memory. Database pool statistics come from `sql.DBStats`,
and the migration state is read once after startup migrations. When
`GROM_METRICS_AUTH_TOKEN` or `GROM_METRICS_AUTH_TOKEN_FILE` is set,
configuration loading keeps only the token's SHA-256 digest. The handler
compares the presented token's digest with it in constant time. The token file
must be a regular file and is checked before it is opened, so a FIFO cannot
block startup. The
`strict` profile requires a token.

## Domain boundaries

The Go backend uses pragmatic bounded contexts. A context never reads another
context's tables directly; cross-context work goes through narrow application
interfaces.

| Context | Owns | Does not own |
|---|---|---|
| Identity | Users, registration and reset links, sessions, OpenID Connect identities, login attempts, and group mappings, service accounts, and credentials. | Project authorization; it applies project grants of group mappings only through the Projects application service. |
| Projects | Projects, memberships, and Reader, Writer, and Admin roles. | Credential verification. |
| Registry | Logical repositories, policies, JWT grants, inventory, safe deletion, retention, and the /v2 gateway. | Blobs, uploads, and OCI protocol implementation. |
| Audit | Immutable records of sensitive actions. | Business state and an audit UI. |

Shared foundation types live in backend/internal/foundation/: ID, PrincipalRef,
PageRequest, PageResult, PageCursor, Timestamps, FieldError, and AppError.
Stable backend constants live in backend/internal/constants/.

Domain entities do not depend on Bun, HTTP, generated OpenAPI types, or another
context's infrastructure. Repository interfaces represent domain capabilities;
Bun implementations live in the owning context.

## Functional model

| Area | Current entities and behaviour |
|---|---|
| Identity | User, Session, PasswordReset, OIDCIdentity, OIDCLoginAttempt, OIDCGroupMapping, ServiceAccount, APIToken, and ViewerRegistryToken. Secrets are shown only when created and stored as hashes. |
| Projects | Project, Membership (with a `manual` or `oidc_group` source), ProjectSlug, ProjectRole, and AccessDecision. The immutable slug is the OCI authorization boundary; a project is standard or a read-only pull-through mirror of Docker Hub or GHCR. |
| Registry | Repository, Policy, ManifestInventory, ArtifactDeletion, LifecyclePreview, LifecycleRun, and logical-usage snapshots. A repository belongs to one project. |
| Audit | AuditEvent, AuditAction, and AuditResource. Events never contain secrets. |

## Registry flow

1. A client reaches /v2/ through Grom and receives Distribution's Bearer
   challenge.
2. It calls /auth/token with a service-account username and access key. Web
   passwords never authenticate registry clients.
3. Grom validates the key, owner, expiry, and revocation. It maps the first
   segment of each requested scope to a project and intersects requested actions
   with the principal's current membership.
4. Grom signs a short-lived JWT containing only allowed actions. Distribution
   validates it and performs the OCI operation.

The gateway streams uploads without buffering. Tagged manifest PUT requests pass
through repository policies, and successful pushes attempt an inventory
observation. Digest-addressed PUT requests do not mutate tags, so they do not
pass through tag-mutation rules.

A Writer or Admin can create a missing logical repository idempotently on the
first push in a standard project. Ordinary pulls, Readers, and nonexistent
projects never create projects or repositories through the token flow. External
clients never receive the OCI delete action.

In a pull-through project, an authorized manifest GET or HEAD resolves the local
reference first. A missing manifest, or a tag whose upstream digest changed, is
copied synchronously from the configured Docker Hub or GHCR upstream into private
Distribution storage before the client request continues. Docker Hub's unqualified
image names map to the `library` namespace. Concurrent imports of one reference
are serialized per resolved digest, so a caller that sees a newer digest never
joins an older import, while pulls by digest remain immutable. The shared import
is detached from the first caller's cancellation, bounded by a 15-minute
timeout, and uses an internal token whose lifetime covers that timeout. At most
`GROM_PULL_THROUGH_MAX_CONCURRENT_IMPORTS` copies (default 4) run at once; others
wait for a slot within the timeout. While a project has an import in flight, the
project deletion guard treats it as non-empty. The logical repository is written
only after content exists locally, so a missing upstream image never leaves an
empty repository. If its creation audit write fails, the row is kept and the
pending event is retried by later pulls; the retry lives in memory, so a restart
drops it. Each pull of local content checks the inventory for the manifest under
that tag or digest and observes it when absent, so a failed observation recovers
on the next pull, including after a restart. An archived pull-through repository
serves only cached content and never contacts the upstream. If an upstream refresh
fails and the tag already exists locally, Grom serves the local copy. Imported
content and its logical repository persist without pull-through TTL or automatic
expiry; existing backup and recovery include both. Optional upstream credentials
are deployment environment variables only and are never persisted or exposed.

## MCP endpoint

`/mcp` is a stateless Model Context Protocol endpoint (Streamable HTTP with JSON
responses, built on the official Go SDK) for agents that need registry
metadata and configure retention without a browser. Every JSON-RPC POST carries an access key
as `Authorization: Bearer grm_…`: a service-account key or a Viewer's profile
registry token. The HTTP layer authenticates it through Identity, shares the
`/auth/token` failure limiter, and attaches the principal; it never reads the
web session cookie. GET and DELETE return 405 because no session or stream is
kept.

Service-account keys carry an access level. `registry` keys authenticate both
`/auth/token` and `/mcp`; `metadata` keys authenticate `/mcp` only, and
Identity refuses them for the registry token exchange regardless of project
role. An administrator can issue a `registry` or `metadata` key with the
separate, immutable `lifecycleConfig` grant, which never changes the key's
registry access. The key and the issuance audit event
commit together before Grom reveals the credential. The grant is absent on
existing keys.

The transport adapter in `backend/internal/mcp` reads projects, repositories,
tags, inventoried artifacts and referrers, policy presets, and lifecycle and
deletion history. Project Admins may read and simulate repository retention
rules. The only write replaces editable retention rules for a project Admin
service account with the dedicated grant. The application service validates
the combined policy set, uses the repository-wide optimistic version, and
commits the replacement and audit event in one transaction. The write scope
preserves tag exclusions and other policy rows. The policy set and version
come from the same database snapshot. A per-repository gate in the single
active Grom process prevents lifecycle execution from overlapping policy
commits from either the web API or MCP. The MCP adapter uses narrow
application interfaces and its own transfer types. Repository listings and
simulations read stored state without reconciling Distribution. Destructive
execution, artifact deletion, blob collection, and administration use the
web control plane.

## Repositories, inventory, and safe operations

A logical repository has an immutable relative path, optional description,
status, creation source, inferred content profile, and an optimistically
versioned policy set. Manual creation does not create content in Distribution.
Archiving blocks pushes and retains pulls; project administrators can unarchive
the repository to restore pushes. Removing the logical record requires an
archived repository, no Distribution catalog entry, and no live inventory. It
never deletes OCI content.

Grom stores manifest, tag, OCI-relationship, and platform metadata, not
payloads. Reconciliation imports legacy content, updates active and untagged
records, and keeps disappeared items as missing or deleted history.

A repository's content profile is one of `unknown`, `container_image`,
`opentofu_module`, `helm_chart`, `wasm`, `sbom`, `generic_oci`, or `mixed`. It
is inferred passively from tagged primary manifests, from the manifest's
`artifactType`, config media type, layer media types, and index descriptors in
that order. An artifact family without a dedicated profile is `generic_oci`;
its exact type stays visible in the per-manifest `artifactType` and
`observedKind`. WebAssembly modules and components share the `wasm` profile and
kind, because Grom does not read the binary and the media types in use do not
reliably separate them.

Referrers do not change profiles, policies, or authorization. Neither do
sigstore's tag-based fallback artifacts (`sha256-<digest>.sig`, `.att`, `.sbom`),
which are tagged primary manifests but describe another artifact rather than the
repository's own content.

Conflicting primary types produce `mixed` with `profileNeedsReview`. A single
push never leaves `mixed`; a full inventory reconciliation recomputes the profile
from the content actually present and is the supported way to recover once the
conflicting artifact is gone.

Only container images carry an operating system and architecture, which Grom
reads from the image config blob. Every other leaf manifest is still measured
from its config and layer descriptors, so an OpenTofu module or Helm chart
reports a content size with no platform.

Accounted usage is the logical sum of live, unique OCI descriptors in a scope.
It is neither the physical volume size nor the space a garbage collection must
reclaim. A shared digest is counted in every project that references it.

Repository policies are replaced under policyVersion. They cover tag protection,
immutability, retention, tag naming, and deletion reasons. Global presets are
form recommendations only; they have no runtime effect.

Each retention policy has independent expiry-by-age, newest-digests, and
untagged-grace criteria. Operators enable only the criteria needed for that
policy and may preserve a disabled criterion's value for a later re-enable;
older policies infer enabled criteria from their configured limits.
With age and keep limits both active, a matching tagged digest must reach the
age limit and fall outside the newest distinct matching digests. Matching any
tag brings a digest into a rule, and a retain decision from any active rule
overrides eligibility. A protected tag overrides eligibility for all its
digest's aliases. Untagged grace is repository-wide, based on the last
detachment or first untagged observation, and the longest applicable grace
applies. When a deleted or missing digest reappears untagged, its grace starts
again at that observation.

- Manual deletion creates a preview, reconciles, resolves a digest, and
  revalidates tags, policies, and OCI relationships before deletion.
- Subjects with referrers and referrer artifacts are protected. An image index
  may remove only untagged children that have no tags, other indexes, or
  referrers.
- Retention starts with a stored preview, expires after 15 minutes, and runs
  manually with a reason and per-digest revalidation. Digests referenced by
  live indexes cannot be selected independently. A preview includes any
  eligible index's planned child digests and honors their active grace periods.
  Execution rejects stale evaluator or policy versions and revalidates the
  preview's aliases and child set before deleting.
- Blob garbage collection is a separate platform operation. Grom blocks
  mutations and registry traffic, stops Distribution, runs exclusive collection,
  and starts a fresh process.
- Scheduled maintenance is opt-in and off by default. A one-minute ticker in
  backend/internal/platform/automation runs inside the daily maintenance window
  (GROM_MAINTENANCE_WINDOW_START, _DURATION, _TIMEZONE). With
  GROM_SCHEDULED_RETENTION_ENABLED, every repository whose policy set enables
  its retentionSchedule gets one unattended retention run per window. The run
  uses the system principal, a fresh reconciled preview, and the manual
  execution path, deleting at most the per-run limit, oldest first. With
  GROM_SCHEDULED_GC_ENABLED, garbage collection follows once the window's
  retention runs finish, through the same collector as the manual button. Jobs
  are claimed once per window in automation_jobs, so restarts and extra
  replicas never repeat a run. Backup, garbage collection, a held lifecycle
  lock, or a policy change during evaluation postpone a job within the window.

## Persistence, contract, and frontend

SQLite and PostgreSQL are supported through Bun, and shared queries must remain
portable. Ordered migrations under backend/migrations/ are the only supported
schema-change mechanism; AutoMigrate and runtime schema diffs are not used.

backend/api/openapi.yaml is the source of truth for /api/v1/*, health,
readiness, /auth/oidc/*, and /auth/token. Change the contract before implementation, run make
generate, and never edit backend/internal/generated/openapi/ or
frontend/src/shared/api/generated/. The /v2/* gateway follows OCI/Distribution
and /mcp follows the Model Context Protocol rather than duplicating every
protocol operation in OpenAPI. Lists use stable,
opaque cursors rather than totals or numbered pages.

The frontend uses Vue 3, TypeScript, Vite, Vue Router, shadcn-vue, and TanStack
Query for server state. Pinia is reserved for genuinely shared client state.
Product modules own their queries, pages, and components; code moves to shared
only after real reuse.

`GET /api/v1/settings/diagnostics` is an administrator-only, no-store,
read-only endpoint. It runs independent checks for the database and migration
state, Distribution V2 API, active signing key, physical local storage, and the
latest local recovery point on every request. A partial outage changes only the
affected component to unavailable. Its response contains only whitelisted
metadata: it never exposes errors, credentials, URLs, filesystem paths,
certificates, or key material.

Project-membership listings are enriched at the HTTP boundary through the
Identity application service: user memberships expose username and email, while
service-account memberships expose display name and registry username. A
membership-name search first resolves matching principals through Identity, then
passes only those principal references to the Projects pagination repository;
Projects never reads Identity tables directly.
The optional `kind` query parameter limits a page to users or service accounts,
and `total` counts every match across pages. Project settings pages and searches
the two kinds independently (`ProjectMemberTable.vue`), so neither can push the
other off a shared page.

## Security and deployment

| Profile | Use | HTTP rules |
|---|---|---|
| development | Local development | HTTP only on loopback. |
| permissive | Trusted private networks | Private HTTP requires explicit opt-in and produces warnings. |
| strict | Default and exposed installations | HTTPS and secure cookies are required. |

A non-local GROM_PUBLIC_URL requires HTTPS and GROM_SECURE_COOKIES=true.
Forwarded addresses are trusted only when the immediate peer is in
GROM_TRUSTED_PROXIES. Passwords, access keys, sessions, and reset tokens use
Argon2id. Request bodies are limited to 1 MiB and closed schemas reject unknown
properties. Cookie-authenticated mutations require an allowed Origin, and
login/token failures are rate-limited by resolved client address. MCP requests
are limited to 1 MiB, need a bearer access key, and pass the same Origin guard;
unknown `/mcp/*` and `/.well-known/*` paths return JSON 404 rather than the SPA.

SMTP delivery is optional deployment configuration, not persisted Identity
state. It accepts only certificate-validated STARTTLS or implicit TLS, sends a
single reset email synchronously, and never logs SMTP credentials, reset URLs,
or tokens. The reset operation returns no URL after SMTP accepts delivery; a
failed or disabled mailer returns the same reveal-once manual link instead.

## OpenID Connect sign-in

OpenID Connect is optional and enabled only when `GROM_OIDC_ISSUER_URL` and
`GROM_OIDC_CLIENT_ID` are set; a confidential client also sets
`GROM_OIDC_CLIENT_SECRET` or `GROM_OIDC_CLIENT_SECRET_FILE`. The issuer must
use HTTPS outside the development profile and the permissive profile with
insecure private HTTP. Discovery is lazy, so an unreachable provider never
blocks startup or readiness.

1. `GET /auth/oidc/login` (or `POST /api/v1/me/oidc-identity/link` from a
   signed-in profile) stores digests of a single-use state and the nonce, the
   PKCE verifier, the redirect path, and the intent in `oidc_login_attempts`, sets the HttpOnly
   `grom_oidc` browser cookie (Path `/auth/oidc`), and redirects to the
   provider.
2. `GET /auth/oidc/callback` consumes the attempt, checks the browser cookie,
   exchanges the code with the verifier, and verifies the ID token and nonce
   through `identity/infrastructure/oidc` (go-oidc and x/oauth2).
3. `identityapp.OIDCService` resolves the user by issuer and subject
   (`user_oidc_identities`), links by verified email or by the profile intent,
   optionally creates the user, applies the group mappings, and creates the
   same server-side session as a password login.

`oidc_group_mappings` map a group to the administrator role, the Viewer role,
or a project role. Identity applies system roles itself and project grants
through the narrow `GroupMembershipSyncer` interface implemented by the
Projects service; grants carry `users.system_role_source` or
`project_memberships.source` so only `oidc_group` grants are ever revoked. The
redirect URI is always `GROM_PUBLIC_URL` plus `/auth/oidc/callback`.
Administrators read the settings and manage mappings under
`/api/v1/settings/oidc`. See [RBAC](rbac.md) for linking and sync rules.

## Backup and recovery

Administrators create, inspect, download, and delete recovery
points in the UI. Grom drains writes and blocks mutations, token exchange, MCP
requests, and registry traffic while the isolated agent captures application data, the
database, signing material, OCI storage, and Distribution configuration. Local
deletion requires confirmation and does not affect downloaded bundles. Bundles
contain private data and must be retained off-host with authenticated encryption.

Recovery mode validates the bundle, refuses incompatible versions and non-empty
targets, restores in stages, and never starts normal services. On the first
normal boot, Grom applies compatible migrations, invalidates restored web
sessions and reset links, records the recovery, and consumes its marker. See
[Data, storage, and disaster recovery](data-and-disaster-recovery.md) for the
complete recovery flow and the distinction between accounted and physical usage.

## Repository layout

| Path | Responsibility |
|---|---|
| backend/cmd/grom/ | Main process. |
| backend/cmd/grom-backup/ | Backup agent, recovery, and compatibility tools. |
| backend/internal/{identity,projects,registry,audit}/ | Domain, application, and infrastructure contexts. |
| backend/internal/httpapi/ | Central HTTP routing and adaptation. |
| backend/internal/mcp/ | MCP metadata and retention configuration tools, mounted by httpapi at /mcp. |
| backend/internal/platform/ | Configuration, database, diagnostics, lifecycle, backup, maintenance, scheduled automation, Prometheus telemetry, and Distribution supervision. |
| frontend/src/modules/ | Auth, users, service accounts, projects, registry, backups, and settings. |
| frontend/src/shared/ | API client, generated types, reusable UI, constants, and utilities. |
| deploy/compose/, deploy/docker/, deploy/distribution/ | Deployment, image entrypoint, and private Distribution configuration. |
| deploy/backup/ | Development and compatibility tools, not a product interface. |

## Current boundaries

Grom does not provide high availability, multiple active instances, S3,
replication, arbitrary upstream registries, organizations or teams, SAML/LDAP,
OpenID Connect providers configured from the UI or more than one provider,
scanning or admission policies, subject/referrer cascade deletion, retention
purging outside the opt-in maintenance window, scheduled or remote backups,
audit browsing, billing, quotas, or a Kubernetes operator.

## Keeping this document current

Update this document when topology, contexts, data ownership, paths, platform
flows, or supported boundaries change. Update docs/rbac.md when identities,
roles, credentials, or permissions change, and update
docs/data-and-disaster-recovery.md when backup, recovery, storage, or garbage
collection changes.
