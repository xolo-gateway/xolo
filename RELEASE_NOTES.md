# Unreleased — pseudonymizer nodes share the files of a language

Two `pseudonymizer` nodes with different settings made the plugin load its
language files again each time the other one served a request, 0.6 s or more
during which every node waited (#422). The files are now loaded once per
instance and shared by the nodes, with the `crf` engine.

- A request no longer waits for another language to load.
- A new release of a model comes in without a restart: an instance in use looks
  for one every six hours, and loads the files again only if they changed.
- At most three sets of files stay in memory. Nodes pinned to different
  languages now keep theirs loaded side by side: about 390 MB for the three
  languages, what a node detecting the language could already use.
- An instance whose nodes use more than one `cache_dir` or `manifest_url` counts
  a set for each language of each.

# Unreleased — the design assistant knows what every node output measures

The design assistant of the pipeline editor knew an output by its name alone.
Asked to refuse requests off the subject, it added a `text-classifier` to a
graph whose guard already had an unused output for that. Every port of the
built-in nodes and the bundled plugins now says what it carries, and the
assistant looks first at the outputs the graph does not use yet.

- The panel of a selected node shows the description of its ports, in French
  like the other texts of the nodes.
- The instructions of the assistant are about twice as long, from the
  descriptions. They are the same from one request to the next, so a provider
  with a prompt cache serves them from it.
- A plugin of your own describes its ports with `description` in its
  descriptor. Existing plugins keep working without it.

# Unreleased — the pipeline editor links to the documentation of its nodes

The panel of a selected node links to its page on the documentation site, for
the built-in nodes and the bundled plugins (#403). The page is the one of the
installed version. The node reference is written in French, which the link says
in the other languages.

- A plugin of your own declares its page with `documentation_url` in its
  descriptor. Existing plugins keep working without it.
- `XOLO_DOCUMENTATION_ENABLED=false` hides every link, on an instance whose
  users have no Internet access. `XOLO_DOCUMENTATION_URL` changes the site.

# Unreleased — a pipeline can route on calendar dates

The new built-in node `date_range` outputs a boolean, `active`, true during the
periods it lists (#404). Wired to a `select` or a `block`, it switches models at
the end of a contract, on a retirement date or during a yearly shutdown,
without a script.

- A period goes from its first to its last day, both included. Either may be
  left empty.
- A period can repeat every year.
- The day is read in the time zone of the node, UTC by default.

# Unreleased — the pseudonymizer can refuse what it could not pseudonymize

When the pseudonymizer could not do its work (model unavailable, engine
overloaded, failure on one content), the request left in clear and an event
reported it afterwards. The new setting `on_failure`, "Si la pseudonymisation
est impossible" on the page of the node, refuses it with `block` (#451).

**Check your existing nodes.** They keep letting the request through, but two
cases now refuse it:

- the node already refuses a request on a leak (`verification_strict` with
  `verification_on_leak: block`);
- the configuration of the node is unreadable, unless it says
  `on_failure: allow`.

A node added from the editor starts with `block`. An alert on
`plugin.pseudonymizer.request.blocked` tells that requests are refused.

# Unreleased — the detail of the requests can be purged

`XOLO_USAGE_RETENTION` sets how long the usage records are kept, about 2 KB per
request in the database (#224). It is unset by default: they are kept forever,
as before. The purge is final.

- The daily totals, the budgets and the plan consumption are kept in full. The
  request list and the CSV export stop at the retention.
- At least 720 h, and no shorter than `XOLO_USAGE_TRACES_RETENTION`: the server
  refuses to start otherwise. Choose at least the longest window of your
  subscription plans.
- The first purge runs at startup. The database does not shrink without a
  `VACUUM`.

# Unreleased — cache writes are billed at their own price

A model has a new price, `Coût d'écriture en cache`, for the prompt tokens the
provider writes to its cache. Anthropic bills them 1.25 times the input price
(5-minute cache) or 2 times (1-hour cache), while Xolo counted them at the
input price: the costs and the budgets were underestimated (#55).

**Set it on the Anthropic models you entered by hand.** Left empty, the input
price applies, as before. The models that follow the catalog take the published
price at their next update. The requests already recorded keep their cost.

- The count is kept on each usage record, shown in the details of a request and
  added as the last column of the CSV export of an organization.
- The model cards of `GET /api/v1/models` gain `pricing.input_cache_write`.
- One price per model: the 5-minute and 1-hour caches are not told apart.

# Unreleased — a plugin UI reads the secrets of editable pipelines only

A member who may edit only the middlewares, or only the virtual models, could
have a plugin's UI read the secret of a node placed by the other kind of
pipeline. These reads are now refused, as the writes already were (#399). What
a plugin reads while it serves a request does not change.

# Unreleased — a loading bar during navigation

A thin bar at the top of the window shows that a page is on its way, when it
takes more than 150 ms. It follows the links, the forms and the browser's back
button; a search or a side panel keeps its own indicator.

# Unreleased — lighter pages

The pages and their text assets are now compressed with gzip when the browser
accepts it, without a reverse proxy having to do it. The API is left as it was:
its responses are streamed. A reverse proxy that compresses may keep doing so,
it leaves an already compressed response alone.

Assets are cached by the browser until their content changes, and the
conversation panel behind `Essayer` is only downloaded on the first click
(#433).

# Unreleased — a pipeline graph is laid out in columns

The pipeline editor's layout button is now live: `Réorganiser` places every
node in a column after what feeds it, keeping the links from crossing and the
cards from overlapping, and `Annuler la disposition` brings the places back.
The assistant gets a `layout` tool to arrange the graph before proposing it,
and edges are drawn as smooth steps.

# Unreleased — a script node's run is bounded in time

A script node had no time limit: an infinite loop kept a CPU busy until the
request timed out or the server stopped. The `script-processor` node now stops
a script that runs past `timeout_ms` (default 500 ms, maximum 10000 ms) and
fails the node with a time-limit error (#375).

**Nodes saved before this change now have a 500 ms limit.** Their configuration
has no `timeout_ms` key, so they get the default: a script that used to run
longer than half a second will now fail. Set `timeout_ms` on those nodes before
upgrading, or after, from the node's configuration form.

- The limit bounds the script's execution. Compiling the script cannot be
  interrupted; a compile that alone outruns the limit still fails the node.
  The script is bounded to 65536 characters (schema, form and runtime), so the
  compile stays in a few milliseconds. A node saved with a longer script is
  refused on every request after the upgrade: shorten its script.
- `times.sleep` stops at the limit; the rest of the `times` module is unchanged.
- A caller's own deadline is reported as such, not as the script's limit.
# Unreleased — times in the viewer's time zone

The web UI rendered every timestamp in the server's time zone without naming
it: a container without `TZ` showed UTC (#309). Times are now shown in the time
zone of the browser, with the offset in a tooltip. Without JavaScript, the
server's time stays, followed by its offset.

**Before upgrading, check what reads the usage CSV exports.** The date column
of the organization and personal exports changes from `2006-01-02 15:04:05` to
RFC 3339 with its offset, in the server's time zone
(`2026-12-21T10:38:20+01:00`).

- Budget periods, the daily counters and the per-day charts still follow the
  server's time zone.
- The expiry of an invitation or of a personal token is a calendar day, shown
  as picked whatever the time zone.
# Unreleased — a partial answer is told as such on every streaming path

`had_error`, the flag the backward pass hands a node (`PostResponseInput` for a
plugin), now follows one rule on the three streaming paths: the answer is not
whole. The provider reported an error, the stream ended without its
completion, or the caller left before the end. It used to stay false on a
buffered stream the provider ended on an error while the caller was still
there, and on a passthrough stream the provider cut (#171).

**Plugin authors: do not skip a rewrite or a scan because of `had_error`.**
It can now be true on content that is still delivered: on a buffered stream,
what the provider produced before failing is rewritten and sent to the caller,
followed by the error. A plugin returning early on the flag would leave that
content as it is, placeholders or unscanned output included. `prompt-guard`
did, on the Anthropic relay already: a partial answer went out without its
scan nor its redaction. It now inspects any answer that is not empty.

- A plugin that records the exchange can use `had_error` to count the answer
  as partial.
- `prompt-guard` may report an answer nobody received: one held back for a
  caller who left is inspected too, and the plugin is not told.
- A scan over a truncated answer can miss a pattern the cut split in two.

No database migration. The plugin protocol is unchanged: same field, same
type, only its meaning is now written in `plugin.proto`.

# Unreleased — the request port carries the request

A pipeline node now reads the request its `request` edge brings. The messages
used to travel beside the graph, in execution order: a `prompt-guard` connected
to the generator scored the original text or the rewritten one depending on
the order in which the edges had been drawn (#73). Nodes connected to the
generator now all read the original request, and nodes after a `system-prompt`,
a `pseudonymizer` or a script read the rewritten one, request body included.

**Before upgrading, check the virtual models and middlewares that rewrite
messages.** A node that rewrites them must be on the `request` path that leads
to the model. It used to apply from anywhere in the graph; left beside that
path, every request it rewrites is now refused with a 500 naming the node,
rather than sent to the model without its changes. Returning the messages
unchanged is not a rewrite: a `pseudonymizer` off that path only gets the
requests it masks something in refused, and logs a warning at each request.

- `script-processor`: its outputs could not be of type `request`, so **every
  script returning `messages` needs rewiring**. After the upgrade, add a
  `request` output to the node and connect it to the model.
- `llm-classifier` connected to the generator beside a `pseudonymizer` now
  always sends the original text to its model; it could receive the
  pseudonymized one. Connect it to the `pseudonymizer` unless its model may
  read that text. Such a graph logs a warning at each request.
- A node input that receives a request from several edges, for instance a
  `prompt-guard` connected to both the generator and the `pseudonymizer` on its
  `request` input, now gets every request refused with a 500 naming the node:
  it read the request of the edge drawn last. Keep one of these edges, usually
  the one from the `pseudonymizer`.

- A third-party plugin that emitted a rewritten body on `request` without
  returning `ModifiedMessagesJson` now has its messages sent to the model, not
  only shown to the next nodes, with the top-level `system` prompt it added.
- A plugin now works on the messages of the request it receives on its
  `request` port. A `messages_json` input no longer replaces them: it reaches
  the plugin as an ordinary input. It could hand a node text that never went
  through the `pseudonymizer` of its request path, and send it to the model.
- On the Anthropic Messages route, a script now finds the client's system
  prompt at the head of `ctx.request["messages"]`, as on the chat completions
  route. A script returning these messages used to drop it. Check the scripts
  that rely on the position of a message, or add `ctx.request["system"]` back
  themselves.

No database migration, no change to the plugin protocol.

# Unreleased — reasoning instructions reach reasoning models only

A model without the Reasoning capability no longer receives the client's
reasoning instructions: `reasoning_effort`, `reasoning`, `thinking` and
`enable_thinking` are removed from the top level of its requests, on
`/chat/completions` and `/messages`, streamed, translated or relayed. A
virtual model could route a request asking for reasoning to such a model, and
its provider reject it: Mistral answered 400 "Reasoning prompt mode is not
enabled for this model" (#281). The reasoning blocks of the conversation
history, the other parameters and the model's extra body are kept, and a
model with the capability receives the request unchanged.

Before upgrading, check the Reasoning capability of every model that reasons,
the ones imported from a provider's model list in particular: they are created
without any capability. A reasoning model left without it now answers without
reasoning, and without an error. The first removal for a model logs a warning
naming the model and the removed fields, repeated at most once an hour per
provider API key or after the model is edited; the next ones are logged at
debug level. Only these four fields are removed: the `anthropic-beta` header and
`output_config.effort` are forwarded unchanged. No migration.

# Unreleased — plan reads without parallel workers

On PostgreSQL, each read of a subscription plan's usage now runs in a
transaction with `max_parallel_workers_per_gather` set to 0. A read gathers a
few hundred rows at most, but the planner overestimated the rows of the
`plan_usage_minutely` range as the table grew and started two parallel
workers for each one: about 5 ms of database CPU for 0.3 ms of work (#239).

0.96.0 also reads each plan window once per request (#238), a part of the
release its notes left out: the plan checks of a request ran 38 statements,
and now run 3. On the Helm chart's bench, under a plan, the two changes bring
PostgreSQL from about 20 ms to 7-10 ms of CPU per request, and one replica
from 140 to 180 req/s at 1 vCPU, from 240 to 400 req/s at 4 vCPU. No
migration.

# Unreleased — subscription plan checks read per-minute sums

The subscription plan checks no longer read the start of their windows from
the usage records. Usage covered by a plan is now also summed per UTC minute in
a new `plan_usage_minutely` table, written with `plan_usage_hourly` in the
same statement as the record. Each window reads the seconds before its first
minute from the records, its first minutes from the new table and its hours
from `plan_usage_hourly`: a check reads at most a minute of records, whatever
the traffic. Totals stay exact.

The start of a window holds up to an hour of records, so its cost grew with
the traffic of the plan. On the Helm chart's bench, under a production-shaped
plan, these reads cost about 20 ms of PostgreSQL CPU per request, and capped
the gateway at 200-240 req/s whatever the number of replicas.

Migration `202611110001` creates the table and fills it from the usage
history; it requires every server to be stopped. A record an older server
writes after it never reaches its minute, and the checks under-count that
minute until the plan windows move past it. `RebuildPlanUsageHourly` is
renamed `RebuildPlanUsage` and rebuilds both tables.

# Unreleased — API keys no longer depend on the OIDC provider

An API request authenticated by an API key no longer calls the OIDC provider.
The ID token check refuses any bearer token that is no JWT of the provider
without calling it, and a valid API key is found before the token
introspection. Until now a provider that was down made every API request
answer 500, API keys included.

OIDC ID tokens also cope with an unavailable provider. Its key set is
downloaded within 10 seconds, at most once every 10 seconds while it fails.
Once expired, the last key set keeps verifying tokens at once, up to 24 hours,
while a new one is downloaded in the background. A token whose keys are
unknown is answered 401 instead of 500, and a back-channel logout signed by a
key Xolo cannot retrieve is deferred so that the provider retries it. The
introspection and userinfo calls of the OAuth2 token check now time out after
10 seconds. No migration.

# Unreleased — subscription plan checks read hourly sums

The subscription plan checks no longer sum every usage record of their window
on each proxied request. Usage covered by a plan is now also summed per UTC
hour in a new `plan_usage_hourly` table, written in the same transaction as the
record. The checks read the whole hours of their window from it and the
records for the rest, the start of the window and the current hour. Totals
stay exact. On a window opened 17 days ago, a request read 17 days of records
and spent 450 to 750 ms in these sums on SQLite; it now reads one row per hour,
key, model and user, plus at most two hours of records.

Migration `202611060001` creates the table and fills it from the usage history;
it requires every server to be stopped. A record an older server writes after
it never reaches its hour, and the checks under-count that hour until the plan
windows move past it.

# Unreleased — output window in the models API

Each completion model of `GET /api/v1/models` now carries a `top_provider`
object, as OpenRouter publishes it: `context_length` is the context window and
`max_completion_tokens` the most tokens the model can write in one answer, so
that a client sizes `max_tokens` from the card. A virtual model publishes the
smallest windows of its candidates, or its `MaxOutputTokens` override. An
unknown window is left out, and a card without any known window has no
`top_provider`. `per_request_limits` keeps its meaning, the token limit the
operator set. No migration.

Details:
[English](docs/en/organisation/applications.md#capabilities-and-pricing-of-the-listed-models),
[Français](docs/fr/organisation/applications.md#capacites-et-tarif-des-modeles-listes),
[Español](docs/es/organisation/applications.md#capacidades-y-precio-de-los-modelos-listados).

# Unreleased — LLM models and personal models in the provisioning API

The provisioning API exposes the models of the providers of an organization as
the read-only business family `llm_model`, under
`/v1/xolo/tenants/{tenantID}/organizations/{orgID}/llm-models`, with ETags and
events: `{"provider_id","proxy_name","kind","enabled"}`, disabled models
included. Their key is the ID a middleware target `{"kind":"llm","id"}` or a
team model grant designates, and `proxy_name` the name the gateway resolves,
without the organization slug nor a team segment. Models stay managed from the
web UI, whose writes now publish `llm_model.created.v1`, `.updated.v1` and
`.deleted.v1`; deleting a provider publishes the deletion of its models.

The personal virtual models of a member (`~/<name>`) are exposed the same way,
as the read-only family `personal_virtual_model` under
`/v1/xolo/tenants/{tenantID}/members/{memberID}/personal-models`:
`{"name","description","team_id","catalog_overrides","graph"}`, without the
secrets of their plugin nodes. Profile writes publish their events, and
deleting or purging a member publishes the deletion of its models.

Migration `202610230001` projects the existing models and personal models; it
requires every server to be stopped.

Details:
[English](docs/en/exploitation/provisioning.md#llm-models),
[Français](docs/fr/exploitation/provisioning.md#modeles-llm),
[Español](docs/es/exploitation/provisioning.md#modelos-llm);
personal models:
[English](docs/en/exploitation/provisioning.md#personal-models),
[Français](docs/fr/exploitation/provisioning.md#modeles-personnels),
[Español](docs/es/exploitation/provisioning.md#modelos-personales).

# Unreleased — virtual models and middlewares in the provisioning API

The provisioning API manages virtual models and middlewares as two business
families, `virtual_model` and `middleware`, under
`/v1/xolo/tenants/{tenantID}/organizations/{orgID}/virtual-models` and
`…/middlewares`, with ETags, conditional `PUT`s, events and write authority.
Their pipeline graph is written as a whole, or node by node through
`…/{key}/nodes/{nodeID}`, conditioned by the ETag of the pipeline. The secrets
of a plugin node are write-only: reads list their names only. Web UI writes
publish their events as well, and the web UI now refuses a graph with
duplicate IDs, an unknown node type, a plugin node naming no plugin or an edge
to a missing node (`422`). Migration `202610220003` projects the existing
virtual models and middlewares; it requires every server to be stopped.

Details:
[English](docs/en/exploitation/provisioning.md#virtual-models-and-middlewares),
[Français](docs/fr/exploitation/provisioning.md#modeles-virtuels-et-middlewares),
[Español](docs/es/exploitation/provisioning.md#modelos-virtuales-y-middlewares).

# Unreleased — model catalogue declarations

Each model of `GET /api/v1/models` now carries a `xolo` object:
`capabilities_declared` is `false` for a virtual model whose capabilities
neither derive from its pipeline nor are declared in its catalogue, whose
text-only card therefore means "unknown"; `currency` is the currency of the
model's provider, missing when the price is unknown. A virtual model combining
candidates billed in different currencies no longer advertises a price. The
other fields are unchanged; `pricing` is in currency units per 1,000 tokens.
No migration.

Details:
[English](docs/en/organisation/applications.md#capabilities-and-pricing-of-the-listed-models),
[Français](docs/fr/organisation/applications.md#capacites-et-tarif-des-modeles-listes),
[Español](docs/es/organisation/applications.md#capacidades-y-precio-de-los-modelos-listados).

# Unreleased — user quota API

`GET /api/v1/quota?organization=<orgID>` returns the caller's own budget inside
one of their organizations: their personal quota, or their equal share of the
organization budget, with the spend of the current day, month and year and the
end of each window. It reads the counters the quota enforcer checks, so the
figures match a `429`. It accepts the proxy's authentications, a relayed OIDC ID
token included, needs no permission, and refuses applications. Organization,
team and member budgets are not reported. No migration.

Details:
[English](docs/en/decouvrir/budgets-et-quotas.md#reading-your-own-budget),
[Français](docs/fr/decouvrir/budgets-et-quotas.md#consulter-son-propre-budget),
[Español](docs/es/decouvrir/budgets-et-quotas.md#consultar-su-propio-presupuesto).

# Unreleased — durable OIDC sessions and back-channel logout

An interactive OIDC sign-in now opens a session registered in the database, and
its cookie only carries the session identifier. A logout closes the session for
good: a copied cookie no longer authenticates. Sessions survive restarts and
move between replicas sharing `XOLO_HTTP_SESSION_KEYS`. Identity providers can
revoke the sessions of a subject through OpenID Connect Back-Channel Logout, at
`/auth/oidc/providers/{provider}/backchannel-logout`. Every session of that
issuer and subject is closed, in every tenant, and a sign-in started before the
logout is refused. A replayed logout token changes nothing. Checking a session
is a single read that takes no lock. Expired sessions and stale replay entries
are swept every 10 minutes. Durable logout does not cover `oidctoken`,
`oauth2token` and `/auth/token/login` sessions, which keep their own expiry.

`XOLO_HTTP_SESSION_COOKIE_MAX_AGE` now defaults to `24h` as documented. A typo
left it unset, so cookies used to last as long as the browser stayed open. This
also applies to `/auth/token/login` sessions. A zero or negative value is now
refused at startup: a cookie that never expires would outlive its session.
A sign-in must start at Xolo: one initiated by the identity provider fails.

Migration `202610110001` adds the session registry. Its rollback drops it.
Cookies issued before the upgrade carry no session, so every OIDC user signs in
once more. Stop every old replica before migrating: an old server accepts
revoked sessions and issues cookies the new ones refuse.

Details:
[English](docs/en/exploitation/configuration.md#oidc-sessions-and-back-channel-logout),
[Français](docs/fr/exploitation/configuration.md#sessions-oidc-et-deconnexion-back-channel),
[Español](docs/es/exploitation/configuration.md#sesiones-oidc-y-cierre-de-sesion-back-channel).

# Unreleased — declared member identities

A member `PUT` of the common provisioning contract now creates an unknown member
ahead of their first sign-in, and accepts an optional
`"identity": {"issuer", "subject"}`. An absent `identity` keeps the declaration
and the sign-in link, `null` removes both, an object declares it. At sign-in,
Xolo resolves the account by its link, then by its declared identity, then by
an email the identity provider asserts verified and that designates a single
unlinked account; nothing is ever merged. A platform administrator is never
modified by provisioning nor attached to a new identity. Requests of an already
linked account only read it. The manifest lists the `identity` capability.

Migration `202610100001` adds the declared identity columns and a unique index
per tenant; it changes no existing data, and its rollback is refused once an
identity is declared. Stop every old replica before migrating: an old server
ignores declared identities at sign-in.

Details:
[English](docs/en/exploitation/provisioning.md#declared-identity),
[Français](docs/fr/exploitation/provisioning.md#identite-declaree),
[Español](docs/es/exploitation/provisioning.md#identidad-declarada).

# Unreleased — durable signed webhooks

The provisioning API delivers the events of `/v1/events` to HTTPS receivers,
per tenant: `/v1/xolo/tenants/{tenantID}/webhooks`. Deliveries are queued in the
database, leased, retried with backoff for up to 24 hours and signed following
Standard Webhooks, with two secrets during a rotation. Secrets are write-only
and encrypted with `XOLO_SECRET_KEY`. Destinations are restricted to
`XOLO_WEBHOOKS_ALLOWED_ORIGINS`, and every resolved address is checked before it
is dialled. A suspended tenant is paused. Webhooks are disabled by default
(`XOLO_WEBHOOKS_ENABLED`) and never take the lock of the event feed.

Migration `202610090001` adds the subscription and delivery tables and an index
on the feed; it changes no existing data and cannot be rolled back. Upgrade
every replica before enabling webhooks: an old replica deleting a tenant would
leave its subscriptions behind.

Details:
[English](docs/en/exploitation/provisioning.md#webhooks),
[Français](docs/fr/exploitation/provisioning.md#webhooks),
[Español](docs/es/exploitation/provisioning.md#webhooks).

# Unreleased — provisioning reads, conditional writes and event feed

The provisioning API reads, lists and follows every resource of the common
contract. `PUT`s answer an `ETag` and honour `If-Match` within their
transaction; ETags are persisted revisions, never timestamps. Lists use signed
cursors, and `/v1/events` publishes one event per changed resource in commit
order, including changes made through the web UI, sign-ins and invitations.

**A stop-the-world upgrade is mandatory for migration `202610080001`. Stop ALL
old replicas, servers and other writers before migrating.** An old binary keeps
writing without publishing, so projections, ETags and the feed would silently
diverge. The migration gives every existing resource its own revision without
emitting events, and cannot be rolled back. Events are kept for
`XOLO_PROVISIONNING_API_EVENT_RETENTION` (default `720h`).

Details:
[English](docs/en/exploitation/provisioning.md#reads-conditions-and-synchronization),
[Français](docs/fr/exploitation/provisioning.md#lectures-conditions-et-synchronisation),
[Español](docs/es/exploitation/provisioning.md#lecturas-condiciones-y-sincronizacion).

# Unreleased — UUID identity migration

Tenant, organization and user IDs become UUIDs in migration `202610020001`.
Existing UUIDs, relations, emails, provider identities and every role assignment
are preserved. Emails are not normalized and membership roles are not collapsed. External consumers retaining Xolo
IDs must update their references using the recovery mapping.

**A stop-the-world upgrade is mandatory. Stop ALL old replicas, servers, workers
and other writers before migration; rolling upgrades are unsupported.** Old
binaries can write retired IDs into usage and quota tables after migration,
creating orphaned rows and unaccounted spending. The migration lock cannot stop
those binaries. Back up the database and rehearse the upgrade first.

`xolo-migrate diagnose`, `plan` and `apply` provide an offline recovery path for
serialized references and other migration data issues. The migration
binary ships in release archives and the server Docker image. Set
`XOLO_STORAGE_AUTO_MIGRATE=false` after applying migrations manually; startup then
checks compatibility without changing the schema. Automatic migration remains
enabled by default. Downgrading after conversion requires the pre-upgrade backup.

Upgrade instructions:
[English](https://xolo-gateway.org/en/0.98.0/administration/installation/uuid-migration/),
[Français](https://xolo-gateway.org/0.98.0/administration/installation/uuid-migration/),
[Español](https://xolo-gateway.org/es/0.98.0/administration/installation/uuid-migration/).

Recovery plans now use version 2: UUID mappings and explicit serialized corrections
only. Regenerate version 1 plans against the stopped pre-migration database and
review them; changing their version number is unsupported. Conversion uses an
indexed temporary mapping table, one SQL operation per relational reference and
1,000-row pages for serialized fields, in a single atomic transaction. Ordinary
writes retain their existing transactions and configured user cache. Publication
counters, domain management and new role/status concepts are deferred to a later
migration.
