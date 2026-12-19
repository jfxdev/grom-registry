<p align="center">
  <img src="frontend/src/assets/logos/grom-registry-logo.png" alt="Grom Registry" width="420" />
</p>

[![Release](https://img.shields.io/github/v/release/jfxdev/grom-registry?display_name=tag)](https://github.com/jfxdev/grom-registry/releases)
[![License](https://img.shields.io/github/license/jfxdev/grom-registry)](LICENSE)
[![GHCR](https://img.shields.io/badge/GHCR-ghcr.io%2Fjfxdev%2Fgrom--registry-2496ed?logo=github)](https://github.com/jfxdev/grom-registry/pkgs/container/grom-registry)
[![Go](https://img.shields.io/badge/Go-1.26.11-00ADD8?logo=go)](https://go.dev/)
[![Vue](https://img.shields.io/badge/Vue-3-4FC08D?logo=vuedotjs)](https://vuejs.org/)
[![shadcn-vue](https://img.shields.io/badge/shadcn--vue-UI-000000?logo=shadcnui&logoColor=white)](https://www.shadcn-vue.com/)
[![OCI](https://img.shields.io/badge/OCI-registry-262261?logo=docker)](https://opencontainers.org/)

[![codecov](https://codecov.io/gh/jfxdev/grom-registry/graph/badge.svg?token=5NOmSFnvkT)](https://codecov.io/gh/jfxdev/grom-registry)
[![CI](https://github.com/jfxdev/grom-registry/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/jfxdev/grom-registry/actions/workflows/ci.yml)
[![CodeQL](https://github.com/jfxdev/grom-registry/actions/workflows/codeql.yml/badge.svg?branch=main)](https://github.com/jfxdev/grom-registry/actions/workflows/codeql.yml)
[![Registry E2E](https://github.com/jfxdev/grom-registry/actions/workflows/registry-e2e.yml/badge.svg?branch=main)](https://github.com/jfxdev/grom-registry/actions/workflows/registry-e2e.yml)
[![Admin Journey E2E](https://github.com/jfxdev/grom-registry/actions/workflows/admin-journey-e2e.yml/badge.svg?branch=main)](https://github.com/jfxdev/grom-registry/actions/workflows/admin-journey-e2e.yml)
[![Boot Acceptance E2E](https://github.com/jfxdev/grom-registry/actions/workflows/boot-acceptance-e2e.yml/badge.svg?branch=main)](https://github.com/jfxdev/grom-registry/actions/workflows/boot-acceptance-e2e.yml)
[![Backup Restore E2E](https://github.com/jfxdev/grom-registry/actions/workflows/backup-restore-e2e.yml/badge.svg?branch=main)](https://github.com/jfxdev/grom-registry/actions/workflows/backup-restore-e2e.yml)
[![Release Upgrade E2E](https://github.com/jfxdev/grom-registry/actions/workflows/release-upgrade-e2e.yml/badge.svg?branch=main)](https://github.com/jfxdev/grom-registry/actions/workflows/release-upgrade-e2e.yml)
[![Production Image Smoke](https://github.com/jfxdev/grom-registry/actions/workflows/production-image-smoke.yml/badge.svg?branch=main)](https://github.com/jfxdev/grom-registry/actions/workflows/production-image-smoke.yml)

Grom is a lightweight, self-hosted OCI registry for individuals and small
teams. It combines CNCF Distribution with a secure control plane and a simple
web interface for access, images, and recovery.

## Contents

- [Product](#product)
  - [Features](#features)
  - [How access works](#how-access-works)
  - [Safe repository operations](#safe-repository-operations)
- [Installation](#installation)
  - [Local quick start](#local-quick-start)
  - [Push an image](#push-an-image)
  - [Push an OpenTofu module or other OCI artifact](#push-an-opentofu-module-or-other-oci-artifact)
  - [Pull through Docker Hub or GHCR](#pull-through-docker-hub-or-ghcr)
  - [Registry metadata and retention configuration (MCP)](#registry-metadata-and-retention-configuration-mcp)
  - [Deployment profiles](#deployment-profiles)
  - [Bind-mounted volumes](#bind-mounted-volumes)
- [Operations](#operations)
  - [Backup and recovery](#backup-and-recovery)
  - [Scheduled maintenance](#scheduled-maintenance)
  - [Prometheus metrics](#prometheus-metrics)
  - [Releases and upgrades](#releases-and-upgrades)
- [Compatibility policy](#compatibility-policy)
- [Development](#development)
  - [Common commands](#common-commands)
  - [Acceptance commands](#acceptance-commands)
  - [Architecture](#architecture)
- [Supported scope](#supported-scope)
- [References](#references)

## Product

### Features

- Project-based push and pull for Docker images and generic OCI artifacts
  such as OpenTofu modules, Helm charts, WebAssembly modules, and SBOMs.
- Persistent, read-only pull-through projects for Docker Hub and GHCR.
- Reader, Writer, and Admin roles.
- Service accounts with reveal-once, revocable access keys.
- MCP endpoint for registry metadata and opt-in repository retention configuration.
- Web management for users, projects, repositories, and policies.
- Live-versus-historical repository inventory, safe image-index deletion
  previews, and manual retention runs.
- Built-in backup and loopback-only recovery.
- Optional Prometheus metrics on a separate, token-protected listener.

### How access works

Projects are the security boundary. Readers can pull, Writers can push, and
project Admins manage project settings. Administrators create
projects, users, service accounts, and recovery points.

Human passwords never work as registry credentials. New users set their own
password through a single-use registration link. Service-account keys are shown
once and can be revoked at any time.

### Safe repository operations

Writers can create a repository on first push. The UI shows repositories, tags,
and manifests without giving registry clients delete permission. Archiving stops
new pushes while keeping pulls available.

Manual deletion and retention are previewed first and require explicit
confirmation. Retention can also run unattended in a nightly maintenance window
for repositories that opt in, followed by garbage collection; both are off by
default (see [Scheduled maintenance](#scheduled-maintenance)). Grom protects OCI
subject/referrer relationships and never deletes OCI content when only a
logical repository record is removed.

## Installation

### Local quick start

```bash
cp .env.example .env
docker compose --env-file .env -f deploy/compose/docker-compose.yml up --build
```

Open `http://localhost:8080` and sign in with the bootstrap credentials in
`.env`. Change the example password before exposing Grom outside localhost.

### Push an image

Create a project, service account, membership, and access key in the web UI.
Then use the project slug as the first path segment:

```bash
docker login localhost:8080
docker tag my-image:latest localhost:8080/my-project/my-image:latest
docker push localhost:8080/my-project/my-image:latest
```

### Push an OpenTofu module or other OCI artifact

Grom stores any OCI artifact, not only container images. The same service
account key works as the password for every OCI client.

```bash
oras login --plain-http localhost:8080
oras push --plain-http localhost:8080/my-project/my-module:1.0.0 \
  --artifact-type application/vnd.opentofu.modulepkg \
  module.tgz:archive/tar+gzip
```

`--plain-http` is needed only because the local quick start serves HTTP. Drop it
against a deployment with HTTPS.

OpenTofu consumes the module directly from an `oci://` module source; follow
the OpenTofu documentation for the exact source syntax and credential
configuration. Note that OCI clients normally require HTTPS, so a plain-HTTP
`localhost` registry is for local experiments only.

Grom infers a repository's content profile from what is pushed, so the web UI
shows `OpenTofu module` for this repository and offers ORAS commands rather
than Docker ones. Helm charts, WebAssembly modules and components, SBOMs,
signatures, and arbitrary `oras push` artifacts work the same way, each with
the commands its own tooling uses; anything Grom does not recognise is kept and
shown as a generic OCI artifact with its declared `artifactType`.

Artifacts attached with `oras attach` are inventoried as OCI referrers. They
never change the repository profile and they block deletion of their subject.

### Pull through Docker Hub or GHCR

Create a project with the **Pull through** type and choose Docker Hub or GHCR.
Assign a Reader membership and registry credential as usual, then pull through
the project slug:

```bash
docker login localhost:8080
docker pull localhost:8080/dockerhub/alpine:latest
docker pull localhost:8080/ghcr/jfxdev/grom-registry:v1.0.6
```

The first pull imports the complete OCI image or multi-platform index into
Grom's private Distribution storage. Tags check upstream for digest changes;
digest pulls are immutable. If upstream is unavailable, an existing local tag
continues to work. Imported content has no pull-through TTL and is included in
normal backups. Push remains disabled for every external role in these projects.

For private or authenticated upstream images, set the optional paired variables
`GROM_PULL_THROUGH_DOCKERHUB_USERNAME`/`PASSWORD` or
`GROM_PULL_THROUGH_GHCR_USERNAME`/`PASSWORD` in the deployment environment.
Keep credentials out of the API, project settings, logs, and backup metadata.
`GROM_PULL_THROUGH_MAX_CONCURRENT_IMPORTS` (default `4`) bounds how many upstream
copies run at once; further imports wait for a free slot within the 15-minute
import timeout. A project cannot be deleted while one of its imports is running.

### Registry metadata and retention configuration (MCP)

Grom serves a [Model Context Protocol](https://modelcontextprotocol.io)
endpoint at `/mcp`. Send a service-account key or a Viewer's profile token
in the `Authorization: Bearer` header. The agent sees only projects where
that credential has an explicit membership.

```bash
claude mcp add --transport http grom https://grom.example.com/mcp \
  --header "Authorization: Bearer grm_<public-id>_<secret>"
```

| Tool | Returns |
|---|---|
| `list_projects`, `get_project` | Member projects and accounted storage usage |
| `list_repositories`, `get_repository` | Repositories, status, and inferred artifact profile |
| `list_tags` | Live tag names, filtered and sorted |
| `list_artifacts`, `get_artifact` | Inventoried manifests by digest or tag, with platforms |
| `list_referrers` | SBOMs, signatures, and other OCI referrers of a digest |
| `list_policy_presets` | Built-in repository policy recommendations |
| `list_lifecycle_runs`, `get_lifecycle_run`, `list_artifact_deletions` | Retention and deletion history (project Admin only) |
| `get_retention_config` | Editable retention rules, rules with tag exclusions, and current policy version (project Admin only) |
| `simulate_retention` | Per-digest decisions and counts for saved or proposed retention rules (project Admin only) |
| `replace_retention_config` | Explicitly save editable retention rules and the scheduled-retention setting (project Admin with the lifecycle configuration grant) |

The endpoint is stateless, so it works behind the same reverse proxy as the
rest of Grom. For read-only agents, choose **Metadata only** (`"access":
"metadata"`) when creating a service-account key. Metadata keys cannot pull
or push OCI content.

To delegate configuration, grant a service account **Admin** membership in
each target project. In **Service accounts → Access keys → New key**, choose
the base access, **Registry** or **Metadata only**, and also tick
**Lifecycle configuration**. The grant combines with either base access and
never changes registry permissions: a Registry key keeps pulling and pushing
within the account's project roles, and a Metadata-only key still cannot
pull or push. The key list shows the base access and a
**+ Lifecycle configuration** badge. The administration API equivalent is
`POST /api/v1/service-accounts/{id}/tokens` with
`{"name":"Retention agent","access":"metadata","lifecycleConfig":true}`, or
`"access":"registry"` for one key that a pipeline also uses with Docker or
ORAS. Store the reveal-once secret in your MCP client's credential store. The
grant is fixed when the key is issued. Revoke the key to remove this grant,
or remove the account's Admin membership to end its access to that project.

1. Call `get_retention_config` with `{"project":"payments","repository":"api"}`.
   Use the project slug and the repository's relative name. The response
   includes `policyVersion` and `canSave`. Use `rules` as the editable list.
2. To validate and simulate a proposal, send it to `simulate_retention` with
   the current version. For example, assuming the version returned was `3`:

   ~~~json
   {
     "project": "payments",
     "repository": "api",
     "expectedVersion": 3,
     "rules": [{"enabled": true, "tagPatterns": ["dev-*"], "expireAfterDays": 30, "keepLast": 5}]
   }
   ~~~

   Omit `rules` to simulate the saved configuration. The tool uses Grom's
   recorded inventory and returns counts, reasons, and any child digests
   included with each candidate. Use `nextAfterDigest` as `afterDigest` for
   the next page, keeping the version and proposal the same. Each page uses
   the inventory recorded at evaluation time. Simulation creates no executable
   preview; use the web UI for a fresh, reconciled preview and manual execution.
3. Call `replace_retention_config` with the same project, repository, version,
   and complete editable rule list when ready to save. Use `"rules":[]` to
   clear editable rules. The save preserves `fixedRules` (retention rules with
   a tag exclusion) and all other policies. If the version changed, reload
   and review the new state before retrying.

Age and keep limits apply to matching tagged digests. Multiple tags count
once toward `keepLast`, and a digest stays if either limit retains it. With
overlapping rules, any retain decision wins over eligibility and protections
block deletion. Untagged grace applies across the repository and starts when
the digest loses its final tag or is observed untagged as new or reappearing
content. Saving rules never executes deletion by itself. Artifact deletion
and garbage collection remain separate web operations.

Scheduled retention is part of the same configuration. `get_retention_config`
returns a `schedule` object with `enabled`, `maxDeletionsPerRun`,
`installationEnabled`, `effectiveMaxDeletionsPerRun` (capped by the
installation limit), and `nextRunAt`. To opt in, add
`"schedule": {"enabled": true, "maxDeletionsPerRun": 25}` to
`replace_retention_config`; omitting `schedule` keeps the saved setting, so
older clients keep working unchanged. `simulate_retention` accepts the same
optional `schedule` proposal and adds `scheduledDeletionCount` and
`deferredCount`: how many eligible digests the next scheduled run would delete
and how many would wait for a later window. Scheduled runs happen only when
the operator also enabled them for the installation
(`installationEnabled: true`). No tool starts a run.

### Deployment profiles

| Profile | Use |
|---|---|
| `development` | Local HTTP on loopback only. |
| `permissive` | Trusted private networks; HTTP needs explicit opt-in and shows a warning. |
| `strict` | Default for production; requires HTTPS and secure cookies. |

For a reverse proxy, set `GROM_PUBLIC_URL`, keep `GROM_SECURE_COOKIES=true`,
and list only immediate proxy networks in `GROM_TRUSTED_PROXIES`. The
`distribution` service's `REGISTRY_AUTH_TOKEN_REALM` must resolve to the same
host as `GROM_PUBLIC_URL` (`deploy/compose/docker-compose.yml` derives it from
`GROM_PUBLIC_URL` already). If you fork the compose file, derive
`REGISTRY_AUTH_TOKEN_REALM` from `GROM_PUBLIC_URL` too instead of hardcoding it
separately — otherwise the two drift and mutating requests fail origin checks
with no obvious cause.

Run `make generate-secrets` after `cp .env.example .env` to fill in
`GROM_REGISTRY_HTTP_SECRET` and `GROM_BOOTSTRAP_ADMIN_PASSWORD` with random
values instead of the `change-this-*` placeholders.

### Bind-mounted volumes

Named volumes (the compose default) are auto-chowned by Docker and need no
setup. If you bind-mount host paths instead, they must be owned by the uid/gid
the containers run as:

| Service | Runs as | Volumes needing that ownership |
|---|---|---|
| `grom` | `100:101` | `/data`, `/certs`, `/database-backups` |
| `backup-agent` | `0:101` | reads the above read-only; no ownership change needed |
| `distribution-config-init`, `recovery` | `0:0` | manage their own volumes as root |

Run `deploy/scripts/init-host-paths.sh` (as root) against your bind-mount
paths before first boot to set this up.

### Optional password-reset email

Administrators can deliver password-reset links directly through SMTP. Leave
all `GROM_SMTP_*` variables unset to keep the default reveal-once manual-link
flow. When SMTP is configured, set `GROM_SMTP_HOST`, `GROM_SMTP_PORT`,
`GROM_SMTP_FROM_ADDRESS`, and `GROM_SMTP_TLS_MODE` to either `starttls` or
`tls`; `GROM_SMTP_USERNAME` and `GROM_SMTP_PASSWORD` are optional but must be
set together. Grom requires encrypted SMTP, validates the server certificate,
and falls back to a manual reveal-once link if the SMTP transaction fails.

Keep SMTP credentials only in the deployment environment or secret manager.
Grom never exposes them through the UI or API.

### Optional OpenID Connect sign-in

Grom can sign people in through an OpenID Connect provider such as Pocket ID,
Authelia, Authentik, Keycloak, or Dex, in addition to email and password.
Leave all `GROM_OIDC_*` variables unset to keep password-only sign-in.

1. Create an OIDC client in the provider with the callback URL
   `<GROM_PUBLIC_URL>/auth/oidc/callback`. Grom always uses PKCE, so a public
   client works; a confidential client also needs its secret.
2. Set `GROM_OIDC_ISSUER_URL` and `GROM_OIDC_CLIENT_ID`, plus either
   `GROM_OIDC_CLIENT_SECRET` or `GROM_OIDC_CLIENT_SECRET_FILE`. Optionally set
   `GROM_OIDC_DISPLAY_NAME` (the sign-in button label), `GROM_OIDC_SCOPES`
   (default `openid email profile groups`), `GROM_OIDC_GROUPS_CLAIM` (default
   `groups`), and `GROM_OIDC_AUTO_CREATE_USERS=true` to create unknown users on
   their first sign-in. The issuer must use HTTPS outside the `development`
   profile and opted-in private HTTP in the `permissive` profile.
3. Restart Grom. The sign-in page shows **Continue with <display name>**.

Existing accounts are linked automatically when the provider reports a
verified email equal to the Grom email. Otherwise, including for the bootstrap
administrator, sign in with the password and use **Link** in the profile's
Single sign-on card. Linked users keep their password; an account created by
single sign-on has none until an administrator sends a reset link.

Administrators map provider groups to the Grom administrator role, the Viewer
role, or a Reader, Writer, or Admin role in one project under **Installation >
Single sign-on**. Mappings are applied at every sign-in. Grom revokes only the
grants it made from a mapping; manually assigned roles are never changed, and
the last active administrator is never demoted. Keep the client secret only in
the deployment environment or secret manager: Grom never stores it in the
database, backups, logs, or API responses.

## Operations

### Backup and recovery

Administrators create and download recovery points from **Backup
& recovery**. Grom pauses writes briefly, verifies the bundle, and resumes
normal work. Store downloaded bundles encrypted and off-host.

For volume loss, start the same image in the loopback-only `recovery` profile
(port `8081` by default). Recovery accepts only verified bundles and empty
target volumes. Restored web sessions and reset links are invalidated on the
first normal boot.

### Scheduled maintenance

Grom can run retention and garbage collection by itself once a day, inside a
maintenance window. Both are off by default; enable them in the deployment
environment:

| Variable | Default | Meaning |
|---|---|---|
| `GROM_SCHEDULED_RETENTION_ENABLED` | `false` | Run retention for repositories that opt in. |
| `GROM_SCHEDULED_RETENTION_MAX_DELETIONS` | `100` | Installation-wide cap on digests one repository run deletes (1–1000). |
| `GROM_SCHEDULED_GC_ENABLED` | `false` | Run garbage collection after the window's retention runs. Requires the registry maintenance agent. |
| `GROM_MAINTENANCE_WINDOW_START` | `03:00` | Daily window start, `HH:MM`. |
| `GROM_MAINTENANCE_WINDOW_DURATION` | `2h` | Window length, from `1m` to `23h`. |
| `GROM_MAINTENANCE_WINDOW_TIMEZONE` | `UTC` | IANA timezone of the window, such as `America/Sao_Paulo`. |

A repository opts in from **Policies → Manage → Scheduled retention**, or
through MCP. Its own per-run limit (default 50) applies together with the
installation cap. In each window, every opted-in repository with an enabled
retention policy gets one run. The run uses a fresh reconciled evaluation,
revalidates every digest, and respects protected tags and OCI referrers
exactly like a manual run. It deletes the oldest eligible digests up to
the limit and leaves the rest for the next window. Runs are audited as the
`grom` system principal with `trigger: scheduled`.

A run waits for a later minute in the window while a backup, garbage
collection, or another lifecycle run is active. It also waits when the policy
changes during evaluation. Garbage collection starts only after the window's
retention runs finish, uses the same brief write pause as the **Run garbage
collection** button, and is skipped when nothing was deleted since the last
collection. Each job runs at most once per window, even across restarts or
several replicas. The repository page shows the schedule, next run, and last
result. **Installation → Maintenance** shows the collection schedule and recent
collections with reclaimed space and duration. Manual retention and collection
keep working as before.

### Prometheus metrics

Grom can expose Prometheus metrics on a dedicated listener. Metrics are off by
default and are never served by the public listener, where `/metrics` returns
a JSON 404.

| Variable | Default | Meaning |
|---|---|---|
| `GROM_METRICS_ENABLED` | `false` | Start the metrics listener. The other variables are rejected while this is `false`. |
| `GROM_METRICS_ADDRESS` | `:9464` | Listener address, `host:port`. Must not reuse the `GROM_HTTP_ADDRESS` port. |
| `GROM_METRICS_AUTH_TOKEN` | — | Bearer token that every scrape must present. |
| `GROM_METRICS_AUTH_TOKEN_FILE` | — | Path to a file holding the token instead, for Docker or Kubernetes secrets. One trailing newline is ignored. |
| `GROM_METRICS_STORAGE_INTERVAL` | `15m` | How often storage gauges are refreshed in the background. At least `1m`. |

Set at most one of the two token variables. A token has 32 to 4096 visible
ASCII characters; generate one with `openssl rand -hex 32`. The `strict`
profile refuses to start with metrics enabled and no token. Other profiles
allow an unauthenticated listener and log a warning, so keep that port on a
private network. Grom keeps only a SHA-256 digest of the token in memory,
compares it in constant time, and never logs, exposes, or backs it up. Rotate it
by changing the variable or file and restarting Grom.

The Compose stack does not publish the metrics port. Run Prometheus on the same
Compose network and scrape `grom:9464`:

```yaml
scrape_configs:
  - job_name: grom
    metrics_path: /metrics
    authorization:
      type: Bearer
      credentials_file: /etc/prometheus/grom-metrics-token
    static_configs:
      - targets: ["grom:9464"]
```

With Docker secrets, mount the token and point `GROM_METRICS_AUTH_TOKEN_FILE` at
it, for example `/run/secrets/grom_metrics_token`. The file must be readable by
the `grom` user (UID 100).

| Metric | Labels | Meaning |
|---|---|---|
| `grom_registry_operations_total` | `project`, `action`, `outcome` | Completed `/v2` requests. |
| `grom_registry_request_duration_seconds` | `action`, `endpoint` | `/v2` latency histogram, including streamed transfer time. |
| `grom_registry_requests_in_flight` | `action` | `/v2` requests being served. |
| `grom_registry_received_bytes_total`, `grom_registry_sent_bytes_total` | `project` | Bytes streamed through the gateway. |
| `grom_registry_token_requests_total` | `result` | `/auth/token` exchanges: `issued`, `unauthenticated`, `rate_limited`, `error`. |
| `grom_registry_token_scope_actions_total` | `action`, `decision` | Requested repository actions, `granted` or `denied`, in issued tokens. |
| `grom_auth_failures_total` | `channel`, `reason` | Rejected web, registry, and MCP credentials. |
| `grom_auth_rate_limited_total` | `channel` | Requests refused by the failure limiter. |
| `grom_auth_lockouts_total` | `limiter` | Client addresses that became blocked. |
| `grom_auth_limiter_tracked_clients` | `limiter` | Addresses the limiter currently tracks. |
| `grom_maintenance_rejections_total` | `surface` | Requests refused while backup or garbage collection was active. |
| `grom_registry_manifest_requests_total` | `project`, `action`, `outcome` | Artifact pulls (manifest `GET`) and pushes (manifest `PUT`). `HEAD` checks and blob transfers are not counted. |
| `grom_registry_artifact_deletions_total` | `status` | Manual artifact deletions: `completed` or `failed`. |
| `grom_registry_artifact_deleted_manifests_total` | — | Manifests removed by manual artifact deletions. |
| `grom_pull_through_requests_total` | `upstream`, `outcome` | Pull-through manifest resolutions: `cache_hit`, `imported`, `stale` (local tag served after a failed refresh), or `failed`. |
| `grom_pull_through_imports_total` | `upstream`, `result` | Upstream copies: `success` or `failed`. |
| `grom_pull_through_import_duration_seconds` | `upstream` | Upstream copy duration. |
| `grom_pull_through_imports_in_flight` | — | Upstream copies holding an import slot. |
| `grom_lifecycle_runs_total` | `trigger`, `status` | Retention runs: `completed`, `partially_completed`, or `failed`. |
| `grom_lifecycle_manifests_total` | `trigger`, `result` | Run items: `deleted`, `skipped`, or `failed`. |
| `grom_lifecycle_run_duration_seconds` | `trigger` | Retention run duration. |
| `grom_gc_runs_total` | `trigger`, `result` | Garbage collections: `completed`, `failed`, `busy` (other maintenance active), or `not_started`. |
| `grom_gc_duration_seconds` | `trigger` | Duration of finished collections. |
| `grom_gc_reclaimed_bytes_total` | — | Physical bytes reclaimed by completed collections. |
| `grom_gc_last_success_timestamp_seconds` | — | Unix time of the latest completed collection since startup; `0` until one completes. |
| `grom_storage_physical_used_bytes` | — | Regular-file bytes in local Distribution storage. |
| `grom_storage_physical_measured_timestamp_seconds` | — | When the physical value was measured. |
| `grom_storage_accounted_bytes` | `project` | Inventory-accounted bytes per project. |
| `grom_storage_accounted_measured_timestamp_seconds` | — | When accounted usage was refreshed. |
| `grom_storage_refresh_failures_total` | `source` | Failed background measurements: `physical` or `accounted`. |
| `grom_storage_refresh_skipped_total` | — | Refreshes skipped during backup or garbage-collection maintenance. |
| `grom_database_info` | `engine`, `migration` | Database engine and latest migration applied at startup. |
| `grom_database_migrations_applied` | — | Migrations applied at startup. |
| `go_sql_*` | `db_name` | Database connection-pool statistics. |
| `grom_build_info` | `version`, `goversion` | Running build. |
| `grom_metrics_scrape_auth_failures_total` | — | Scrapes rejected for a missing or invalid token. |

Standard `go_*` and `process_*` metrics are included. `action` is `pull`,
`push`, `delete`, or `other`. `outcome` is `success`, `unauthorized`, `denied`,
`not_found`, `conflict`, `client_error`, `server_error`, or `canceled`.
`endpoint` is `base`, `manifest`, `blob`, `blob_upload`, `tags`, `referrers`,
`catalog`, or `other`.
`trigger` is `manual` or `scheduled`, and `upstream` is `dockerhub` or `ghcr`.

Storage gauges come from a background refresh every
`GROM_METRICS_STORAGE_INTERVAL`, not from the scrape. The physical value needs
the registry maintenance agent and is also updated after each completed
garbage collection. Without the agent it is never emitted. A gauge stays absent
until its first successful measurement, so alert on the `*_measured_timestamp_seconds`
age rather than on a zero value. A refresh is skipped while a backup or
garbage collection is running. A backup or collection that starts during a
refresh waits for it, and a refresh is limited to one minute. After a
failure or skip, the next attempt comes within a minute. Only projects whose
usage snapshot is `ready` are reported. Pending or stale snapshots are
omitted, and an unavailable read fails the refresh and keeps the previous
values. At most 1,000 projects get their own `grom_storage_accounted_bytes`
series, ranked by size; the rest are summed under `_other`.

Labels are bounded. On request metrics, `project` is set only when the
request's bearer token was a verified Grom grant for that repository when the
request started, and stays empty otherwise. After 1,000 distinct projects, further ones share `_other`.
On `grom_storage_accounted_bytes`, `project` is an existing project's slug. No label carries a tag, digest,
token, username, client address, or request path. The project label does reveal
project names to anyone who can scrape, so protect the listener accordingly.
A scrape reads only in-memory state and never queries the database, Distribution,
or storage. The instrumentation counts bytes as they stream and never buffers or
delays uploads and downloads. A transfer aborted mid-stream is counted as
`canceled`.

### Releases and upgrades

Stable tags publish the application image to `ghcr.io/jfxdev/grom-registry` and
the dedicated maintenance image to
`ghcr.io/jfxdev/grom-registry-maintenance:vMAJOR.MINOR.PATCH`. Use immutable
digests from the GitHub Release, not mutable tags. Releases include an SBOM,
vulnerability report, digest reference, and checksums for both images.

Before upgrading, create and download a verified recovery point. Set both
`GROM_IMAGE` and `GROM_REGISTRY_MAINTENANCE_IMAGE` to the matching release
image digests, start with `docker compose pull` and `docker compose up -d
--no-build`, then check `/readyz` and `/api/docs`. Do not downgrade a database
by changing only the image; restore a compatible backup.

If your deployment repo lists `GROM_IMAGE`/`GROM_REGISTRY_MAINTENANCE_IMAGE`
across several compose services, a YAML anchor keeps the version single-sourced
so it can't drift between services on a bump:

```yaml
x-grom-image: &grom-image ghcr.io/jfxdev/grom-registry:${GROM_VERSION:-v1.0.0}
services:
  grom:
    image: *grom-image
  backup-agent:
    image: *grom-image
```

## Compatibility policy

Starting with a `v1.0.0` release, `/api/v1` and `/auth/token` are public
contracts. Clients compatible with `/api/v1` must continue to work throughout
the `1.x` release line. The unversioned `/auth/token` follows the same
compatibility and successor-versioning mechanism as `/api/v1`; an incompatible
change must move to a new documented versioned auth endpoint alongside the new
API version, never silently alter `/auth/token`.

From the release that introduces it, the read-only `/mcp` tool set is a public
contract under the same rules. Tool names, input arguments, and structured
output fields are covered; tool descriptions and server instructions may be
refined in any release. Adding a tool or an optional output field is
compatible; removing or renaming a tool, argument, or field, or requiring a new
argument, is not.

- Patch releases contain fixes and documentation changes only; they do not make
  incompatible contract changes.
- Minor releases may add opt-in capabilities, endpoints, and optional fields.
- Removing or renaming fields or endpoints, changing field types or semantics,
  tightening authorization or validation for an accepted request, or adding a
  value to an existing closed enum is incompatible.
- Incompatible changes require a new API version such as `/api/v2`; they must
  not silently alter `/api/v1`.

Deprecated operations and fields are marked in OpenAPI, identify their
replacement in release notes, and remain available for at least two minor
releases or 180 days, whichever is longer. Security fixes may shorten that
window and will describe the impact and migration path in the release notes.

A `v1.0.0` release establishes the initial OpenAPI contract baseline and does
not require a comparison. Each later stable release requires CI to compare its
OpenAPI contract with the previous stable contract. An incompatible change
requires an approved exception, a documented migration path, and release
notes. This policy covers the published management API, token endpoint, and
MCP tools; Docker and ORAS-based OCI clients are the supported registry-client
compatibility surface. It does not claim S3 or multi-instance support.
Prometheus metric and label names are operational output, not part of this
contract; release notes call out any rename or removal.

## Development

### Common commands

```bash
# Start the Go backend and Vue frontend
make dev

# Start local development with PostgreSQL
make dev-postgres

# Build and run the regular quality gate
make build
make test

# Build and push the image configured by GROM_IMAGE in .env
make image-publish-local
```

For a local registry, set `GROM_IMAGE` in `.env` to its full image name, for
example `localhost:5000/grom-registry:local`.

### Acceptance commands

| Command | Coverage |
|---|---|
| `make test-registry-e2e` | Public Docker and ORAS authorization, image and generic-artifact push/pull, policies, inventory, GC, and tag republishing. |
| `make test-pull-through-e2e` | Real Docker Hub/GHCR imports, local digest pulls, restart persistence, and push denial; requires upstream network access. |
| `make test-admin-e2e` | Browser-based administrator and first-push flows. |
| `make test-boot-acceptance` | Boot, migrations, readiness, and API docs. |
| `make test-backup-restore-e2e` | SQLite backup and recovery. |
| `make test-backup-restore-postgres-e2e` | PostgreSQL backup and recovery. |
| `make test-release-upgrade-e2e` | Upgrade from a tagged release. |
| `make test-production-image-smoke` | Clean production image and public runtime. |

Docker acceptance tests use isolated resources only and require Docker Engine
and Docker Compose.

### Architecture

The Go backend owns four small areas: **Identity** (users and credentials),
**Projects** (roles), **Registry** (repositories and tokens), and **Audit**.
CNCF Distribution remains private and stores OCI payloads; Grom is the only
public entry point.

The Vue 3 / TypeScript frontend uses the API contract at
`backend/api/openapi.yaml`. Run `make generate` after changing that contract;
never edit generated code directly.

## Supported scope

The supported path is one active installation with local registry storage,
Docker image push/pull, and generic OCI artifact push/pull through ORAS-based
clients. High availability, S3 storage, replication, enterprise identity,
retention purging outside the opt-in maintenance window, and full audit
browsing are outside the supported platform scope.

Registry clients never receive the OCI `delete` action, so `oras manifest
delete` and equivalents are refused by design; delete artifacts through the web
UI. Catalog listing (`oras repo ls`) is also not granted: the project is Grom's
authorization boundary and Distribution's catalog cannot be filtered per
token.

## References

The current platform reference is organized as
[architecture](docs/architecture.md) and
[RBAC](docs/rbac.md),
[data and disaster recovery](docs/data-and-disaster-recovery.md), alongside the
[contribution guide](AGENTS.md).
