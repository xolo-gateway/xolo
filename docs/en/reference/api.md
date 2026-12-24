# HTTP API

Xolo describes its HTTP API in an [OpenAPI 3.1](https://spec.openapis.org/oas/v3.1.0) document, served by the instance itself:

- `GET /api/openapi.json`: the document, to read with a tool or to give to a client generator;
- `/api/docs`: a page to browse it and try the routes with a token ([Swagger UI](https://swagger.io/tools/swagger-ui/), embedded in the binary). The web UI leads to it through the "API documentation" link at the bottom of the sidebar.

When `XOLO_HTTP_BASE_URL` has a path (`https://host/xolo`), it comes before both routes, and the document gives that path as its server. In multi-tenant mode, each tenant reads the document at its own address. The document and the page are public: they describe the same routes for everyone and hold no data. `XOLO_HTTP_API_DOCS_ENABLED=false` removes them (see [Configuration](../exploitation/configuration.md)).

## What the document covers

| Family | Routes | Content |
| --- | --- | --- |
| OpenAI-compatible proxy | `/api/v1/chat/completions`, `/api/v1/embeddings`, `/api/v1/messages`, `/api/v1/messages/count_tokens`, `/api/v1/decisions` | Requests to the models, with Xolo's extensions: qualified model names, budget and quota errors |
| Models | `GET /api/v1/models` | The models the caller may use, with their cards |
| Budgets | `GET /api/v1/quota`, `GET /api/v1/me/usage` | The caller's budgets, their teams and their subscription shares (see [Budgets and quotas](../decouvrir/budgets-et-quotas.md#reading-your-own-budget)) |
| Pipelines | `/api/orgs/{orgSlug}/virtual-models`, `/api/orgs/{orgSlug}/middlewares`, `/api/personal-models`… | Virtual models, middlewares and personal models, as the pipeline editor reads and saves them |
| Miscellaneous | `/api/catalog/lookup`, `/api/exchange-rate`, plugin UI configuration | The routes the web UI uses |

The provisioning API, served on a separate port and authenticated by mutual TLS, is not in it: it has [its own page](../exploitation/provisioning.md).

## Authentication

Every route but the document itself accepts the proxy's authentications:

- a Xolo API token, as `Authorization: Bearer`;
- an OIDC ID token or an access token of the identity provider, as `Authorization: Bearer`;
- the web UI session.

A token may be bound to an organization, or even a team: the routes then only return what concerns it.

Amounts are in millionths of the currency unit: `1000000` is €1.
