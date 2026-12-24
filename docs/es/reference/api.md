# API HTTP

Xolo describe su API HTTP en un documento [OpenAPI 3.1](https://spec.openapis.org/oas/v3.1.0), servido por la propia instancia:

- `GET /api/openapi.json`: el documento, para leerlo con una herramienta o dárselo a un generador de clientes;
- `/api/docs`: una página para recorrerlo y probar las rutas con un token ([Swagger UI](https://swagger.io/tools/swagger-ui/), integrado en el binario). La interfaz web lleva a ella mediante el enlace «Documentación de la API», al pie de la barra lateral.

Si `XOLO_HTTP_BASE_URL` incluye una ruta (`https://host/xolo`), esta precede a ambas rutas, y el documento la indica como servidor. En modo multi-tenant, cada tenant lee el documento en su propia dirección. El documento y la página son públicos: describen las mismas rutas para todos y no contienen ningún dato. `XOLO_HTTP_API_DOCS_ENABLED=false` los retira (ver [Configuración](../exploitation/configuration.md)).

## Qué cubre el documento

| Familia | Rutas | Contenido |
| --- | --- | --- |
| Proxy compatible con OpenAI | `/api/v1/chat/completions`, `/api/v1/embeddings`, `/api/v1/messages`, `/api/v1/messages/count_tokens`, `/api/v1/decisions` | Las solicitudes a los modelos, con las extensiones de Xolo: nombres de modelo cualificados, errores de presupuesto y de cuota |
| Modelos | `GET /api/v1/models` | Los modelos que el llamante puede usar, con sus fichas |
| Presupuestos | `GET /api/v1/quota`, `GET /api/v1/me/usage` | Los presupuestos del llamante, sus equipos y sus partes de suscripción (ver [Presupuestos y cuotas](../decouvrir/budgets-et-quotas.md)) |
| Pipelines | `/api/orgs/{orgSlug}/virtual-models`, `/api/orgs/{orgSlug}/middlewares`, `/api/personal-models`… | Los modelos virtuales, los middlewares y los modelos personales, tal como el editor de pipelines los lee y los guarda |
| Varios | `/api/catalog/lookup`, `/api/exchange-rate`, configuración de la interfaz de los plugins | Las rutas que usa la interfaz web |

La API de provisioning, servida en un puerto aparte y autenticada por TLS mutuo, no figura en él: tiene [su propia página](../exploitation/provisioning.md).

## Autenticación

Cada ruta, salvo el propio documento, acepta las autenticaciones del proxy:

- un token de API de Xolo, en `Authorization: Bearer`;
- un ID token OIDC o un access token del proveedor de identidad, en `Authorization: Bearer`;
- la sesión de la interfaz web.

Un token puede estar vinculado a una organización, o incluso a un equipo: las rutas solo devuelven entonces lo que le concierne.

Los importes están en millonésimas de la unidad monetaria: `1000000` equivale a 1 €.
