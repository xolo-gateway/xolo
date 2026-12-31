# Provisionning API — instance administration (management plane)

The Provisionning API lets an external system provision and reconcile a Xolo instance
without any human interaction: a control plane, a Kubernetes operator, a
Terraform provider, an Ansible playbook or a plain script.

It is deliberately **not** part of `/api/v1/`. Its security boundary is
different — instance-wide privileges, no user context — so it lives on its own
listener, on its own port, with its own TLS configuration, its own middleware
chain and its own authentication mechanism.

```
Xolo process
├── http.Server (internal/http)          Web UI, OIDC, /api/v1, LLM proxy
└── provisionning.Server (internal/provisionning)  dedicated listener + port + mutual TLS
        └── handler/v1                   transport only
                └── service.ProvisioningService   (internal/core/service)
                        └── port.ProvisioningTransaction (tenant, org, user, role, domain stores)
```

The resources are nested the way the domain is: a **tenant** owns **domains**,
**organizations** and **users**, an organization owns **members** and **roles**.
The root of `/v1` serves the common contract (idempotent `PUT`s identified by
client-chosen UUIDs, `common.go`); the operations specific to Xolo live under
`/v1/xolo`.

Both servers share the root context of `cmd/server`, and the Provisionning API uses the
**same database** as the public server. Transactional writes use bound stores;
cache invalidation and local events are deferred until commit.

## Authentication

Mutual TLS, and nothing else. There is no OIDC, no session, no cookie and no
user API token on this port, and no Provisionning API endpoint is ever mounted on the
public HTTP port. There is no anonymous fallback.

The listener requires **TLS 1.3**, a client certificate verified against the configured
CA, and **exactly one URI SAN** matching `XOLO_PROVISIONNING_API_AUTHORIZED_URIS`
exactly. The Common Name never authorizes a client. These checks run during the
TLS handshake and in middleware around every route, including health, permissions,
unknown routes and refused methods. HTTP rejections use `403` and
`client_certificate_rejected` in the existing JSON error envelope.

An authorized URI administers the whole instance, with tenant and organization
parent checks. There are no permissions per certificate. Renewing a certificate
with the same authorized URI retains its identity and rate budget.

**Upgrade requirement:** installations already enabling this listener must reissue
client certificates with one URI SAN and configure the allowlist before restarting.
An empty list, duplicate or invalid URI prevents startup. Clients must support TLS 1.3.

TLS material is loaded at startup, before the listener opens: a missing or
inconsistent certificate, key or CA bundle is a startup failure, never a
first-request failure.

## Configuration

| Variable | Default | Description |
|---|---|---|
| `XOLO_PROVISIONNING_API_ENABLED` | `false` | Opens the administration listener |
| `XOLO_PROVISIONNING_API_ADDRESS` | `:3003` | Listen address |
| `XOLO_PROVISIONNING_API_TLS_CERT_FILE` | — | Server certificate (PEM), required when enabled |
| `XOLO_PROVISIONNING_API_TLS_KEY_FILE` | — | Server private key (PEM), required when enabled |
| `XOLO_PROVISIONNING_API_TLS_CLIENT_CA_FILE` | — | Authority verifying client certificates, required when enabled |
| `XOLO_PROVISIONNING_API_AUTHORIZED_URIS` | — | Required comma-separated list of distinct absolute client URIs |
| `XOLO_PROVISIONNING_API_RATE_LIMIT` | `10` | Requests/second per authorized URI, per process |
| `XOLO_PROVISIONNING_API_RATE_BURST` | `20` | Burst allowance per URI |
| `XOLO_PROVISIONNING_API_SHUTDOWN_TIMEOUT` | `10s` | Graceful shutdown budget |
| `XOLO_PROVISIONNING_API_EVENT_RETENTION` | `720h` | History kept in the event feed, `0` for unlimited; applies even when the listener is disabled |

The rate and burst apply to each process: with N replicas, a given URI gets N times the configured values.

Multi-tenancy is configured on the instance, not on this API:

| Variable | Default | Description |
|---|---|---|
| `XOLO_MULTITENANCY_ENABLED` | `false` | Allows more than one tenant and routes requests through domains |
| `XOLO_MULTITENANCY_HOST_PATTERN` | — | Upgrade only: expanded once into one domain per existing tenant, see [Domains and routing](#domains-and-routing) |
| `XOLO_MULTITENANCY_DEFAULT_TENANT_SLUG` | `default` | The tenant served when multi-tenancy is disabled |

Webhooks have their own variables, see [Webhooks](#webhooks).

## Common contract

| Method | Route | Body |
|---|---|---|
| `GET` | `/v1/manifest` | — returns `{"name","version","contract_version","capabilities"}` |
| `PUT` | `/v1/tenants/{tenantID}` | `{"slug","name","status"}` |
| `PUT` | `/v1/tenants/{tenantID}/domains/{hostname}` | `{"status"}` |
| `PUT` | `/v1/tenants/{tenantID}/organizations/{orgID}` | `{"slug","name","status"}` |
| `PUT` | `/v1/tenants/{tenantID}/members/{memberID}` | `{"email","tenant_role","status"}`, optional `"display_name"`, `"locale"` and `"identity"` |
| `PUT` | `/v1/tenants/{tenantID}/organizations/{orgID}/members/{memberID}` | `{"role","status"}` |
| `PUT` | `/v1/tenants/{tenantID}/organizations/{orgID}/teams/{teamID}` | `{"slug","name","status"}` |
| `PUT` | `/v1/tenants/{tenantID}/organizations/{orgID}/teams/{teamID}/members/{memberID}` | `{"status"}` |
| `DELETE` | `/v1/tenants/{tenantID}/domains/{hostname}` | — removed at once, `204` |
| `DELETE` | `/v1/tenants/{tenantID}/organizations/{orgID}/members/{memberID}` | — removed at once, `204` |
| `DELETE` | `/v1/tenants/{tenantID}/organizations/{orgID}/teams/{teamID}`, `…/teams/{teamID}/members/{memberID}` | — removed at once, `204` (Xolo extension) |
| `DELETE` | `/v1/tenants/{tenantID}`, `…/organizations/{orgID}`, `…/members/{memberID}` | — deletion recorded, purged later: see [Resource lifecycle](#resource-lifecycle) |

Each of these resources is also readable, listable and followed through the
event feed: see [Reads, conditions and synchronization](#reads-conditions-and-synchronization).
`capabilities` lists `adoption`, `business_resources`, `conditional_writes`,
`events`, `identity`, `ownership` and `reads`, plus `webhooks` and `lifecycle`
when enabled.
Treat it as a set: its order is not significant.

- **Identifiers** are canonical lowercase UUIDs chosen by the client. Anything
  else is refused with `400 invalid_parameter`. A member is a user: `memberID`
  is the user identifier.
- **Every `PUT` answers `200`**, creation included, with the stored
  representation and its `ETag`. A `PUT` identical to the stored state changes
  nothing, writes no audit and keeps its `ETag`, so a client can replay its
  whole desired state.
- **A `PUT` replaces the representation.** An omitted `display_name` or
  `locale` is empty, and left out of the representation.
  An omitted `identity` is kept, see [Declared identity](#declared-identity).
  Fields outside the contract — descriptions, currencies, sign-in links,
  platform roles, custom roles — are never touched.
- **Values:** `status` is `active` or `suspended`; `tenant_role` is `owner` or
  `member`; an organization `role` is `owner`, `admin` or `member`. Slugs are
  lower-cased; names are 1 to 200 characters without control characters.
- **Bodies** are one JSON object of strings (except the member `identity`) with `Content-Type: application/json`
  (otherwise `415 unsupported_media_type`), at most 1 MiB. An unknown field, a
  non-string value or invalid Unicode is `400 invalid_json`; a missing required
  field or a `null` is `400 invalid_representation`. The `PUT`s accept no
  query parameter (`400 invalid_parameter`).

### Tenants

`PUT /v1/tenants/{tenantID}` creates the tenant or renames it: slug and name
change freely, domains stay attached. Creating a second tenant is refused with
`409` while `XOLO_MULTITENANCY_ENABLED` is false. The `default` tenant keeps its
slug and stays `active`: it is the tenant every single-tenant instance resolves
to. Its identifier is read with `GET /v1/xolo/tenants?slug=default`.

A `suspended` tenant answers `404` on all its domains.

### Organizations

`PUT …/organizations/{orgID}` creates the organization with its builtin roles,
or updates its slug, name and status. An organization identifier already used
by another tenant is a `409`.

### Members

`PUT …/members/{memberID}` creates the member or updates it: email, display
name, locale, tenant role, status and declared identity. `suspended` deactivates
the account. The platform roles are never modified.

**`locale`** is the language the person chose for the interface. It is trimmed,
never re-cased, and must then be empty or a canonical language tag: 2 or 3
lowercase letters, optionally a script (`-Hant`), optionally a region (`-BR`,
`-419`), 12 bytes at most. `fr-FR` is valid; `fr-fr`, `FR`, `fr_FR` and any
variant, extension or private-use subtag are `400 invalid_representation`. A
valid tag Xolo does not offer, such as `pt-BR`, is kept and returned as is: the
web UI is served in the closest language it supports (`fr-CA` in French), or as
when the member chose none (see [Language chosen in Xolo](#language-chosen-in-xolo)).
It is stored with the member's preferences.

**A member can be provisioned ahead of their first sign-in.** A `PUT` on an
unknown identifier creates the account with the platform `user` role, linked to
no sign-in yet: its first sign-in links it, through its declared identity or a
verified email (see below). An email that another account of the tenant already
holds, whatever its case, is refused with `409 conflict`. An API token keeps
designating its owner, linked or not.

`tenant_role` declares the tenant owners; it grants no platform privilege. A
tenant always keeps one active owner once it has one: demoting or suspending the
last one is refused with `409 last_owner`.

**Platform administrators are protected.** Any `PUT` that would change an
account holding the platform `admin` role — email, display name, locale,
status, tenant role or identity — is refused with `409 platform_admin_protected`; an identical
`PUT` still answers `200`. The same protection applies to
`PUT /v1/xolo/tenants/{tenantID}/users`. A sign-in never attaches a platform
administrator to a new identity either, neither through a declaration nor
through an email. Provisioning never acts on platform-wide privileges.

### Declared identity

The optional `identity` field designates the sign-in of a member:

```json
{"email":"jane@corp.tld","tenant_role":"member","status":"active",
 "identity":{"issuer":"https://id.corp.tld/realms/main","subject":"6f0c2a1e"}}
```

| `identity` | Effect |
|---|---|
| absent | The declared identity and the sign-in link are kept: a client unaware of the field never detaches anybody. |
| `null` | The declared identity is removed and the sign-in link detached. The member signs in again only through a new declaration or a verified email. |
| object | The identity is declared. A member already linked to another sign-in is refused with `409 conflict`: to move an account to another provider or identity, send `null`, then the new identity. |

- `issuer` is an exact HTTPS URL of at most 2048 bytes, with a host and without
  userinfo, query, fragment, surrounding whitespace or control characters.
  `subject` is an exact UTF-8 string of 1 to 255 bytes without control
  characters. Nothing is normalized: case, spaces and a trailing slash are
  significant. Any other value — `{}`, a missing, empty or extra field, a
  non-string — is `400 invalid_representation`. Xolo calls no issuer.
- An identity designates at most one member **per tenant**, declared or already
  linked: declaring an identity another member holds is `409 conflict`. The same
  identity can own a different member in each tenant.
- `GET`, lists and the `ETag` include the declared identity. Events carry keys
  and ETags only, never the identity.

**At sign-in**, Xolo resolves the account in this order:

1. the account already linked to that sign-in;
2. the member whose declared identity is the issuer and subject the identity
   provider proved;
3. the only account of the tenant holding that email, compared regardless of
   case, when the identity provider asserts it verified (`email_verified`, or
   `verified_email` for Google) and the account is linked to no sign-in and
   declares no identity;
4. otherwise a new account, under `XOLO_HTTP_AUTHN_AUTO_CREATE_USERS`, the
   default administrators and pending invitations, as before.

A sign-in matches a declared identity only when its provider proves the issuer:
named OIDC providers and Gitea with a discovery document (the discovered
`issuer`), Google (`https://accounts.google.com`), and the token authenticators
of these providers. GitHub OAuth and a Gitea without discovery prove none: their
members sign in through a verified email.

Nothing is ever merged nor reassigned. Several accounts whose emails differ
only by case refuse the attachment, and are left as they are; a conflicting
identity never falls back on the email. A refused sign-in answers `409` and
records an `auth.login.failed` event. A request of an already linked account
only reads it: no transaction, no lock. Linking a sign-in changes no projection
and publishes no event.

Known limits: the default administrators (`XOLO_HTTP_AUTHN_DEFAULT_ADMINS`) are
recognized by the email the identity provider returns, verified or not; and each
sign-in still copies the email and display name the identity provider returns
onto the account, unless the control plane owns the members (see *Managed
members*).

### Memberships

`PUT …/organizations/{orgID}/members/{memberID}` adds the member to the
organization or updates the membership. `role` sets the builtin role of the
membership; custom roles assigned through `/v1/xolo` are kept. A `suspended`
membership grants no access to the organization and is kept with its roles.

An organization always keeps one active owner once it has one: demoting or
suspending the last one is refused with `409 last_owner`. An organization or a
member of another tenant is a `404 parent_not_found`.

### Teams

`PUT …/organizations/{orgID}/teams/{teamID}` creates a team of the
organization or changes its slug, name or status. Teams are flat. The slug is
unique in the organization and is the team segment of model names
`<org>/<team>/<model>`: a new or changed slug is checked like the slug of a
new team (`409 conflict` when a model name of the organization starts with
`<slug>/`), and clients storing model names with the former slug stop
resolving them. A team UUID is global: one held by another organization is a
`409 conflict`. A `PUT` never touches the settings of the team, see
[Business resources](#business-resources); a new team has none.

`PUT …/teams/{teamID}/members/{memberID}` places a member of the organization
in the team, or changes its status. The member needs an organization
membership, whatever its status, and the team must belong to the
organization: otherwise `404 parent_not_found`. A team membership has no role
in the common contract: a new one holds no team role, an existing one keeps
its roles.

A `suspended` team, or a `suspended` team member, grants nothing through the
team: no model, no team role, no share of the team budget. Members, roles and
settings are kept. Suspension never cascades. Removing an organization
membership removes the member from its teams, and publishes
`team_membership.deleted.v1`. `DELETE` of a team or a team membership is an
extension of the common contract: immediate, idempotent, under optional
`If-Match`. A team an application is bound to, or alone holding a middleware,
is not deleted (`409 conflict`).

## Domains and routing

`PUT /v1/tenants/{tenantID}/domains/{hostname}` declares a hostname of the tenant
or changes its status. The hostname must already be in lower case, without port
or IP literal (`400 invalid_hostname` otherwise), and belongs to at most one
tenant (`409` otherwise). A tenant may own several domains.

With `XOLO_MULTITENANCY_ENABLED=true`, the public server routes each request
through these domains: the request host must be an `active` domain of an
`active` tenant, otherwise the request answers `404`. Links, redirects and OAuth
callbacks keep the scheme, port and path of `XOLO_HTTP_BASE_URL` and take the
domain as host. On a single-tenant instance domains are stored but not used for
routing.

On the first multi-tenant startup of an upgraded instance,
`XOLO_MULTITENANCY_HOST_PATTERN`, when set, is expanded once into one `active`
domain per existing tenant, so every tenant stays reachable on its former
hostname. The expansion never runs again: tenants created afterwards need their
domains declared through the API, and the variable can be removed. A hostname
already declared is kept and logged, never reassigned.

## Reads, conditions and synchronization

Every resource of the common contract has a **projection**: the representation
its `PUT` answers, kept in the same transaction as the resource. Every change
of a projection, whatever its origin — this API, the web UI, a sign-in, an
accepted invitation, a deletion — receives the next position of a single
**event feed** and publishes one event.

| Method | Route | Answer |
|---|---|---|
| `GET` | `/v1/tenants/{tenantID}`, `…/domains/{hostname}`, `…/organizations/{orgID}`, `…/members/{memberID}`, `…/organizations/{orgID}/members/{memberID}`, `…/organizations/{orgID}/teams/{teamID}`, `…/teams/{teamID}/members/{memberID}` | The representation, with its `ETag` header |
| `GET` | `/v1/tenants`, `…/domains`, `…/organizations`, `…/members`, `…/organizations/{orgID}/members`, `…/organizations/{orgID}/teams`, `…/teams/{teamID}/members` | `{"items":[{"key","representation","etag"}],"next_cursor"}` |
| `GET` | `/v1/events/cursor` | `{"cursor"}`: the current end of the feed |
| `GET` | `/v1/events?cursor=` | `{"items":[…],"next_cursor","has_more"}` |

### ETags and conditional writes

- **The ETag is a revision**, `W/"<n>"`: the feed position of the last change
  of the representation. Revisions are persisted and strictly increase across
  the whole instance; they never depend on a clock, so a clock step or a skew
  between replicas never brings an ETag back, and neither does deleting then
  recreating a resource. Existing resources received their own revision on
  upgrade. ETags are opaque validators: compare them, do not compute them.
- A `PUT` answers the projection written by its own transaction and its `ETag`.
  A `PUT` that changes nothing keeps the revision.
- **`If-Match`** on a `PUT` is checked within the mutation transaction, before
  any write: `*` or a comma-separated list of ETags, compared weakly. A stale
  condition answers `412 precondition_failed`, even for a body identical to the
  stored state; `*` on a missing resource is a `412` as well. Without `If-Match`
  the write is unconditional. Of two writers holding the same ETag, exactly
  one succeeds. A malformed condition, or any `If-None-Match`, is
  `400 invalid_precondition`.

### Lists and cursors

- A collection is the path of its unit resource without the last segment.
  Lists accept only `limit` (1 to 1000, default 100) and `cursor`, once each
  (`400 invalid_parameter` otherwise); unit reads, `/v1/manifest` and
  `/v1/events/cursor` accept no query parameter.
- Items are ordered by the bytewise order of their key. A page is not a
  snapshot of the collection: changes committed during an enumeration are
  caught by the feed. There is no total count.
- `next_cursor` is `null` on the last page. Cursors are signed with a secret of
  the instance and bound to the collection, its parents and the limit: an
  altered cursor, or one used for another collection, limit or the feed,
  answers `400 invalid_cursor`. A list cursor expires 24 hours after the first
  page, without renewal (`410 cursor_expired`). Cursors are opaque but not
  encrypted.
- An unknown parent answers `404 parent_not_found` on a list and `404
  not_found` on a unit read.

### Event feed

Events follow a closed [CloudEvents 1.0](https://cloudevents.io) profile, and
carry no representation and no personal data:

```json
{"specversion":"1.0","id":"…","source":"urn:uuid:…","type":"organization.updated.v1",
 "time":"…","datacontenttype":"application/json","sequence":"42","requestid":"…",
 "data":{"resource_type":"organization","key":{"tenant_id":"…","organization_id":"…"},"etag":"W/\"42\""}}
```

- `type` is `<resource_type>.created.v1`, `.updated.v1` or `.deleted.v1`, with
  `resource_type` one of `tenant`, `tenant_domain`, `organization`, `member`,
  `organization_membership`, `team`, `team_membership` and the business
  families `provider`, `llm_model`, `custom_role`, `virtual_model`,
  `middleware`, `personal_virtual_model`, `team_settings`, `application`,
  `quota` and `alert`. A team key is `{"tenant_id","organization_id","team_id"}`, a
  team membership key adds `member_id`. A deletion carries no `etag`.
- **One event per resource and per commit.** A no-op or a rolled back
  transaction publishes nothing. Within a commit, deletions come first, from
  children to parents, then creations and updates from parents to children.
- `sequence` orders events **in commit order**: a position is visible only once
  every lower position is either visible or rolled back, so a consumer never
  skips an event by resuming after the last position it read. Positions have
  gaps. `time` is informative only. `requestid` is the `X-Request-ID` of the
  provisioning request, or a generated correlation for other changes.
- `has_more=false` means the page reached the end of the feed; its
  `next_cursor` resumes there. Event cursors never expire by themselves.
- Application shadow users are not members: they are neither projected nor
  writable through `PUT …/members/{memberID}`.

**Consumer algorithm.**

1. Capture a cursor with `GET /v1/events/cursor`, **before** the inventory.
2. Enumerate `/v1/tenants`, then the domains, organizations, members and
   memberships of each tenant, the teams of each organization with their
   memberships, and the [business resources](#business-resources) you follow.
3. Poll `GET /v1/events?cursor=`; for each event, read the resource again and
   apply its current representation (`404` means it is gone). Deduplicate
   events by `(source, id)`; never let a read issued earlier overwrite the
   result of a later one.
4. Persist the applied state, **then** the `next_cursor`. A crash in between
   replays events, which is harmless.
5. On `410 cursor_expired`, rebuild into a new generation from step 1, and
   switch over only once it is complete.

### Retention

`XOLO_PROVISIONNING_API_EVENT_RETENTION` (default `720h`, `0` keeps every
event) removes, every hour, the oldest events created before the retention
period. The removal stops at the first event kept, so a clock step back never
removes an event that follows a retained one. A cursor older than the removed
events answers `410 cursor_expired`. Retention runs even when the listener is
disabled, since changes are published in any case. Only this retention ever
removes events: deleting resources never invalidates other consumers' cursors.

### Storage and costs

- The source of the feed and the secret signing cursors are stored in the
  database: back them up with it. Restoring another database invalidates
  cursors (`400 invalid_cursor`) and changes the `source`: consumers rebuild.
- A transaction takes the **feed lock** only when it changes a projection, at
  its very end, and holds it until commit; on PostgreSQL it is an advisory lock
  next to a sequence. Reads, no-ops, sign-ins that change nothing and the LLM
  proxy never take it. Projection changes are thereby serialized for the short
  time of their commit: this trades write throughput for a feed in which a reader never skips a committed event. Positions can still have gaps.

## Webhooks

Webhooks push the events of the [feed](#event-feed) to HTTPS receivers, as
they are committed. They are a notification, not a source of truth: a consumer
keeps its own checkpoint in the feed, polls `/v1/events` on startup, after a
reconnection and periodically, and never advances that checkpoint because of a
webhook. A lost webhook therefore never loses a change.

Webhooks are disabled by default. The delivery worker runs in every process
where `XOLO_WEBHOOKS_ENABLED=true`, whether or not the provisioning listener is
enabled there; subscriptions are managed through the listener.

| Variable | Default | Description |
|---|---|---|
| `XOLO_WEBHOOKS_ENABLED` | `false` | Runs the preparation, delivery and cleanup of webhooks, and announces `webhooks` in the manifest |
| `XOLO_WEBHOOKS_ALLOWED_ORIGINS` | — | Required: comma-separated HTTPS origins (`https://host[:port]`, no path) a subscription may target |
| `XOLO_WEBHOOKS_ALLOW_PRIVATE_NETWORKS` | `false` | Also allows loopback and private addresses |
| `XOLO_WEBHOOKS_TLS_CA_FILE` | — | Additional trusted authorities (PEM); the system ones stay trusted |
| `XOLO_WEBHOOKS_WORKERS` | `2` | Concurrent deliveries per process, 1 to 16 |
| `XOLO_WEBHOOKS_POLL_INTERVAL` | `1s` | Preparation and polling interval, 100 ms to 1 minute |
| `XOLO_WEBHOOKS_QUEUE_CAPACITY` | `10000` | Deliveries waiting or in flight on the instance |
| `XOLO_WEBHOOKS_SUBSCRIPTION_CAPACITY` | `1000` | Deliveries waiting or in flight for one subscription, at most the queue capacity |

### Subscriptions

| Method | Route | Answer |
|---|---|---|
| `GET` | `/v1/xolo/tenants/{tenantID}/webhooks` | `{"items":[…]}` |
| `GET` | `/v1/xolo/tenants/{tenantID}/webhooks/{subscriptionID}` | The subscription |
| `PUT` | `/v1/xolo/tenants/{tenantID}/webhooks/{subscriptionID}` | Creates or replaces it: `200` and the subscription |
| `DELETE` | `/v1/xolo/tenants/{tenantID}/webhooks/{subscriptionID}` | Deletes it with its deliveries: `204` |
| `POST` | `/v1/xolo/tenants/{tenantID}/webhooks/{subscriptionID}/reset` | `{"acknowledgeLoss":true}`: drops its deliveries and resumes at the end of the feed, `204` |
| `GET` | `/v1/xolo/tenants/{tenantID}/webhooks/{subscriptionID}/deliveries` | The latest 100 deliveries, without the event nor the response |

```json
{"destination":"https://hooks.example.com/xolo","events":["organization.updated.v1","organization.deleted.v1"],
 "enabled":true,"secrets":["whsec_…"]}
```

- A subscription delivers the events of **its tenant only**. Its identifier is a
  UUID chosen by the client and unique on the instance: it never moves to
  another tenant (`409 conflict`), and a subscription of another tenant answers
  `404 not_found`. A tenant holds at most 10 subscriptions
  (`409 webhook_capacity`).
- `events` is `["*"]` or a list of up to 20 distinct event types of the feed.
  `destination` must belong to an allowed origin.
- `secrets` holds one secret, or two distinct ones during a rotation: base64,
  optionally prefixed with `whsec_`, of 32 to 64 random bytes generated by the
  client. They are required at creation; omitting them on a later `PUT` keeps
  the stored ones. They are never returned: the subscription only shows
  `secretCount`. They are encrypted with `XOLO_SECRET_KEY` and bound to their
  tenant and subscription: back up that key with the database.
- A new subscription starts at the end of the feed: rebuild the consumer state
  first, then rely on notifications.
- `enabled: false` pauses the subscription without losing its position.
  Destination and secret changes apply to the deliveries already queued.
- Every subscription write is audited with the caller and the `X-Request-ID`,
  never with its secrets.

### Delivery

Each attempt is an HTTPS `POST` of the exact event of the feed, following
[Standard Webhooks](https://www.standardwebhooks.com):

| Header | Value |
|---|---|
| `Content-Type` | `application/cloudevents+json` |
| `webhook-id` | The `id` of the event, the same for every attempt |
| `webhook-timestamp` | Unix seconds of this attempt |
| `webhook-signature` | `v1,<base64 HMAC-SHA256 of "<id>.<timestamp>.<body>">` for each secret, separated by spaces |

A receiver verifies one of the signatures on the raw body before decoding it,
refuses a timestamp more than five minutes away, deduplicates on
`(source, id)` and answers a `2xx` once the event is durably accepted.

- **At least once, in no guaranteed order.** A retry, a crash after the
  receiver's answer or two replicas may repeat an event; use `sequence` to order
  and the unit `GET` to read the current state.
- A `2xx` acknowledges the delivery; its body is read up to 64 KiB and
  discarded. Redirects are not followed. Anything else is retried after 5, 10,
  20… seconds, at most one hour apart, for at most 12 attempts or 24 hours; the
  delivery then becomes `failed`. Reconcile through the feed.
- A delivery is leased for 30 seconds: a worker that stops mid-attempt, on any
  replica, leaves it to another one once the lease expires. A late result never
  overwrites a newer attempt.
- Deliveries are copies of their event: the retention of the feed never removes
  a queued delivery. Finished deliveries are kept seven days for diagnostics.
- The workers never take the feed lock: they read the feed of their tenant
  only, and the request path never waits for them.

### Destinations

Only the allowed origins are reachable. Every address the name resolves to is
checked when connecting, and the checked address is the one dialled, so a name
cannot be rebound in between. Link-local addresses — cloud metadata endpoints
included —, multicast, unspecified, shared and special-use ranges are always
refused; loopback and private addresses only with
`XOLO_WEBHOOKS_ALLOW_PRIVATE_NETWORKS=true`. Proxies of the environment are
ignored and certificates are always verified. Restrict the outgoing traffic of
the process with a firewall as well.

### States and recovery

| `state` | Meaning |
|---|---|
| `ready` | Up to date, or catching up |
| `backpressure` | The queue capacity is reached: preparation pauses at its position and resumes when deliveries finish. Only waiting and in-flight deliveries count, and a subscription can only fill its own share |
| `history_lost` | The [retention](#retention) removed events the subscription had not prepared yet, typically after a long pause. It never skips them silently: rebuild the consumer, then reset the subscription |

A suspended tenant receives nothing: its subscriptions keep their position and,
at reactivation, also deliver the events published during the suspension. A pause — disabled subscription or
suspended tenant — longer than the retention ends in `history_lost`, since
the events removed by the retention can no longer be read, so the instance
cannot tell whether one of them concerned the subscription. Deleting a tenant deletes its
subscriptions and deliveries. The retention of the whole feed is the only
thing that can move a subscription to `history_lost`.

### Monitoring

| Metric | Meaning |
|---|---|
| `xolo_webhook_attempts_total` | Attempts of this process |
| `xolo_webhook_failures_total{reason}` | Failures of this process, by diagnostic |
| `xolo_webhook_queue{state}` | Deliveries of the database, by state |
| `xolo_webhook_lag_seconds{stage}` | Age of the oldest event not yet prepared (`materialization`) or delivered (`delivery`) |
| `xolo_webhook_history_lost`, `xolo_webhook_backpressure` | Subscriptions in that state |

The gauges describe the whole database and are sampled by every process: take
their maximum across replicas, not their sum. No label carries a tenant, a
destination or an event. Alert on a lasting lag, on failures and on any
`history_lost`.

## Xolo extensions

The operations specific to Xolo live under `/v1/xolo`. Their payloads are JSON
in camelCase, timestamps are RFC 3339, collections are returned as
`{"items": […], "page": 1, "limit": 50, "total": 123}`, and unknown fields are
rejected.

| Method | Route | Notes |
|---|---|---|
| `GET` | `/v1/xolo/healthz` | Behind mutual TLS as well |
| `GET` | `/v1/xolo/permissions` | The RBAC catalog: the only source of valid permission codes |
| `GET` | `/v1/xolo/tenants` | `?slug=` for an exact lookup, otherwise `?page=&limit=` |
| `GET` | `/v1/xolo/tenants/{tenantID}` | |
| `PATCH` | `/v1/xolo/tenants/{tenantID}` | `name`, `description`, `active` |
| `GET` | `/v1/xolo/tenants/{tenantID}/organizations` | `?slug=` for an exact lookup, otherwise `?page=&limit=` |
| `GET` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}` | |
| `PATCH` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}` | `name`, `description`, `active`, `currency`, `shareQuotaEqually` |
| `GET` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}/members` | Paginated |
| `GET` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}/members/{membershipID}` | |
| `PUT` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}/members/{membershipID}/roles` | Full replacement of the role set |
| `GET`, `POST`, `PUT`, `DELETE` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}/roles[/{key}]` | Custom roles, see [Business resources](#business-resources) |
| `GET` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}/roles/builtin` | Builtin roles |
| `GET` | `/v1/xolo/tenants/{tenantID}/users` | `?provider=&subject=` for an exact lookup, otherwise `?search=&active=&page=&limit=` |
| `PUT` | `/v1/xolo/tenants/{tenantID}/users` | Idempotent upsert on `(provider, subject)`: `201` when created, `200` otherwise |
| `GET` | `/v1/xolo/tenants/{tenantID}/users/{userID}` | |
| `GET` | `/v1/xolo/ownership` | Effective write authority of each family |
| `GET` | `/v1/xolo/adoption/export` | Adoption export, NDJSON stream, see [Write authority, adoption and detachment](#write-authority-adoption-and-detachment) |

Users hang from the tenant because `(provider, subject)` is only unique within
one: the same person signing in on two tenants owns two distinct accounts.

## Business resources

Ten families specific to Xolo follow the same contract as the common
families: unit reads with an `ETag`, paginated lists, conditional `PUT`s and
events. `llm_model` and `personal_virtual_model` are read-only: no `PUT` nor
`DELETE` (`405`), see [LLM models](#llm-models) and
[Personal models](#personal-models). The manifest announces `business_resources`.

| Method | Route |
|---|---|
| `GET`, `GET`, `PUT`, `DELETE` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}/roles[/{key}]` |
| `GET`, `GET`, `PUT` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}/team-settings[/{teamID}]` |
| `GET`, `GET`, `PUT`, `DELETE` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}/applications[/{key}]` |
| `GET`, `GET`, `PUT`, `DELETE` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}/alerts[/{key}]` |
| `GET`, `GET`, `PUT`, `DELETE` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}/providers[/{key}]` |
| `GET`, `GET` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}/llm-models[/{key}]` |
| `GET`, `GET` | `/v1/xolo/tenants/{tenantID}/members/{memberID}/personal-models[/{key}]` |
| `GET`, `GET`, `PUT`, `DELETE` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}/virtual-models[/{key}]` |
| `GET`, `GET`, `PUT`, `DELETE` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}/middlewares[/{key}]` |
| `GET`, `GET`, `PUT` | `…/virtual-models/{key}/nodes[/{nodeID}]`, `…/middlewares/{key}/nodes[/{nodeID}]`, see [Virtual models and middlewares](#virtual-models-and-middlewares) |
| `GET`, `GET`, `PUT`, `DELETE` | `/v1/xolo/tenants/{tenantID}/quotas[/{key}]` |
| `POST` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}/roles` — creates a custom role under a key chosen by the server; answers `201` with `{key, representation, etag}` |
| `GET` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}/roles/builtin` — the builtin roles, `{"items":[{"id","builtin_kind","name"}]}`, for `PUT …/members/{membershipID}/roles` |

Representations are snake_case and complete: every field is required, `null`
only where shown.

| Family | Representation |
|---|---|
| `custom_role` | `{"name","description","permissions":[…]}` |
| `team_settings` | `{"description","share_quota_equally","model_grants":[{"model_id","kind"}],"middleware_ids":[…],"member_roles":[{"user_id","role_ids":[…]}]}` |
| `application` | `{"name","description","active","role_ids":[…],"team_id"}` |
| `quota` | `{"scope","scope_id","currency","daily_budget","monthly_budget","yearly_budget"}`, budgets in microcents or `null`, plus an optional `"cascade"` (`free`, `capped` or `split`; when omitted, `split` for a new organization quota, the current one for an existing organization quota, `free` otherwise) |
| `alert` | `{"name","description","scope","owner_id","query","aggregation","window_seconds","comparator","threshold","for_seconds","enabled"}` |
| `virtual_model` | `{"name","description","catalog_overrides","graph","published"}`, `catalog_overrides` `null` or `{"contextWindow","maxOutputTokens","capabilities"}`, as in the web UI, `published` optional (absent, the virtual model is published) |
| `middleware` | `{"name","description","enabled","priority","applies_to_all","targets":[{"kind","id"}],"graph"}` |
| `llm_model` | `{"provider_id","proxy_name","kind","enabled","published"}`, read-only |
| `personal_virtual_model` | `{"name","description","team_id","catalog_overrides","graph"}`, read-only, under a member |
| `provider` | `{"name","type","base_url","active","currency","cloud_tier","billing_mode","subscription_plan","retry_config","rate_limit_config"}`, the last three `null` or objects, plus the write-only `"api_key"` and the optional `"request_headers"`: `null` or `{"headers":{"Name":"value"},"session_header":"x-opencode-session"}`, the headers a gateway requires (empty values and credential, cookie, framing and forwarding headers are refused) |

- **Keys.** A new resource is created under a canonical UUID chosen by the
  client. A resource created from the web UI keeps its local identifier, which
  reads and updates accept; it never creates one. Events and list items carry
  the key in `key.resource_id`, with `key.organization_id` except for quotas.
- **Parents.** Every reference is checked in the transaction of the write. A
  model grant designates a model of the organization (and, for an LLM model,
  a provider of the organization); `role_ids` are roles of the organization; a
  quota caps an organization of the tenant, an application or a team of one of
  its organizations, a member of one of its organizations (scopes `user` and
  `org_member`, `scope_id` `<organization_id>:<user_id>`, a bare user id is
  `422`) or a member of a team (scope `team_member`, `scope_id`
  `<team_id>:<user_id>`); binding an application to a team, or unbinding it,
  is checked against the `split` cascade of its organization, which reserves
  the team envelopes (issue #299); the owner of an alert is an active
  member of the organization, required for a `personal` alert. A missing or
  foreign parent is `404 parent_not_found`; a resource of another organization
  or tenant is `404 not_found`, like a missing one.
- **Team settings** exist exactly when their team does: the common contract
  creates and deletes the team, a settings `PUT` on a missing team is `404
  parent_not_found`, and the collection has no `DELETE`. `member_roles` lists
  the team members holding roles on the team scope; a member left out, or
  listed with no role, holds none. A user who is not a team member is `404
  parent_not_found`; a builtin role is `422`. Their write authority is the one
  of the `team` family.
- **Immutable fields.** The `scope` and `scope_id` of a quota and the `scope`
  and `owner_id` of an alert never change (`409 conflict`). A scope holds one
  quota: another key on the same scope is `409 conflict`.
- **Normalization.** Permissions, grants and role identifiers are sorted and
  deduplicated: a replay in another order is a no-op.
- **Runtime state stays out.** A quota `PUT` keeps the spend already recorded.
  The evaluation state of an alert is neither returned nor published; a change
  of the alert restarts it from `ok`, as an edit in the web UI does. Builtin
  roles are not part of the collection: writing one is `409 conflict`.
- **Provider keys are write-only.** `api_key` is required at creation and kept
  when omitted. It is encrypted with `XOLO_SECRET_KEY` and never appears in a
  response, a projection, an event nor in clear in the audit: a rotation
  changes no `ETag` and publishes no event, but the audit records the change
  of a fingerprint of the ciphertext. It is a write to the family all the
  same: an authority that does not own providers (`XOLO_OWNERSHIP`) can not
  rotate a key, here nor in the web UI, the provider's own or one of the
  other keys the web UI holds for it (`403 ownership_denied`); writing the
  same key again stays accepted. The same check applies when a write of a
  virtual model or a middleware changes the secrets of its plugin nodes,
  those an administrator sets from the UI of a plugin included (see
  [Plugin node secrets written by a plugin](#plugin-node-secrets-written-by-a-plugin)).
- **Deletions are immediate**: `DELETE …/{key}` answers `204`, with an
  optional `If-Match`, and publishes `<family>.deleted.v1`. Deleting a missing
  resource, or one of another organization, changes nothing, unless `If-Match`
  designates a revision (`412`). Deleting an application removes its role
  assignments, tokens and quota; a provider its models; a quota keeps the
  spend recorded on its scope. A builtin role is refused (`409 conflict`). A
  frozen scope refuses them all (`409 resource_deleted`). They do not depend
  on `XOLO_LIFECYCLE_ENABLED`. Application tokens stay managed locally.
- The web UI writes publish their events as well. Migration `202610120001`
  projects the existing business resources without publishing any event;
  like the previous ones, it requires every server to be stopped.
- Migration `202610200001` moves teams to the common contract, also with every
  server stopped. Teams and team members gain a status, `active`. A team
  created locally with an xid gets a UUID: what is bound to it (grants,
  middlewares, members, roles, applications, tokens, invitations, personal
  models, usage records, budgets) follows, and the feed publishes the deletion
  of the former key and the creation of the new one. Every team is then
  published as `team`, `team_settings` and `team_membership` resources; the
  former `/v1/xolo/…/teams` route, which embedded the members, is gone.

A write through this listener invalidates the caches of every instance
sharing the database: a deactivated application's tokens stop authenticating
within `XOLO_STORAGE_DATABASE_CACHE_COHERENCE_INTERVAL` (1 s by default), or
within the cache TTL when that interval is `0`.

### Virtual models and middlewares

Virtual models and middlewares carry a pipeline graph, edited as a whole by
their `PUT` or node by node:

| Method | Route |
|---|---|
| `GET` | `…/virtual-models/{key}/nodes`, `…/middlewares/{key}/nodes` — `{"items":[{"id","type","data","secret_keys":[…]}]}`, sorted by ID |
| `GET` | `…/virtual-models/{key}/nodes/{nodeID}`, `…/middlewares/{key}/nodes/{nodeID}` — one node |
| `PUT` | `…/virtual-models/{key}/nodes/{nodeID}`, `…/middlewares/{key}/nodes/{nodeID}` — `{"data":{…},"secrets":{"name":"value"}}`, `secrets` optional |

- **Graph.** `graph` is `{"nodes":[{"id","type","position":{"x","y"},"data"}],"edges":[{"id","source","source_port","target","target_port"}]}`.
  `type` is one of `generator`, `sink`, `model`, `value`, `model_ref`,
  `compare`, `select`, `math`, `sample`, `context`,
  `date_range`, `trace`, `note`,
  `model_fallback`, `block` and `plugin`. `data` is the configuration of the
  type, as the web editor writes it, in camelCase: `{"pluginName":"…","config":{…}}`
  for a plugin node, `{"proxyName":"…"}` or `{"passthrough":true}` for a model
  node. `position` only serves the editor and defaults to the origin. Nodes and
  edges are sorted by ID, a missing `data` reads `{}` and the keys of `data`
  are sorted (numbers kept as written, `100` and `1E2` differ): a replay in
  another order or another formatting is a no-op. A graph without nodes is an unconfigured pipeline.
- **Validation**, the same as the web UI's, answers `422`: at most 500 nodes
  and 2000 edges; node and edge IDs non-empty, unique, without surrounding
  spaces, at most 200 characters; a known type; a `data` that is a JSON object;
  a plugin node naming its plugin; edges between existing nodes; no model
  reference qualified with a team. A generator and a connected sink are not
  required while the graph is being built: the engine refuses an incomplete
  pipeline when it runs it. Plugin names are not checked against the plugins
  loaded by the instance.
- **Names** are unique per organization and family (`409 conflict`); a
  virtual model name whose first `/` segment is the slug of a team is refused
  (`409`).
- **Plugin nodes.** Their secrets are stored per organization, plugin and node
  ID: a pipeline can not add a plugin node with the plugin and ID of a node
  another pipeline of the organization holds (`409 conflict`), here as in the
  web UI. A conflict the pipeline already held, written before the web UI
  checked it, is tolerated: refusing it would leave the pipeline unwritable,
  and removing the node prunes the secrets the other pipeline still uses. A
  `PUT` that removes a plugin node, or changes its plugin, removes its
  secrets; deleting the pipeline removes all of them. A `PUT` carries the
  whole representation: a body without `graph` stores an empty graph and
  removes the secrets of every plugin node, unlike the web UI's internal API,
  which keeps a graph its request leaves out.
- **Targets** of a middleware are `{"kind":"llm"|"virtual","id"}`, models or
  virtual models of the organization (`404 parent_not_found`), sorted and
  deduplicated; they are kept, but ignored, when `applies_to_all` is set. An
  `llm` ID is the key of an [LLM model](#llm-models).
- **Nodes have no revision of their own.** The node routes return the `ETag`
  of the pipeline, and a node `PUT` is conditioned by it: a node edit and a
  concurrent rewrite of the graph, through this API or the web UI, conflict
  with `412` instead of overwriting each other.
- **A node `PUT` replaces `data` only.** The type, the edges and the position
  are written through the pipeline. A missing node is `404 not_found`, a change
  of plugin `409 conflict`. Nodes are created and removed through the `PUT` of
  the pipeline.
- **Node secrets are write-only**, like a provider key: a value sets the key,
  `null` deletes it, a key left out is kept. Only a plugin node holds secrets
  (`422` otherwise); at most 50 per node, names of at most 200 characters,
  values of at most 16384 bytes. They are encrypted with `XOLO_SECRET_KEY` in
  the store the plugin reads through `GetSecret`, and never returned: reads
  list their names in `secret_keys`, which tells a client what remains to fill
  in on another instance. A change of secret alone changes no `ETag` and
  publishes no event; the audit records a fingerprint of the ciphertexts. A
  value equal to the stored one writes nothing. It still obeys the write
  authority of the family (`XOLO_OWNERSHIP`, `403`).
- **A plugin node added through this API starts without secrets.** A `PUT`
  of the pipeline that adds a plugin node, or changes the plugin of one, removes what the
  secret store already held for it: secrets left behind by a removal, or
  written from the UI of the plugin before any pipeline placed the node (see
  [Plugin node secrets written by a plugin](#plugin-node-secrets-written-by-a-plugin)).
  A replay adds no node and removes nothing. Set the secrets of a node after
  the `PUT` that adds it. The rule holds whatever the owner of the family
  (`XOLO_OWNERSHIP`), `shared` included. It is a rule of this API only: a
  save in the web UI that places a node keeps the secrets already written
  for it. That is safe, since the web UI cannot save a pipeline of a family
  the control plane owns, and on a family written locally the member could
  have written the same secret through the checked path.
- **Events.** Nodes are not a resource type of the feed: a node edit
  publishes `virtual_model.updated.v1` or `middleware.updated.v1` with the new
  `ETag` of the pipeline, one event per commit however many nodes changed. A
  consumer reads the pipeline, or its nodes, again to learn what changed.
- Migration `202610220003` projects the existing virtual models and
  middlewares without publishing any event; like the previous ones, it
  requires every server to be stopped.
- **Deletion.** Deleting a virtual model, here as in the web UI, removes the
  team grants on it and its place in the `targets` of the middlewares;
  deleting a middleware removes its team attachments. The team settings and
  middlewares it changes publish `team_settings.updated.v1` and
  `middleware.updated.v1` in the same commit. When one of them belongs to
  another write authority (`XOLO_OWNERSHIP`), the deletion is refused as a
  whole (`403 ownership_denied`) rather than rewriting it: its owner removes
  the reference first. Only the middlewares of the virtual model's
  organization are searched, and they are locked before their targets are
  rewritten. A write that adds a reference, team settings or a middleware's
  `targets`, here or in the web UI, locks the pipelines it names (`FOR KEY
  SHARE`) and the deletion locks the pipeline's row before anything else
  (#305): either the deletion waits for the write and removes the reference
  it committed, or the write waits for the deletion and is refused
  (`404 parent_not_found`). A reference the resource already holds to a
  pipeline deleted before #164 does not refuse its writes.
  Migration `202612110001` removes the references deleted pipelines left
  before, and publishes the same events.
- Known limits: the web UI import gives a bundle's plugin nodes new IDs when
  another pipeline holds theirs (#165). A `graph` that does not decode answers
  `400` here as on the internal API, a graph that decodes but is refused
  answers `422` on both.

#### Plugin node secrets written by a plugin

A plugin also writes node secrets itself, through the host service
(`SetSecret`, `DeleteSecret`). The host tells two writers apart by the
capability of the call, which it issues itself:

| Written | Scope | Write authority | Audit |
|---|---|---|---|
| from the UI of the plugin, opened by a member | organization | the member's write permission on the family of the pipeline placing the node, then that family's write authority (`XOLO_OWNERSHIP`) | on that pipeline, the member as actor |
| while the plugin serves a pipeline call | organization | not checked | none |
| either way | personal (`~:<user id>`) | not checked | none |

- **From the UI**, the secret is a local write to the virtual model or the
  middleware that places the node, like an edit in the web UI: refused when
  the control plane owns the family, the plugin receiving `PermissionDenied`.
  The UI of a plugin opens with the write permission of either pipeline
  editor, so the grant it receives carries the families the member may edit:
  a member who may only edit middlewares is refused the secrets of a node a
  virtual model places, and the reverse, with `PermissionDenied` too. That
  permission is checked first, so a member who may not edit the pipeline is
  not told who owns it.
  A value equal to the stored one writes nothing, and still obeys the write
  authority. It moves no `ETag` and publishes no event; the audit records
  the fingerprint, as for a node `PUT`.
- **A node no pipeline places yet.** The editor opens the UI of a plugin on a
  node before its graph is saved. Its secrets are accepted when the member
  may edit a pipeline family that the local authority may write, refused
  otherwise. No pipeline carries that write to the audit, so it gets a
  row of its own: resource `plugin_node_secret`, key `<plugin>/<node>/<key>`,
  the member as actor, a fingerprint and never the value. A node the
  Provisionning API adds later drops them.
- **At runtime**, a plugin keeps state of its own there: the index key
  pseudonymizer draws on the first call of a node, the OAuth tokens of a
  member in mcp-bridge. Like the other runtime writes (alert evaluation
  state, quota usage, tokens), they stay outside `XOLO_OWNERSHIP` and the
  audit on purpose: refusing them would break the plugin on an instance whose
  pipelines the control plane owns.
- **Limit: plugin code is trusted.** The guarantee holds against a member,
  and stops at the plugin, which is code the operator installed. A plugin
  serving any pipeline call of the organization can set or delete the secrets
  of any node of that plugin in that organization, those of a pipeline the
  control plane owns included: a runtime write is authorized on its scope
  alone, the node is not part of the decision, and it is neither checked nor
  audited.
- **Reads.** From the UI, `GetSecret` in the scope of the organization is held
  to the same permission as a write: the family of the pipeline placing the
  node, or, for a node no pipeline places yet, either family. It is refused
  with `PermissionDenied`. The write authority is not checked: the UI still
  tells which secrets are set on a pipeline the control plane owns. At
  runtime, and for the personal scope, the scope alone decides. No read is
  audited.
- **Limit: cost.** To find the pipeline placing the node, a read or a write
  from the UI lists the virtual models and middlewares of the organization and
  decodes their graphs, as every pipeline `PUT` does to refuse a placement
  conflict. A store-level lookup of placements is tracked in #390.

### LLM models

The models of the providers of an organization are the read-only family
`llm_model`: they are managed from the web UI, and the API exposes what a
control plane needs to resolve the `llm` targets of a middleware and the
`model_grants` of a team, whose `model_id` is their key.

| Method | Route |
|---|---|
| `GET` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}/llm-models` — paginated like the other collections |
| `GET` | `/v1/xolo/tenants/{tenantID}/organizations/{orgID}/llm-models/{key}` — one model, with its `ETag` |

```json
{"provider_id":"…","proxy_name":"meta/llama","kind":"completion","enabled":true,"published":true}
```

- `published` is `false` for a model off the API: the gateway does not list
  it and refuses to serve it by its name, but the organization's virtual
  models and middlewares still use it.
- `kind` is `completion`, `embeddings` or `decision`. Disabled models are
  listed, with `enabled` `false`: a target or a grant may designate one, and
  the gateway serves none of them.
- **Name resolution.** `proxy_name` is the name of the model inside its
  organization, without the organization slug nor a team segment. The gateway
  resolves a requested name `<org>/<team>/<model>` by removing the team
  segment, when it is the slug of a team of the organization, then
  `<org>/<model>` by removing the organization slug; the rest, which may
  itself contain `/`, is compared to the `proxy_name` of the enabled models.
- Neither the upstream model, the base URL, the extra body, the pricing nor
  the catalog are exposed: a change of them changes no `ETag` and publishes
  no event. Creating, renaming, enabling, disabling or deleting a model
  publishes `llm_model.created.v1`, `.updated.v1` or `.deleted.v1`; deleting a
  provider publishes the deletion of its models before its own.
- `PUT` and `DELETE` answer `405`. The family has no write authority: it is
  not part of `XOLO_OWNERSHIP`, and only the local instance writes it.
- Migration `202610230001` projects the existing models without publishing
  any event; like the previous ones, it requires every server to be stopped.

### Personal models

The virtual models a member builds for themself, named `~/<name>`, are the
read-only family `personal_virtual_model`. They hang from the member, not
from an organization, and stay managed from the profile.

| Method | Route |
|---|---|
| `GET` | `/v1/xolo/tenants/{tenantID}/members/{memberID}/personal-models` — paginated like the other collections |
| `GET` | `/v1/xolo/tenants/{tenantID}/members/{memberID}/personal-models/{key}` — one model, with its `ETag` |

```json
{"name":"router","description":"","team_id":"…","catalog_overrides":null,"graph":{"nodes":[…],"edges":[…]}}
```

- The key of an item and of an event is
  `{"tenant_id","member_id","resource_id"}`.
- `team_id` is the team the requests are charged to, as picked by the member,
  empty when they picked none; it may designate a team since deleted, which
  refuses the requests until the member picks another one. `graph` is the
  pipeline as for a virtual model, without the secrets of its plugin nodes,
  which are neither returned nor listed.
- **Name resolution.** The gateway resolves `~/<name>` against the models of
  the member the request authenticates; `name` is that `<name>`.
- Creating, changing or deleting a personal model publishes
  `personal_virtual_model.created.v1`, `.updated.v1` or `.deleted.v1`;
  deleting or purging a member publishes the deletion of its models. A
  change of the secrets of its nodes alone publishes nothing.
- `PUT` and `DELETE` answer `405`. The family has no write authority: it is
  not part of `XOLO_OWNERSHIP`, and only the local instance writes it.
- Migration `202610230001` projects the existing personal models too.

## Write authority, adoption and detachment

Each family of the common contract, and the webhook subscriptions, has a
**write authority**: the local instance (web UI, sign-in, invitations), the
control plane (this listener), or both.

| Variable | Default | Description |
|---|---|---|
| `XOLO_OWNERSHIP` | — | Comma-separated `family=owner` pairs. Families: `tenant`, `tenant_domain`, `organization`, `member`, `organization_membership`, `team`, `team_membership`, `subscription`, and the business families `provider`, `custom_role`, `virtual_model`, `middleware`, `application`, `quota`, `alert`, `team_settings`. `team_settings` (a team's description, budget sharing, granted models, middlewares and member roles) has its own authority, `shared` when omitted, so a control plane owning the teams leaves their settings to the web UI; the settings are still created and removed with their team, under the team's authority, and a member's team roles come and go with the member, under the members' authority (`team_membership`). Up to v0.102.0, `team` also governed the team settings: a deployment counting on `team=control_plane` to lock them must now add `team_settings=control_plane`. The web forms leave the fields of a family reserved to the control plane read-only. Owners: `shared`, `local`, `control_plane`. Omitted families are `shared`; an unknown family or owner prevents startup |

```dotenv
XOLO_OWNERSHIP=tenant=control_plane,tenant_domain=control_plane,organization=control_plane,member=control_plane,organization_membership=control_plane,team=control_plane,team_membership=control_plane,subscription=control_plane
```

- `shared`, the default, keeps the previous behavior: both write.
- `local` refuses the writes of this listener with `403 ownership_denied`.
- `control_plane` refuses the local writes: the web UI answers `403`, for full
  pages and htmx fragments alike. Invitations produce memberships: creating,
  revoking or accepting one belongs to `organization_membership`.

The policy governs the **public representation** of the resources, the one
`GET` returns. It is checked in the transaction of the write, on every
projection the write changes, cascades included: deleting a tenant whose
members belong to another authority is refused as a whole, and nothing is
removed nor published. The fields outside the contract stay local whatever the
policy: platform roles, the currency and quota sharing of an organization,
LLM models and application tokens.
Application accounts and API tokens remain usable, and reads keep their
permissions. `GET /v1/xolo/ownership` returns the effective policy, and the
manifest announces `ownership`.

A write authority never grants a privilege: platform administrators stay
protected (`409 platform_admin_protected`) when the control plane owns the
members.

The policy is read at startup; it is not stored in the database. Stop
**every** server and worker before changing it, and restart every replica with
the same value: a replica still running an older policy keeps accepting the
writes that policy allows. Each process logs its effective policy at startup
(`write authority policy`). The offline operator commands (`xolo-migrate`,
`xolo-adoption`) hold database authority and check no policy.

### Managed members

With `member=control_plane`, a sign-in only resolves the members the control
plane declared:

- it links the proven identity to an existing member — its declared identity,
  then a verified email — without changing its projection;
- it never copies the email nor the display name of the identity provider: the
  declared profile stays;
- it creates no account, whatever `XOLO_HTTP_AUTHN_AUTO_CREATE_USERS` or a
  pending invitation says, except for the default administrators, which
  bootstrap the instance, and the application accounts. Any other identity is
  refused with `403`.

### Language chosen in Xolo

The web UI resolves its language from, in order: the locale of the signed-in
member when Xolo offers a language close to it, the `xolo_locale` cookie,
`Accept-Language`, then `XOLO_DEFAULT_LOCALE`. The pipeline editor reads the
same language from `data-locale`.

The language switch (`POST /locale`, rate limited) always sets the cookie, so
it works signed out; a credential it can not use, such as an expired token or a
broken session, counts as signed out rather than failing the switch. Signed in
on an active account, it also stores the choice as the member's
`locale`, the one member field Xolo writes itself **even with
`member=control_plane`**: a person can choose their language in any
application. That write changes only `locale`, in one provisioning
transaction with its audit (the member as actor) and its publication: exactly
one `member.updated.v1`, with a request ID Xolo generated, never one received
from the control plane. A rollback exposes none of them. Choosing the stored
value again writes nothing and publishes nothing. Every other member field
stays refused locally, and a write that changes anything besides the locale
of the member's own representation is refused as a whole. The control plane
reads the member back and adopts the value; its next `PUT` replaces `locale`
like any other field: the last write wins.

**Before upgrading**, make the control plane send `locale`. A `PUT` that omits
it clears the language the member chose in Xolo, so a control plane unaware of
the field resets every member's language the next time it replays its
members. Upgrade the control plane first, or have it read members back and
keep their `locale`, before letting it replay.

Without a control plane, the same write publishes the same event: every
member write is published, whoever owns the family.

Migration `202610290002` adds the locale to the preferences of the users. No
member has one yet, so no projection nor `ETag` changes.

### Adoption export

`GET /v1/xolo/adoption/export`, like `xolo-adoption export`, streams the
inventory of the instance: every projection of the common and business
families of every tenant, suspended resources included, read on one consistent snapshot without
taking any lock. The format, `xolo-adoption/1`, is NDJSON
(`application/x-ndjson`):

```text
{"version":"xolo-adoption/1","contract":"0.1.0-draft.3","source":"urn:uuid:…","c0":"…","families":["tenant","tenant_domain","organization","member","organization_membership","team","team_membership","provider","llm_model","custom_role","virtual_model","middleware","personal_virtual_model","team_settings","application","quota","alert"]}
{"family":"tenant","key":{"tenant_id":"…"},"representation":{…},"etag":"W/\"42\""}
…
{"count":128,"complete":true,"sha256":"…"}
```

- Records follow the order of `families`, parents before children; `key`,
  `representation` and `etag` are those `GET` returns.
- `c0` is a cursor of `/v1/events` taken on the same snapshot: the events after
  it are exactly the changes the export misses.
- `sha256` is the lowercase hexadecimal SHA-256 of the exact bytes of every
  line before the last one, newlines included. It detects corruption and
  truncation, not a deliberate replacement: the transport and the file
  permissions establish provenance.
- An interrupted export lacks its last line, and verification rejects it.
- The export holds contact emails and declared identities: protect it like the
  database. It holds no undeclared sign-in link, session, token, secret nor
  audit entry. `verify` also accepts an export that declares only some of the
  business families, or none, provided it declares the seven common families
  in order. An export with five common families, made before teams, is
  rejected.

`xolo-adoption verify -in <file>` (`-in -` reads the standard input) checks the
checksum, the count, the version and contract of the header, the syntax of the
keys, the statuses, duplicates and that every parent precedes its children,
keeping only keys in memory. It prints the source, `c0` and the count of each
family.

### Adopting an instance

1. Test a real platform administrator sign-in, then back up the database.
   Keep every family `shared`.
2. Export (`xolo-adoption export -out /secure/inventory.ndjson` with
   `XOLO_STORAGE_DATABASE_DSN`, or the route above), verify the file, then
   stage it on the control plane, keeping the UUIDs qualified by the feed
   `source`. Resolve slug, domain and email collisions on the control plane
   without changing any identifier.
3. Replay `/v1/events` from `c0` until caught up. A `410 cursor_expired` means
   starting again from a new export.
4. Stop every server and worker, catch up on the feed one last time, set
   `XOLO_OWNERSHIP` and restart every replica. Check `GET /v1/xolo/ownership`,
   the refusal of a local write and an administrator sign-in. No resource is
   rewritten.

### Detaching an instance

Detaching hands the instance back to its local administration.

1. Test a platform administrator sign-in that stays usable without the control
   plane, then back up the database.
2. Stop every server, worker and other database writer.
3. Run:

   ```sh
   XOLO_STORAGE_DATABASE_DSN=… xolo-adoption detach -writers-stopped -operator-access-verified
   ```

4. Remove the `control_plane` values from `XOLO_OWNERSHIP` and restart every
   replica, then check a sign-in and a local write.

The command refuses unless an active platform administrator of an active tenant
has a sign-in link. In one transaction, it deletes every webhook subscription,
its encrypted secrets and its pending deliveries, records an audit entry naming
the operator (`urn:xolo:operator:<uid>`) and prints how many subscriptions and
deliveries it removed. Resources, UUIDs, declared identities, sign-in links,
audit, the event feed and its source stay intact. A webhook already sent cannot
be recalled. The two flags attest the checks above: the command cannot stop
other processes.

`xolo-adoption` ships next to `xolo-server` in the releases and the container
images (`/usr/local/bin/xolo-adoption`). `export` and `verify` only read, and
no action migrates the schema: run the binary of the version that migrated the
database.

## Resource lifecycle

Domains, memberships and business resources are deleted at once. A tenant,
an organization or a member holds data a client may need to keep: its
deletion is deferred. `DELETE` records it, which **freezes** the resource and
everything it holds; the client exports the scope, confirms the export with
its digest, and the instance purges the scope once the retention has
elapsed.

| Variable | Default | Description |
|---|---|---|
| `XOLO_LIFECYCLE_ENABLED` | `false` | Allows recording deletions, installs the database guards of the frozen scopes and runs the purge worker |
| `XOLO_LIFECYCLE_RETENTION` | `720h` | How long a deleted resource stays frozen before it may be purged, 1 s to 3650 days |
| `XOLO_LIFECYCLE_POLL_INTERVAL` | `1m` | How often the purge worker looks for due deletions, 1 s to 1 h |
| `XOLO_LIFECYCLE_PURGE_BATCH` | `1000` | Rows removed by one purge transaction, 1 to 100 000 |

With `P` one of `/v1/tenants/{tenantID}`,
`/v1/tenants/{tenantID}/organizations/{orgID}` and
`/v1/tenants/{tenantID}/members/{memberID}`:

| Method | Route | Answer |
|---|---|---|
| `DELETE` | `P`, optional `If-Match` | `202` with the deletion and the `ETag` of the frozen resource; a repeated `DELETE` returns the same deletion |
| `GET` | `P/deletion` | `200` with the deletion and its `ETag` |
| `GET` | `P/deletion/export` | `200`, the export of the scope as an NDJSON stream |
| `POST` | `P/purge-confirmation`, `If-Match` required, `{"export_sha256": "…"}` | `200` with the confirmed deletion |

A deletion reads:

```json
{"resource_type":"organization","tenant_id":"…","resource_id":"…",
 "deleted_at":"…","purge_after":"…","etag":"W/\"42\"",
 "export_sha256":"…","confirmed_at":"…","purged_at":"…","attempts":0,"diagnostic":"purged"}
```

`etag` is present until the purge; `export_sha256` and `confirmed_at` once
confirmed; `purged_at`, and `purged_with` for a resource purged with its
tenant, once purged. `diagnostic` is `purge_failed` after a failed attempt,
which the worker retries.

- **Freezing** a resource deactivates it, which publishes it as `suspended`
  with an `updated` event, and records its deletion in the same transaction.
  It checks the `If-Match` condition and the write authority of every family
  the scope holds. It refuses the last active owner of a tenant or of a live
  organization (`409 last_owner`), the `default` tenant, and a platform
  administrator or a tenant holding one (`409 platform_admin_protected`). A
  frozen tenant loses its OIDC sessions at once; a frozen member keeps them,
  but its deactivated account is refused on every request. The `ETag` of the
  deletion is the revision of the frozen resource: it no longer changes.
- **A frozen scope is read-only.** Every write to a row it holds is refused,
  whoever makes it: API (`409 resource_deleted`), web UI (`403`), workers, and
  raw SQL. That covers the tenant, its domains, organizations and users; an
  organization with its roles, applications, tokens, providers, models,
  quotas, alerts, usage, events, secrets and invitations; a member with its
  memberships, preferences, personal secrets, alerts, quota and usage. A freeze
  can not be undone. Webhooks of a frozen tenant are no longer prepared nor
  delivered, and its subscriptions can not change; detaching keeps them.
  Alert evaluation and event eviction skip the frozen scopes.
- **The export** (`xolo-deletion/1`) holds every row of the scope, table by
  table, and the audits of its resources, read on one snapshot and streamed
  one row at a time. Secrets are left out: provider keys, token values,
  plugin secrets, webhook secrets, OIDC sessions and queued deliveries.

  ```
  {"format":"xolo-deletion/1","source":…,"deletion":{…,"etag":…}}
  {"table":"organizations","row":{…}}          (one per row)
  {"count":…,"complete":true,"sha256":…}
  ```

  The SHA-256 of the trailer covers every line before it, newlines included;
  an export without trailer was cut. Nothing in it depends on the time it is
  made: two exports of the same deletion give the same bytes.
- **The confirmation** carries the `sha256` of the trailer, under an explicit
  `If-Match` on the deletion (`*` or none is `428 precondition_required`). The
  server exports the scope again and compares: a different digest is
  `409 export_mismatch`. That happens when the purge of another deletion
  removed rows of this scope in between, for instance a member of a deleted
  organization purged first: export again and confirm the new digest. A
  repeated confirmation with the same digest returns the deletion; another
  digest, once confirmed, is `409 export_mismatch`.
- **The purge** runs on every replica, every `XOLO_LIFECYCLE_POLL_INTERVAL`,
  on the deletions confirmed whose `purge_after` has passed. Changing
  `XOLO_LIFECYCLE_RETENTION` never shortens a deletion already recorded. A
  tenant takes along the deletions of its organizations and members. The purge
  removes, in short transactions it can resume after a crash:
  1. the projections of the scope, the events about them and the webhook
     deliveries queued for those events, then publishes `<family>.deleted.v1`:
     a tenant for itself only, an organization for itself and the quotas it
     held, a member for itself, its memberships, quota and personal alerts;
  2. every row of the scope, children first, `XOLO_LIFECYCLE_PURGE_BATCH` at a
     time;
  3. the audits of its resources. The audits of the operations a purged
     member made stay, with an anonymized actor; the shared alerts it owned
     lose their owner (`alert.updated.v1`).
- **The feed floor never moves.** The events removed leave a gap in the
  sequence, which no consumer needs: the final `deleted` event tells the
  outcome. No other subscription loses its history, nor its queued deliveries.
- **Identifiers are retired.** A purged deletion stays recorded, with those of
  the organizations and members of a purged tenant: their UUIDs are refused
  forever (`409 resource_deleted`), so no client mistakes a new resource for
  the purged one. Nothing else is kept: no email, no identity.
- **Guards** are database triggers, installed at startup only when the
  lifecycle is enabled. With the lifecycle disabled, they are removed, unless a
  deletion is recorded: an instance that never froze anything pays nothing,
  and the freezes already recorded stay protected. Disabled, the routes answer
  `409 lifecycle_disabled` and nothing is purged.
- **No instance-wide lock.** A freeze locks the row it freezes; a write locks
  the rows of its tenant, organization and member like a foreign key check
  does. A write waits only for a freeze of its own scope, then fails; a write
  committed before the freeze stays. A purge transaction locks its deletion and
  the deletions of its tenant, whose guards it alone skips until it commits;
  the purge of a tenant never waits for another tenant.

A suspended organization grants nothing: its memberships, the permissions of
its applications and their tokens are refused, and the proxy serves none of
its models, platform administrators included.

The web UI still deletes tenants, organizations and members at once, without
export.

## Errors

Every error uses the same envelope:

```json
{"error": {"code": "last_owner", "message": "…"}}
```

| Code | HTTP | Cause |
|---|---|---|
| `invalid_parameter` | 400 | Identifier that is not a canonical UUID, or query parameter a common route does not define |
| `invalid_cursor` | 400 | Cursor altered, empty, or issued for another collection, limit or feed |
| `invalid_precondition` | 400 | Malformed `If-Match`, or `If-None-Match` |
| `invalid_json` | 400 | Common route: malformed JSON, unknown field, non-string value, invalid Unicode |
| `invalid_representation` | 400 | Common route: missing required field, `null`, or invalid member `identity` |
| `invalid_hostname` | 400 | Hostname not in lower case, with a port, an IP literal or an invalid label |
| `invalid_request` | 400 | `/v1/xolo`: malformed body, unknown field, invalid query parameter |
| `client_certificate_rejected` | 403 | Client certificate or URI is not authorized |
| `ownership_denied` | 403 | The ownership policy reserves the family to the local instance |
| `resource_deleted` | 409 | The resource, or a resource holding it, is frozen by its deletion |
| `lifecycle_disabled` | 409 | Deleting a tenant, an organization or a member while `XOLO_LIFECYCLE_ENABLED` is off |
| `export_mismatch` | 409 | The confirmed digest is not the one of the current export, or another digest is already confirmed |
| `purge_not_ready` | 409 | The deletion is not confirmed, its retention has not elapsed, or its tenant is itself deleted. Only the purge worker meets it today: no route returns it |
| `not_found` | 404 | Unknown resource or route, or a resource belonging to another tenant or organization |
| `parent_not_found` | 404 | The tenant, organization or member a resource hangs from does not exist in that scope |
| `method_not_allowed` | 405 | Known resource, wrong method |
| `unsupported_media_type` | 415 | Common route without `Content-Type: application/json` |
| `conflict` | 409 | Identifier or hostname owned by another tenant, slug already used, identity or email held by another member, or a business invariant |
| `last_owner` | 409 | The change would leave a tenant or an organization without an active owner |
| `platform_admin_protected` | 409 | The change targets a platform administrator |
| `webhook_capacity` | 409 | The tenant already holds the maximum number of webhook subscriptions |
| `cursor_expired` | 410 | List cursor older than 24 hours, or event cursor older than the retained events: rebuild |
| `precondition_failed` | 412 | `If-Match` does not designate the current revision |
| `precondition_required` | 428 | A purge confirmation without an explicit `If-Match` |
| `unprocessable` | 422 | Well-formed value refused by the domain |
| `rate_limited` | 429 | Per-URI budget exceeded; retry after the `Retry-After` seconds |
| `internal_error` | 500 | Unexpected failure |

Messages are always built explicitly. Stack traces, SQL errors, file paths, TLS
details and secrets never reach the client: the full detail is logged
server-side.

## Invariants

- A write authority never grants a privilege: the ownership policy only
  decides who may write a family, and every other invariant still applies.
- Provisioning **never** grants or modifies platform-wide privileges. A user
  created through `PUT /v1/xolo/tenants/{tenantID}/users` or a member `PUT`
  receives exactly the `user` platform role, platform roles are never modified,
  and a platform administrator is never modified at all.
- An identity designates at most one account per tenant. A sign-in never merges
  accounts, never relinks a linked one and never attaches a platform
  administrator.
- The addresses listed in `XOLO_HTTP_AUTHN_DEFAULT_ADMINS` are reserved: writing
  one of them on a user is refused with `422`. The authentication bridge grants
  the platform admin role to whoever signs in with such an address, so accepting
  it here would be an indirect privilege escalation.
- A tenant or an organization keeps at least one active owner once it has one.
- A suspended membership grants nothing; a suspended domain or tenant routes
  nothing.
- A role can only be assigned to a membership of the organization it belongs to.
  Anything else is `422`, and no role is modified.
- A membership or role belonging to another organization is reported as `404`,
  and so is an organization or a user belonging to another tenant.
- The `default` tenant keeps its slug and stays active.
- Builtin roles cannot be modified nor deleted.
- The identifier of a purged tenant, organization or member is never reused.
- Only permission codes present in the RBAC catalog are accepted.

## Upgrading from the previous routes

Every previous route moved or was replaced; there is no alias. Identifiers are
unchanged: an existing resource is addressed by its current UUID.

| Previous | Now |
|---|---|
| `GET /v1/healthz`, `GET /v1/permissions` | `GET /v1/xolo/healthz`, `GET /v1/xolo/permissions` |
| `GET /v1/tenants` | `GET /v1/xolo/tenants` |
| `POST /v1/tenants` `{slug, name, description, active}` | `PUT /v1/tenants/{tenantID}` `{slug, name, status}` with a UUID of your choice; `description` through `PATCH /v1/xolo/tenants/{tenantID}` |
| `GET /v1/tenants/{tenantID}` | `GET /v1/xolo/tenants/{tenantID}` |
| `PATCH /v1/tenants/{tenantID}` `{name, description, active}` | `PATCH /v1/xolo/tenants/{tenantID}` (same body), or `PUT /v1/tenants/{tenantID}` `{slug, name, status}` |
| `DELETE /v1/tenants/{tenantID}` | Same route, now deferred: `202`, then export, confirmation and purge, see [Resource lifecycle](#resource-lifecycle); `PUT /v1/tenants/{tenantID}` with `"status": "suspended"` to only suspend |
| `GET /v1/tenants/{tenantID}/organizations[/{orgID}]` | `GET /v1/xolo/tenants/{tenantID}/organizations[/{orgID}]` |
| `POST /v1/tenants/{tenantID}/organizations` `{slug, name, description, currency, active, owner}` | `PUT /v1/tenants/{tenantID}/organizations/{orgID}` `{slug, name, status}`; `description` and `currency` through `PATCH /v1/xolo/…/organizations/{orgID}`; the owner through `PUT …/organizations/{orgID}/members/{userID}` `{"role": "owner", "status": "active"}`, once declared with `PUT …/members/{userID}` |
| `PATCH /v1/tenants/{tenantID}/organizations/{orgID}` | `PATCH /v1/xolo/tenants/{tenantID}/organizations/{orgID}` (same body) |
| `DELETE /v1/tenants/{tenantID}/organizations/{orgID}` | Same route, now deferred like a tenant; `PUT …/organizations/{orgID}` with `"status": "suspended"` to only suspend |
| `GET …/organizations/{orgID}/members[/{membershipID}]` | `GET /v1/xolo/…/organizations/{orgID}/members[/{membershipID}]` |
| `POST …/organizations/{orgID}/members` `{userId \| user, roleIds, builtinRoles}` | `PUT /v1/tenants/{tenantID}/organizations/{orgID}/members/{userID}` `{role, status}`; custom roles through `PUT /v1/xolo/…/members/{membershipID}/roles` |
| `PUT …/members/{membershipID}/roles` | `PUT /v1/xolo/…/members/{membershipID}/roles` (same body) |
| `DELETE …/members/{membershipID}` | `DELETE /v1/tenants/{tenantID}/organizations/{orgID}/members/{userID}`, keyed by the member UUID: `204`; `PUT …` with `"status": "suspended"` to only suspend |
| `…/organizations/{orgID}/roles[/{roleID}]` (all methods) | `/v1/xolo/…/organizations/{orgID}/roles[/{key}]`, with the changes below |
| `GET /v1/xolo/…/roles` (builtin and custom, camelCase `roleDTO`) | `GET /v1/xolo/…/roles` lists the custom roles as a page of projections; builtin roles through `GET /v1/xolo/…/roles/builtin` |
| `GET /v1/xolo/…/roles/{roleID}` (camelCase `roleDTO`) | Same route: the snake_case representation and its `ETag` |
| `POST /v1/xolo/…/roles` `{name, description?, permissions?, modelGrants?}` | Same route, the complete snake_case representation `{name, description, permissions, model_grants}`; `201` with `{key, representation, etag}` |
| `PUT /v1/xolo/…/roles/{roleID}` partial `{name?, description?, permissions?, modelGrants?}` | Same route, the complete representation, optional `If-Match`; creates the role under a UUID of your choice |
| `GET`, `PUT /v1/tenants/{tenantID}/users` | `GET`, `PUT /v1/xolo/tenants/{tenantID}/users` (same bodies) |
| `GET /v1/tenants/{tenantID}/users/{userID}` | `GET /v1/xolo/tenants/{tenantID}/users/{userID}` |
| `PATCH /v1/tenants/{tenantID}/users/{userID}` `{email, displayName, active}` | `PUT /v1/tenants/{tenantID}/members/{userID}` `{email, display_name, tenant_role, status}` |

**Stop every server before upgrading.** Migration `202610070001` adds domains,
tenant roles and membership statuses. An older server still running would keep
routing on the host pattern and grant access through suspended memberships. The
migration cannot be rolled back. With `XOLO_STORAGE_AUTO_MIGRATE=false`, stop all
writers, back up the database, then run `bin/migrate apply -writers-stopped`
before starting the server. The expansion of `XOLO_MULTITENANCY_HOST_PATTERN`
into domains is done by the server at startup, in both modes.

**Migration `202610080001` also requires every server to be stopped.** It
creates the projections and the event feed, and gives every existing resource
its own revision without publishing any event: consumers start with an
inventory. An older server still running would write without publishing, and
projections, ETags and the feed would silently diverge. The migration cannot be
rolled back.

## Transactions, audit and correlation

Every provisioning mutation validates parents and performs its writes in one
transaction. A failure rolls back the whole operation, including changes to an
existing user, role assignments and the audit itself. PostgreSQL uses `SERIALIZABLE`;
SQLite writer conflicts and PostgreSQL serialization failures replay the whole
operation with bounded, cancelable backoff. Only a transaction changing a projection
takes the feed lock, at its very end (see [Storage and costs](#storage-and-costs)).

`mutation_audits` records one before/after pair per resource actually changed
(tenants, domains, organizations, users, memberships, roles, teams and their
settings, team memberships, applications, quotas, alerts, providers, LLM
models, virtual models, middlewares and personal virtual models), including role associations
and cascading deletion. Repeated changes to a resource coalesce within the
transaction; a no-op produces no audit. States exclude secrets and technical
timestamps. Audits retain the tenant/organization scope after resource deletion.
A recovery that remaps identifiers leaves the audit rows as written, with the
identifiers of before it (#391).
UUID audit identifiers do not imply commit order. This audit covers provisioning
mutations, the sign-ins that create, link or update an account, and the
language a member chooses, with that account as actor; reads and ordinary web UI operations do not write it. A user
state includes its declared identity: unlike events, the audit table holds it.

Send `X-Request-ID` as a single value of exactly 32 lowercase hexadecimal characters.
Invalid, repeated or missing values are replaced. The retained value is returned in
the response and used in logs, audit and local events, unchanged across retries.
The actor URI comes only from the authorized certificate. Internal calls use
`urn:xolo:operator:local` and a generated correlation ID when no actor is supplied.

Existing local member and role events retain their types and messages, including
separate member-added and role-assigned events. They are emitted only after commit
through the existing asynchronous mechanism; they are not a durable outbox. The
audit, the projections and the event feed are persisted atomically with the change. Transactional reads bypass the shared user cache;
affected user entries, secondary keys and cascading token entries are invalidated
after commit.

Rate budgets are local to each process, allocated only for configured URIs and
shared by certificates bearing the same URI. Exceeding the budget returns `429`
with `Retry-After` (seconds), `rate_limited`, and the retained request ID.

Migration `202610060001` follows the UUID migration and adds the audit table on
upgrades and fresh installations. Its rollback refuses to erase audit history.

## Development PKI

```bash
mkdir -p dev-pki && cd dev-pki

# Certificate authority
openssl req -x509 -newkey rsa:4096 -nodes -days 365 \
  -keyout ca.key -out ca.crt -subj "/CN=xolo-dev-ca"

# Server certificate
openssl req -newkey rsa:4096 -nodes -keyout server.key -out server.csr \
  -subj "/CN=localhost"
openssl x509 -req -in server.csr -CA ca.crt -CAkey ca.key -CAcreateserial \
  -out server.crt -days 365 \
  -extfile <(printf "subjectAltName=DNS:localhost,IP:127.0.0.1\nextendedKeyUsage=serverAuth")

# Client certificate
openssl req -newkey rsa:4096 -nodes -keyout client.key -out client.csr \
  -subj "/CN=control-plane"
openssl x509 -req -in client.csr -CA ca.crt -CAkey ca.key -CAcreateserial \
  -out client.crt -days 365 \
  -extfile <(printf "subjectAltName=URI:urn:xolo:client:control-plane\nextendedKeyUsage=clientAuth")
```

```bash
XOLO_SECRET_KEY=$(openssl rand -hex 32) \
XOLO_PROVISIONNING_API_ENABLED=true \
XOLO_PROVISIONNING_API_AUTHORIZED_URIS=urn:xolo:client:control-plane \
XOLO_PROVISIONNING_API_TLS_CERT_FILE=dev-pki/server.crt \
XOLO_PROVISIONNING_API_TLS_KEY_FILE=dev-pki/server.key \
XOLO_PROVISIONNING_API_TLS_CLIENT_CA_FILE=dev-pki/ca.crt \
bin/server

# Refused: no client certificate
curl -sk https://localhost:3003/v1/manifest

CURL="curl -s --cacert dev-pki/ca.crt --cert dev-pki/client.crt --key dev-pki/client.key -H Content-Type:application/json"

# Accepted: read the identifier of the default tenant
$CURL "https://localhost:3003/v1/xolo/tenants?slug=default"
TENANT=... # the id read above

# Create an organization with an identifier of your choice
ORG=$(uuidgen | tr A-Z a-z)
$CURL -X PUT "https://localhost:3003/v1/tenants/$TENANT/organizations/$ORG" \
  -d '{"slug":"acme","name":"Acme","status":"active"}'
```

In production, use a managed certificate authority (Vault, cert-manager, internal PKI) and rotate client certificates.

## Out of scope for now

- Writing LLM models and personal virtual models, which are read-only here;
  application tokens and event settings. They all already have a
  `port.*Store`: exposing them means adding a handler file and its DTOs, with
  no architectural change.
- Per-certificate scopes.
- No generated OpenAPI specification.

## User documentation

User-facing versions of this page live in
`docs/{en,fr,es}/exploitation/provisioning.md`, e.g.
[`docs/fr/exploitation/provisioning.md`](../../docs/fr/exploitation/provisioning.md).
