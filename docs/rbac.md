# RBAC and access control

## Purpose

Grom authorizes access at the project level. A project's immutable slug is the
first segment of every OCI repository path, which makes it the security
boundary:

~~~text
<registry>/<project-slug>/<repository>:<tag>
~~~

Identity authenticates people and service accounts. Projects decides what a
principal can do in a project. Registry turns only that current decision into a
short-lived registry JWT.

## Principals

| Principal | Purpose | Authentication |
|---|---|---|
| Regular user | Human access to the UI and actions granted through project membership. | Email and web password, or optional OpenID Connect single sign-on. |
| Administrator | Global administration and access to every project. | Email and web password, or optional OpenID Connect single sign-on. |
| Viewer | Installation-level read-only user who can see only explicitly assigned projects. | Email and web password, or optional OpenID Connect single sign-on; an optional profile token for pulls and MCP metadata reads. |
| Service account | CI/CD, agents, and other registry automation. | Registry username and access key; the key alone as an MCP bearer credential. |

A web password or an OpenID Connect sign-in never works at the registry-token
or MCP endpoint. A
service-account access key is never a web-login credential, and a web session
never authenticates the MCP endpoint.

## Project roles

Memberships connect a user or service account to a project. A principal can have
only one membership in a project; assigning it again replaces the current role.

| Role | View project, repositories, and inventory | OCI pull | OCI push | Manage members | Manage repositories, policies, deletion, and retention |
|---|---:|---:|---:|---:|---:|
| Reader | Yes | Yes | No | No | No |
| Writer | Yes | Yes | Yes | No | No |
| Admin | Yes | Yes | Yes | Yes | Yes |

The push column applies to standard projects. Pull-through projects are
read-only for every external principal: Reader, Writer, and Admin tokens receive
only pull. An authorized pull may trigger Grom's internal upstream
synchronization, but it never grants that principal write access.

Administrators have project-Admin permissions for every project
without membership. Changing or removing membership affects the next registry
token exchange immediately; access-key rotation is unnecessary.

No external principal receives the OCI delete action.

Viewer is an account type, not a project role. It is distinct from Reader:
Readers have read access through a project membership, while a Viewer also has
the global read-only account restrictions described here.

## Installation administration

| Action | Administrator | Project Admin | Regular user | Viewer |
|---|---:|---:|---:|---:|
| Create a project | Yes | No | No | No |
| Delete an empty project | Yes | No | No | No |
| See every project | Yes | Only assigned projects | Only assigned projects | Only assigned projects |
| Create, edit, disable, reactivate, or reset users | Yes | No | No | No |
| Promote an active user to administrator or viewer | Yes | No | No | No |
| Create or disable service accounts | Yes | No | No | No |
| Create, list, or revoke service-account keys | Yes | No | No | No |
| View live installation diagnostics | Yes | No | No | No |
| Create, download, or delete a local backup | Yes | No | No | No |
| Run Distribution garbage collection | Yes | No | No | No |
| View single sign-on settings and manage group mappings | Yes | No | No | No |
| Manage project memberships | Yes | Yes, in that project | No | No |
| Create, archive, unarchive, or remove logical repositories | Yes | Yes, in that project | No | No |
| Change policies, delete artifacts, or run retention | Yes | Yes, in that project | No | No |
| Opt a repository in or out of scheduled retention | Yes | Yes, in that project | No | No |
| View a repository's scheduled-retention status | Yes | Yes, in that project | No | No |
| View the garbage-collection schedule and history | Yes | No | No | No |

Every signed-in user can see their own profile and change their own password
after providing the current password. When OpenID Connect is configured, every
signed-in user, Viewers included, can also link or unlink their own provider
identity from the profile.

## User lifecycle

Bootstrap creates the first administrator. Every later user begins
as a disabled regular user with a registration link that is shown once. Using
the link sets a password and activates the account.

Only an active administrator can promote an active user to administrator or
viewer. Promoting a user to administrator removes viewer status; administrators
cannot also be viewers. The system does not allow an administrator to disable
their own account or the last active administrator. Disabling a user blocks new
logins and revokes their web sessions.

An administrator can edit a user's email or username at any time, including
their own; edits are validated for uniqueness the same way as user creation.
A disabled user can be reactivated, which restores sign-in ability; reactivation
does not touch web sessions since a disabled account has none. Every edit,
disable, and reactivate action produces an audit event.

Password-reset links are single-use, expire after 30 minutes, and place their
secret in the URL fragment. Creating a new link invalidates unused earlier
links. Completing a reset revokes the user's sessions but never reactivates a
disabled account. A signed-in user cannot use a reset link; they must change
their password in the profile or sign out first.

An administrator may use the password-reset delivery operation. If optional
SMTP is configured and accepts the message, Grom sends the existing reset link
to the user's stored email and does not reveal it to the administrator. If SMTP
is disabled or fails, Grom instead reveals that same new link once for manual
delivery. The registration-link flow remains manual. Audit metadata records
only the delivery result and expiry; it never includes the URL, token, SMTP
credential, or recipient address.

## Web sessions

After an email-and-password login, Grom creates an opaque server-side session
and an HTTP-only, SameSite cookie. The default lifetime is 24 hours and can be
configured. Signing out removes the session and clears the cookie. Protected
routes restore the session before navigation.

Cookie-authenticated mutations require an allowed Origin. Requests that have a
session cookie but no Origin are rejected. Failed logins are rate-limited by
resolved client address. Passwords, session secrets, and reset secrets are
stored as Argon2id hashes.

## OpenID Connect single sign-on

Single sign-on is optional and configured only through deployment environment
variables (`GROM_OIDC_*`). It is a second way to create the same opaque web
session as a password login; it never creates registry or MCP credentials.

- Grom uses the authorization-code flow with PKCE (S256) and a nonce. Each
  attempt has a single-use state stored only as a hash, expires after 10
  minutes, and is bound to the starting browser through the HttpOnly
  `grom_oidc` cookie, whose value is also stored only as a hash. The nonce is
  stored only as a digest and compared with the ID token's nonce.
- The ID token signature, issuer, audience, expiry, and nonce are verified.
  Missing email or group claims are read from the userinfo endpoint, whose
  subject must match the ID token.
- A linked identity is matched by issuer and subject. The first sign-in links
  an existing account only when the provider marks the email as verified and
  the account is not already linked to that issuer. Any signed-in user can link
  explicitly from their profile instead; that flow is bound to the user who
  started it, so it works even when the provider email differs or is unverified.
  This is the recommended way for the bootstrap administrator to enable single
  sign-on for their account.
- Unknown identities are refused unless `GROM_OIDC_AUTO_CREATE_USERS=true`,
  which creates an active regular user without a web password. Disabled users
  are always refused; sign-in never reactivates an account.
- A user can unlink their identity only while they also have a web password, so
  an account never loses its last sign-in method. Unlinking first revokes
  every group grant and only then removes the link, so a failure leaves the
  account linked and a retry finishes the revocation.
- OpenID Connect sign-in shares the login failure limiter and is drained by
  backup quiescence. Failures are audited as `identity.login_failed` with
  `method: oidc`; the client secret, codes, tokens, state, nonce, and provider
  response text are never logged, returned, or audited. A link, account, or
  grant committed before a later failure is still audited.

### Group mappings

An administrator maps a provider group to the Grom administrator role, the
Viewer role, or a Reader, Writer, or Admin membership of one project. The
mappings are applied to the groups the provider sends at every sign-in, and to
every linked user's last known groups when a mapping is created or deleted.

- A grant made by a mapping is recorded with source `oidc_group`. Grom revokes
  it when the user leaves the group or the mapping is deleted.
- Roles assigned manually (source `manual`), including the bootstrap
  administrator, are never changed or revoked by a mapping. An administrator
  who changes a group-granted project role or promotes a group-granted user
  turns that grant into a manual one.
- Administrator beats Viewer. For a project, the highest matched role wins.
- Group sync never demotes the last active administrator; the skipped
  revocation is logged and the next sync retries it.
- A mapping change is applied to every linked user first and stored only when
  all of them were updated. Otherwise the change is reverted, the API answers
  `503 oidc_sync_incomplete`, and the request can be retried; the attempted
  and reverted grants are audited.
- Sign-in, profile linking, unlinking, and mapping changes apply groups one at
  a time in the Grom process, reading the current link and groups, so a stale
  sync never restores grants another change revoked.
- Deleting a project deletes its mappings. Changes are audited as
  `projects.membership_upserted`, `projects.membership_removed`,
  `identity.user_promoted_to_system_admin`, `identity.user_promoted_to_system_viewer`,
  and `identity.user_system_role_revoked` with `source: oidc_group`.

## Service accounts and keys

A service account has a display name, unique registry username, optional
description, and disabled state. It gains access only through project
membership. Disabling it blocks the next registry authentication.

Every access key belongs to one service account. Its secret uses the form
grm_<public-id>_<secret>, is shown once, and cannot be retrieved later. An
account can have no more than three active keys; expired or revoked keys no
longer count toward that limit.

Each key has an access level, chosen when it is created and never changed
afterwards. A `registry` key, the default and the only kind that existed
before, exchanges for registry JWTs within the account's project roles and
also authenticates `/mcp`. A `metadata` key authenticates `/mcp` only: the
token endpoint refuses it with the same `401` as an invalid credential, even
when the account is a Writer or Admin, and records the attempt as a failed
registry authentication with reason `metadata_only_key`. Use a metadata key
for an agent or gateway that must read tags and digests but must never pull
or push. An administrator can add the optional `lifecycleConfig` grant when
issuing a `registry` or a `metadata` key. The grant adds only MCP retention
configuration and never changes what the key may do at `/auth/token`. Grom
commits the key and its issuance audit event, which records the access level
and the grant, together before returning the secret. The grant is revoked
with the key.
Keys that existed before access levels were introduced keep
`registry`. Viewer profile tokens are always `registry` (pull-only). Revocation and expiry are checked at the next
token exchange or MCP request, and successful authentication updates last use.
To keep stateless MCP clients cheap, Grom remembers a successful Argon2id key
verification in process memory for up to 60 seconds (at most 1,024 keys). The
entry holds only a SHA-256 digest of the secret bound to the stored hash; the
token row and its owner are still read on every request, so revocation, expiry,
and disabled owners apply immediately. A restart clears the cache. The server
counts active keys across the complete history, not only the current page.

## Viewer profile token

A Viewer can keep one active, named registry credential in their profile. It is
shown once and can be revoked by that Viewer. It authenticates as
the user and grants only pull for projects with explicit membership.

That restriction is absolute: the token cannot grant push or delete, even when
the Viewer also has Writer or Admin project membership. Other user types do not
have personal registry tokens.

## Registry authorization

The token flow applies RBAC on every request:

1. The client receives a Bearer challenge from /v2/.
2. It sends a service-account credential, or an allowed viewer profile token, to
   /auth/token.
3. Grom validates the credential, expiry, revocation, and owner.
4. Each requested scope is evaluated separately; the leading slug locates its
   project. Clients may send one scope per `scope` parameter, as Docker does, or
   several scopes joined by spaces in a single parameter, as ORAS, Helm, and
   OpenTofu do; both forms are expanded identically.
5. Requested actions are intersected with the principal's current role.
6. Grom signs a short-lived JWT containing only the allowed subset.
7. Distribution validates the JWT for the OCI operation.

The JWT lasts five minutes by default and is configurable. Unsupported scopes
are ignored, and mixed requests receive only the allowed subset. There is no
global catalog permission or client-side registry deletion.

A Writer or Admin push can create a missing logical repository when a standard
project already exists. Ordinary pull and Reader requests cannot do that through
the token flow. In a pull-through project, an authorized manifest pull may create
the logical repository and import OCI content through Grom's internal upstream
service; the client still receives only pull permission. An archived repository
blocks new push grants while preserving pull access. In a standard project,
project administrators can unarchive it to restore push grants. Pull-through
repositories never receive push: archiving one keeps serving cached content but
stops imports from the upstream, and unarchiving only resumes those imports.

## MCP access

`/mcp` exposes registry metadata and retention configuration through Model Context
Protocol tools. It accepts only an access key sent as
`Authorization: Bearer grm_<public-id>_<secret>`: a service-account key or a
Viewer profile token. Each request re-validates the key, its expiry and
revocation, and its owner, so a revoked key or disabled account fails on the
next call. The key owner must still be an existing service account or an
installation Viewer.

- Visibility comes only from explicit project membership. An access-key
  principal is never treated as an installation administrator, and a hidden
  project or repository returns the same not-found result as a missing one.
- Any membership role (Reader, Writer, or Admin) can read projects,
  repositories, tags, inventoried artifacts, referrers, and accounted storage
  usage. Lifecycle runs and manual artifact deletions require project Admin,
  exactly as in the web API.
- Project Admins can read and simulate retention rules. Built-in policy
  presets are visible to any authenticated key.
- Only a service-account key with the lifecycle configuration grant and
  current Admin membership in the target project can save editable retention
  rules. Old keys, registry or metadata keys issued without the grant, and
  Viewer profile tokens lack it, including for accounts with project Admin
  membership. Retention rules
  with a tag exclusion are visible to Admins and edited through the web API.
- The same grant and membership allow the optional `schedule` field of
  `replace_retention_config` to opt the repository in or out of scheduled
  retention and to set its per-run limit. Reading it through
  `get_retention_config` or `simulate_retention` needs project Admin only. No
  MCP tool starts a run.
- The save and its audit event commit together. The event identifies the
  actor, credential ID, repository, and policy versions. Policy saves for the
  target repository are rejected while its lifecycle runs. Installation
  administration and destructive operations use the web control plane.
- The lifecycle configuration grant leaves the key's OCI access unchanged. A
  `metadata` key with the grant is still refused at `/auth/token`. A
  `registry` key with the grant receives exactly the pull and push its
  account's project roles allow, never `delete`. Viewer profile tokens still
  grant pull only at `/auth/token` and never carry the grant.

Missing or invalid MCP credentials are audited as `identity.registry_auth_failed`
with `channel: mcp`, never including the presented key. MCP and `/auth/token`
share one failure limiter per resolved client address.

## Protections for sensitive operations

Administrative operations use the current role, never a client-side copy of
permissions. The API verifies that a principal exists before assigning
membership. Project deletion requires no logical repositories. Manifest deletion
and retention execution require a preview, immediate revalidation, policy
checks, and audit history; protected OCI relationships prevent deletion. Blob
collection is separate and reserved for administrators.

Scheduled retention and scheduled garbage collection run as the system
principal (`system`/`grom`), not as the user or key that enabled them. They are
possible only after an operator enables them in the deployment environment,
and scheduled retention also needs a project Admin's opt-in on the repository.
Their audit events record `trigger: scheduled`, and a scheduled retention
run's reason names its maintenance window, so they are distinct from manual
actions.

Audit events cover authentication, users, service accounts, keys, projects,
memberships, password changes, policies, backups, and destructive operations.
They never include passwords, tokens, keys, or Authorization headers.

Installation diagnostics are also administrator-only. They are read-only and
return only component health and safe operational metadata; connection strings,
filesystem paths, certificates, private keys, credentials, and raw dependency
errors are never returned.

The optional Prometheus listener has no principal and no role. It is reachable
only on the dedicated metrics address, never through the public listener.
Grom does not restrict who can reach that address: operators must keep it on
a private network. A static bearer token from `GROM_METRICS_AUTH_TOKEN` or
`GROM_METRICS_AUTH_TOKEN_FILE` is required by the `strict` profile and optional
in the others, where an unset token leaves scrapes unauthenticated. The token
is deployment configuration: it is not an access key, it is not stored in the
database or backups, it never authenticates `/api/v1`, `/auth/token`, `/v2`, or
`/mcp`, and it is never logged. After validation Grom keeps only its SHA-256
digest. Metrics expose project slugs, aggregate counts, and per-project
accounted storage. They never expose usernames, credentials, tags, digests, or
client addresses. The storage gauges cover projects with a ready usage
snapshot, including projects a given operator could not see in the UI. Up to
1,000 of the largest are listed individually and the rest are summed under
`_other`. Anyone who can scrape the listener can therefore read those
projects' names and sizes.

## Implementation reference

| Area | Path |
|---|---|
| Identities, sessions, and credentials | backend/internal/identity/ |
| OpenID Connect sign-in and group mappings | backend/internal/identity/application/oidc.go, backend/internal/identity/infrastructure/oidc/, and backend/internal/httpapi/oidc.go |
| Roles, memberships, and access decisions | backend/internal/projects/ |
| JWT grants and registry gateway | backend/internal/registry/application/token_service.go and backend/internal/registry/infrastructure/distribution/ |
| HTTP routes and application layer | backend/internal/httpapi/ |
| MCP bearer authentication, metadata and retention configuration | backend/internal/httpapi/mcp.go and backend/internal/mcp/ |
| Metrics listener and scrape-token check | backend/internal/platform/telemetry/ |
| Public contract | backend/api/openapi.yaml |
| Generated frontend types | frontend/src/shared/api/generated/ |

## Keeping this document current

Update this document whenever principals, authentication methods, roles, actions,
permission precedence, protected resources, or credential rules change. Update
docs/architecture.md as well when a change affects context boundaries, runtime
flows, or data ownership.
