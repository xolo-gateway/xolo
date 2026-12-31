# AGENTS.md

This file provides guidance to LLM agents when working with code in this repository.

## Commands

```bash
# Build
make build                    # builds bin/server
make generate                 # runs templ + tailwind (required before build if .templ files changed)

# Run (with .env)
make watch                    # hot-reload dev server via modd
make CMD='bin/server' run-with-env

# Test
go test ./...                  # unit tests, SQLite only, no Docker needed
go test ./internal/adapter/memory/...  # single package
make test                      # root module + pkg/pluginsdk (nested Go module, not covered by ./...)
make test-integration         # store suite on BOTH backends (PostgreSQL via testcontainers, needs Docker; run by the `integration` CI job)
make test-e2e                 # real server + fake provider over HTTP (see test/e2e/README.md; run by the `e2e` CI job)
make docs-check               # strict Zensical build of docs/ with the xolo-gateway/docs toolchain (needs Python; run by the `docs` CI job)
make assistant-assets         # builds the WebAssembly modules of the pipeline editor's design assistant (not committed; a server built without them offers no assistant)
make test-assistant           # runs its commands in its shell, under Node
make test-frontend            # unit tests of the pipeline editor's modules (Node 22.18+)
make test-packages            # installs dist/*.rpm and dist/*.deb (from `make packages`) on RHEL 10/9 and Debian 13/12 under systemd (needs Docker; see misc/packaging/README.md)
make seed                     # generates e2e.sqlite, a deterministic E2E fixture (see cmd/seed/README.md)

# Release
make goreleaser               # snapshot release
```

**Config env prefix:** `XOLO_` (e.g. `XOLO_HTTP_ADDRESS=:3002`, `XOLO_STORAGE_DATABASE_DSN=data.sqlite`)

## Architecture

Xolo is an enterprise LLM gateway. It wraps the `github.com/bornholm/genai/proxy` OpenAI-compatible proxy with authentication, user management, and a web admin UI.

### Hexagonal structure

```
internal/
  core/
    model/      — domain types: Tenant, Organization, User, AuthToken, Task
    port/       — interfaces: TenantStore, UserStore, TaskRunner, error sentinels
    service/    — orchestration across stores (QuotaService, ProvisioningService)
  provisionning/ — instance provisionning API: own listener, own port, mutual TLS
    handler/v1/ — versioned M2M REST API (tenants > organizations > members/roles, tenant users)
  adapter/
    gorm/       — GORM implementation of the stores (SQLite or PostgreSQL, see internal/adapter/gorm/dialect.go)
                  store tests go through eachBackend() so every behaviour is asserted on both backends
    cache/      — LRU cache wrappers for UserStore
    memory/     — in-memory TaskRunner implementation
  http/
    server.go   — HTTP server (CORS, slog middleware, context injection)
    options.go  — mount points configuration
    context/    — request-scoped values (BaseURL, CurrentURL, Tenant, User)
    middleware/
      tenant/   — resolves the request tenant (subdomain in multi-tenant mode); runs before everything else
      authn/    — authentication: OIDC (goth) + token-based
      authz/    — role assertions (user/admin/active)
      bridge/   — populates/creates User from authn identity
      ratelimit/— per-IP rate limiting
    handler/
      metrics/  — Prometheus metrics endpoint
      webui/
        common/ — shared assets handler + error pages + templ layout components
        admin/  — user management pages (admin-only)
        profile/— user profile + API token management
        templui/ — shadcn-style UI component library (templ)
  setup/        — wires config → concrete implementations (createFromConfigOnce pattern)
  config/       — env-based config structs (XOLO_ prefix)
  metrics/      — Prometheus metric definitions (namespace: "xolo")
```

### Key wiring

- `internal/setup/http_server.go` — assembles the full HTTP server from config; this is the composition root
- `internal/setup/provisionning_api_server.go` — assembles the Provisionning API server; returns nil when disabled
- `internal/setup/helper.go` — `createFromConfigOnce` pattern: each dependency is created at most once per config
- The genai proxy is mounted at `/v1/` and sits behind auth middleware
- `cmd/server` runs the public HTTP server and, when enabled, the Provisionning API server on the same root context; the first fatal error stops both

### Multi-tenancy

A **Tenant** owns organizations and users; it is the outermost isolation
boundary. Slugs and identities are unique per tenant, never instance-wide:
`GetOrgBySlug`, `GetUserByIdentity` and `FindOrCreateUser` all take a
`model.TenantID`, and `ListOrgsOptions`/`QueryUsersOptions` carry a `TenantID`
filter. Xolo IDs stay globally unique, so lookups by ID keep their signature —
the tenant is then asserted by the service layer.

Disabled by default: the schema migration creates a single `default` tenant,
attaches every pre-existing row to it, and the tenant is never surfaced (no
subdomain, no change of URL). `XOLO_MULTITENANCY_ENABLED=true` switches the
resolution to the request host, through the domains persisted per tenant
(declared by the Provisionning API); a host that is no active domain of an
active tenant answers 404. `XOLO_MULTITENANCY_HOST_PATTERN` only serves the
upgrade: it is expanded once into one domain per existing tenant.
See `internal/http/middleware/tenant/`.

**Mandatory parent checks:** an organization permission applies only to the
organization resolved from the current tenant and URL slug. Before rendering,
decrypting credentials, calling a provider, reading quotas or mutating any
resource loaded by global ID, verify its `OrgID` against that organization;
provider models must also match the validated provider's `ProviderID`. These
checks apply to platform admins too. Use the organization handlers' resolvers
in `internal/http/handler/webui/org/resource_scope.go` and return the same 404
for missing and foreign resources (500 for technical store errors).

Invitation parent resolution uses `service.InvitationResolver` in
`internal/core/service/invitation_resolver.go`:
it checks tenant and organization without granting permissions or validating
expiration, recipient or remaining uses. For acceptance, repeat resolution and
consumption checks inside the transaction that consumes the invitation using
transaction-bound readers; an earlier resolution does not guarantee atomicity.

### Provisionning API

Machine-to-machine provisioning of tenants, their domains, the organizations
they own, their members, roles and users, on a dedicated listener authenticated
by mutual TLS only (`XOLO_PROVISIONNING_API_*`, disabled by default). The root of
`/v1` is the common contract (idempotent PUTs, client-chosen UUIDs); Xolo
specific operations live under `/v1/xolo`. It never grants nor modifies
platform-wide privileges, never modifies a platform administrator, and shares
the same store instances as the public server. Creating a second tenant is
refused while multi-tenancy is disabled.

Every identity write of the gorm `Store` (tenants, domains, organizations,
users, memberships), local or provisioned, goes through `Store.recorded`: it
updates the public projection and appends to the event feed in the same
transaction (`internal/adapter/gorm/provisioning_projection.go`). A new write
path on those tables must do the same, or projections, ETags and `/v1/events`
diverge.
The retention of `usage_records` (`XOLO_USAGE_RETENTION`) means they may no
longer hold the whole history: a new migration or tool must not recompute
`usage_daily`, `quota_usages` or `plan_usage_*` from them without
`assertUsageHistoryComplete` (`internal/adapter/gorm/usage_retention.go`).
The business families (custom roles, team settings, applications, quotas,
alerts, providers, LLM models, virtual models, middlewares, personal virtual
models) go through it too; their runtime writes (alert evaluation state, quota
usage, tokens) deliberately do not, and their columns stay out of
`mutationColumns`: never put a secret or a hot-path write there. Plugin node
secrets follow the same split: one set from a plugin UI in the scope of an
organization is an administrator write, routed by the host service to
`ProvisioningService.SetPluginNodeSecret` (member's permission on the family
of the pipeline placing the node, its write authority and its audit); one a
plugin writes while serving a pipeline call, or a personal one, is runtime
state written as is. LLM models
and personal virtual models are read-only families (`model.IsReadOnlyFamily`):
written by the web UI only, published like the others, outside
`XOLO_OWNERSHIP`; only the columns that designate an LLM model (provider,
proxy name, kind, enabled, published) are projected. A personal virtual model hangs from
its member (`CommonScope.MemberID`, projection key `<user id>:<model id>`).
Write authority (`XOLO_OWNERSHIP`, `shared` by default) is checked in
`publishProjections`, on every projection a transaction changes, before the
feed lock (`internal/adapter/gorm/ownership.go`). A writer whose effect has no
projection (invitations, webhook subscriptions) must call `checkOwnership`
itself. Only the mTLS middleware sets `model.WithWriteAuthority`.
Resource lifecycle (`XOLO_LIFECYCLE_*`, `internal/adapter/gorm/lifecycle*.go`):
recording a deletion freezes the scope of a tenant, organization or member,
enforced by database triggers installed only when enabled. A new table holding
a tenant, organization or user link must be added to `lifecycleTables` (with
its `key` and `secret` columns) and to `purgeOrder`, children first, and a
background writer must skip the frozen scopes (`notFrozen`). The guards lock
parent rows FOR KEY SHARE, never an instance-wide lock. Only a purge
transaction may write a frozen scope: it sets `resource_deletions.purging` on
its tenant and clears it before commit (`lifecycle_purge.go`). The purge never
raises the feed floor nor touches another tenant's webhooks.
Webhooks (`internal/adapter/gorm/webhook_store.go`) read that feed without
its lock — it is prefix-closed — filtered by tenant in SQL, and coordinate
replicas through conditional updates (subscription `revision`, delivery
`lease`): never add an instance-wide lock to their path.
See `internal/provisionning/README.md`.

### UI / templating

- Uses [`templ`](https://templ.guide/) for HTML templates (`*.templ` → `*_templ.go`)
- UI components are in `internal/http/handler/webui/templui/` (shadcn-inspired, via templui)
- Tailwind CSS is generated from `misc/tailwind/templui.css` → `internal/http/handler/webui/common/assets/templui.css`
- Run `make generate` after editing any `.templ` file or CSS
- NEVER edit generated templ components Go files. ALWAYS edit .templ files instead THEN generate the Go code.
- A console handler never answers `http.Error` nor `http.NotFound`: the boosted shell only swaps `#content`, so a plain-text body blanks the page. Use the error page of `internal/http/handler/webui/common/error_page.go` (`NotFound`, `Forbidden`, `InternalError`, `HandleError`…), and render a mistake the user can correct on its form.
- Never write UI copy in templates, handlers or the React frontend: add a key to `internal/i18n/locales/en.json` (English is the source), translate it in `fr.json` and `es.json`, and render it with `i18n.T(ctx, key)`; the frontend has its own catalogs in `frontend/src/i18n/`. The language is resolved per request by `internal/http/middleware/locale` (the signed-in member's `locale` when a supported language is close to it, then the cookie, then `Accept-Language`, then `XOLO_DEFAULT_LOCALE`, French by default); a context without one renders French. The language switch also stores a signed-in member's choice as their `locale`, the one member field written locally even under `member=control_plane` (see `internal/provisionning/README.md`). `internal/i18n` tests fail on a missing or unused key or a changed formatting verb.

**IMPORTANT — composants UI :** toute nouvelle interface doit **obligatoirement** utiliser les composants templui disponibles sous `internal/http/handler/webui/templui/component/` (input, button, checkbox, label, card, badge, alert, etc.). Ne jamais utiliser de balises HTML brutes (`<input>`, `<button>`, `<select>`) là où un composant templui équivalent existe.

### HTTP API and its OpenAPI description

`internal/http/handler/apidocs/openapi.yaml` is the hand-written OpenAPI 3.1
description of the public API, served at `GET /api/openapi.json` and browsed
at `/api/docs`. Keep it up to date in the same change as the code: any route
added, removed or renamed in `internal/http/handler/api/` (registered with
`h.handle`, which `Routes()` lists and the server exposes) or in the proxy
routes (`proxyRoutes` in `internal/setup/http_server.go`), and any change of a
request or response body, parameter, status code, error or authentication,
must be reflected there. Describe fields from the JSON tags of the Go structs,
never from memory; nullable fields use `type: [..., "null"]`.

The tests enforce part of it: `TestTheOpenAPIDescriptionCoversEveryRouteOfTheAPI`
(`internal/setup`) compares routes and documented operations in both
directions, `TestTheDocumentIsAValidOpenAPI31Document` validates the document,
and `TestTheQuotaResponsesMatchTheOpenAPIDescription` checks real responses
against their schemas. They do not see a field added to a response: check the
schema by hand, and extend the response test when a handler gains a body worth
guarding. The provisioning API is out of scope (see
`internal/provisionning/README.md`).

### Adding a new proxy hook

Mount hooks on the `proxy.Server` in `internal/setup/http_server.go` using `proxy.WithHook(...)`. The hook system is defined in `github.com/bornholm/genai/proxy` — see `proxy/hook.go` for the interface.
