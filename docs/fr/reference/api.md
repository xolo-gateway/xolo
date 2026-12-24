# API HTTP

Xolo décrit son API HTTP dans un document [OpenAPI 3.1](https://spec.openapis.org/oas/v3.1.0), servi par l'instance elle-même :

- `GET /api/openapi.json` : le document, à lire avec un outil ou à donner à un générateur de client ;
- `/api/docs` : une page pour le parcourir et essayer les routes avec un jeton ([Swagger UI](https://swagger.io/tools/swagger-ui/), embarqué dans le binaire). L'interface web y mène par le lien « Documentation de l'API », en bas de la barre latérale.

Si `XOLO_HTTP_BASE_URL` porte un chemin (`https://hôte/xolo`), il précède ces deux routes, et le document indique ce chemin comme serveur. En mode multi-tenant, chaque tenant lit le document à sa propre adresse. Le document et la page sont publics : ils décrivent les mêmes routes pour tous et ne contiennent aucune donnée. `XOLO_HTTP_API_DOCS_ENABLED=false` les retire (voir [Configuration](../exploitation/configuration.md)).

## Ce que couvre le document

| Famille | Routes | Contenu |
| --- | --- | --- |
| Proxy compatible OpenAI | `/api/v1/chat/completions`, `/api/v1/embeddings`, `/api/v1/messages`, `/api/v1/messages/count_tokens`, `/api/v1/decisions` | Les requêtes aux modèles, avec les extensions de Xolo : noms de modèle qualifiés, erreurs de budget et de quota |
| Modèles | `GET /api/v1/models` | Les modèles que l'appelant peut utiliser, avec leurs fiches |
| Budgets | `GET /api/v1/quota`, `GET /api/v1/me/usage` | Les budgets de l'appelant, ses équipes et ses parts d'abonnement (voir [Budgets et quotas](../decouvrir/budgets-et-quotas.md#consulter-son-propre-budget)) |
| Pipelines | `/api/orgs/{orgSlug}/virtual-models`, `/api/orgs/{orgSlug}/middlewares`, `/api/personal-models`… | Les modèles virtuels, les middlewares et les modèles personnels, tels que l'éditeur de pipeline les lit et les enregistre |
| Divers | `/api/catalog/lookup`, `/api/exchange-rate`, configuration de l'interface des plugins | Les routes qu'utilise l'interface web |

L'API de provisioning, servie sur un port séparé et authentifiée par TLS mutuel, n'y figure pas : elle a [sa propre page](../exploitation/provisioning.md).

## Authentification

Chaque route, hormis le document lui-même, accepte les authentifications du proxy :

- un jeton d'API de Xolo, en `Authorization: Bearer` ;
- un ID token OIDC ou un access token du fournisseur d'identité, en `Authorization: Bearer` ;
- la session de l'interface web.

Un jeton peut être rattaché à une organisation, voire à une équipe : les routes ne renvoient alors que ce qui la concerne.

Les montants sont en millionièmes de l'unité monétaire : `1000000` vaut 1 €.
