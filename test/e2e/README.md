# `test/e2e` — tests de bout en bout

Suite qui pilote un **vrai serveur Xolo** par HTTP, comme le ferait un client,
face à un **fournisseur factice** aux réponses prévisibles. Elle valide les
comportements qui traversent toute la chaîne (authentification, middlewares,
sous-processus plugin, appel amont, événements) et qu'aucun test unitaire ne
peut couvrir seul.

```bash
make test-e2e                 # équivalent : go test -tags e2e ./test/e2e/...
```

Le tag de build `e2e` la tient à l'écart de `go test ./...`. Le job `e2e` du
workflow GitHub `check` l'exécute à chaque push et pull request.

## Fonctionnement

`TestMain` prépare l'environnement une fois pour tout le binaire de test :

1. compile `cmd/server` et `plugins/pseudonymizer` depuis l'arbre de travail,
   dans un répertoire temporaire ;
2. génère la base SQLite avec `cmd/seed` (voir `cmd/seed/README.md` pour le
   catalogue : organisations, jetons, modèles…) ;
3. démarre le fournisseur factice (`httptest`), qui expose
   `POST /v1/chat/completions` (format OpenAI) et `POST /v1/messages` (format
   Anthropic, flux SSE flushé événement par événement) et répond
   `Bien reçu : <dernier message utilisateur>`, ainsi que `POST /v1/systemone`
   (format TypeSafe), qui répond 0,75 à chaque question. À une requête qui
   propose des outils (en flux, pour le format OpenAI), les deux premiers
   répondent par un appel du premier outil dont les arguments recopient le
   premier placeholder de la requête ;
   chaque requête reçue est conservée pour les assertions ;
4. pointe le fournisseur `prov-acme-openai` de la base sur ce faux serveur,
   y ajoute un fournisseur de type `anthropic` (`prov-acme-anthropic`, modèles
   `acme/e2e-claude` et `acme/e2e-claude-direct`), un fournisseur de type
   `typesafe` (`prov-acme-typesafe`, modèle de décision `acme/e2e-jev`) et les
   middlewares sous test ;
5. lance le serveur sur un port libre, avec la clé secrète du seed, et attend
   qu'il réponde sur `/api/v1/models`.

Les tests interrogent ensuite `/api/v1/chat/completions` avec un jeton du seed,
inspectent ce que le fournisseur a reçu, ce que le client a obtenu, et les
événements enregistrés en base (lecture directe de la SQLite).

En cas d'échec de la mise en place, le journal du serveur est imprimé.

## Scénarios couverts

### Nœuds intégrés (`nodes_test.go`)

| Test | Modèle virtuel | Nœuds | Attendu |
|---|---|---|---|
| `TestNodes_LogicPipeline` | `acme/e2e-logic` | `value`, `math`, `compare`, `select`, `model_ref`, `sample`, `context`, `trace`, `model` | `max(0,2 ; 0,9) > 0,5` appelle le modèle fort ; un `sample` à 0 % ne sélectionne jamais ; l'événement `pipeline.trace` porte chaque valeur intermédiaire et l'identifiant de l'appelant |
| `TestNodes_ModelFallback` | `acme/e2e-fallback` | `model_fallback` | le fournisseur reçoit d'abord le modèle cassé (503), puis le modèle de secours ; le client obtient une réponse normale |
| `TestNodes_Block` | `acme/e2e-block` | `prompt-guard` (score seul) → `compare` → `block` | injection refusée (403) avec le message du nœud, sans appel amont, événement `request.blocked` attribué à l'appelant ; question honnête servie sans événement |
| `TestNodes_TraceCondition` | `acme/e2e-trace-condition` | `value`, `trace` | deux traces du même score, l'une au port `condition` vrai, l'autre faux : seule la première enregistre un événement, sans attribut `condition` |
| `TestNodes_GuardedAgent` | `acme/e2e-agent` | `system-prompt`, `pseudonymizer`, `prompt-guard` → `compare` → `block`, `llm-classifier` → `compare` (port `text`) → `select` → `model`, `trace` | message honnête servi avec le prompt système en tête et le nom pseudonymisé dans les deux appels fournisseur (classifieur puis réponse), catégorie de repli `support` ; message nommant `hors_sujet` routé vers `acme/e2e-dummy`, un seul appel fournisseur ; injection refusée (403) après le seul appel du classifieur, événement `request.blocked` |

### Plugins (`plugins_test.go`)

| Test | Modèle virtuel | Plugins | Attendu |
|---|---|---|---|
| `TestPlugins_ComplexityRouting` | `acme/e2e-router` | `complexity-scorer` + `compare` / `select` / `model_ref` / `trace` | une salutation part vers le modèle rapide, une demande d'analyse contrainte vers le modèle fort ; la trace enregistre le score et le nom retenu |
| `TestPlugins_SystemPrompt` | `acme/e2e-system-prompt` | `system-prompt` | le fournisseur reçoit le message système en tête, le message utilisateur intact |
| `TestMessagesRoute_SystemPromptPlugin` (`messages_route_test.go`) | `acme/e2e-system-prompt`, `acme/e2e-system-append` | `system-prompt` | sur `/v1/messages`, avec un champ `system` client : un seul prompt système en amont, le prompt configuré seul (remplacement) ou celui du client suivi du prompt configuré (ajout) |
| `TestPlugins_DummyModel` | `acme/e2e-dummy` | `dummy-model` | réponse forgée depuis le gabarit, aucun appel au fournisseur |
| `TestPlugins_TimeRestriction` | `acme/e2e-open`, `acme/e2e-closed` | `time-restriction` | 200 dans la plage, 403 hors plage avec événement `request.blocked` ; la plage fermée vise un jour qui n'est pas aujourd'hui (UTC) |
| `TestPlugins_PromptGuard` | `acme/e2e-guard` | `prompt-guard` | injection flagrante refusée (403) sans appel amont, question honnête servie |
| `TestPlugins_RequestHeaders` | `acme/e2e-headers` | `script-processor` → `trace` | serveur lancé avec `XOLO_PLUGINS_HEADER_ALLOWLIST=x-xolo-project, X-Tag` : le script lit `X-Xolo-Project` et `X-Tag` (valeurs répétées jointes par `, `), jamais `Authorization`, `Cookie` ni un en-tête non listé |
| `TestPlugins_Telemetry` | `acme/e2e-telemetry` | `request-inspector`, `text-classifier`, `energy-estimator`, `budget-pressure`, `script-processor` → `trace` | nombre de messages, catégorie `code` par règle, énergie > 0, budget présent (jeton de Carol), doublement par script Tengo |
| `TestPlugins_UnconvertibleMessagesFailClosed` | `acme/e2e-bad-messages`, `acme/e2e-bad-claude` ; middleware `e2e-bad-messages` sur `acme/e2e-bad-middleware` et `acme/e2e-bad-middleware-claude` | `script-processor` | un nœud qui renvoie des messages que le proxy ne sait pas convertir fait échouer la requête (500 `pipeline_error`) sans appel amont, depuis un modèle virtuel comme depuis un middleware, sur `/v1/chat/completions` et `/v1/messages` (chemins traduit et relayé), en flux ou non : la conversation du client ne part jamais à la place de la réécriture |

### Guides de la documentation (`guides_test.go`)

Chaque guide de `docs/fr/guides` fournit un bundle. Le harnais
crée un modèle virtuel par bundle, tel que publié, après la validation qu'un
import lui appliquerait ; seule l'adresse du serveur MCP d'exemple est
remplacée par celle d'un faux serveur MCP (`rechercher`, `lire_document`,
`supprimer_document`, ce dernier hors du filtre d'outils du guide). Le faux
fournisseur appelle `rechercher` à une requête non streamée qui le propose,
puis répond en recopiant le résultat de l'outil. Les requêtes EventQL citées
par les guides sont compilées et confrontées aux événements réels.

| Test | Modèle virtuel | Attendu |
|---|---|---|
| `TestGuides_PersonalData` | `acme/assistant-confidentiel` | le fournisseur ne voit que des jetons, la réponse restitue le nom et la ville, événement `sensitive-data.detected` avec `types=LOC:1,PER:1` ; une demande sans donnée personnelle part telle quelle |
| `TestGuides_ToolAgent` | `acme/agent-documentaire` | seuls les deux outils du filtre sont proposés, le modèle appelle `rechercher` et répond à partir du document ; injection directe refusée (403) sans appel au fournisseur ni au serveur MCP ; document piégé renvoyé par l'outil refusé (403) avant que le modèle ne le lise, événement `segment=tool` ; canari expurgé de la réponse, événement `canary_leak` |
| `TestGuides_AutoSelection` | `acme/auto` | salutation vers le modèle léger, question ordinaire vers le standard, conception d'architecture vers l'expert, image vers le modèle vision ; la trace porte le score et le modèle retenu |
| `TestGuides_CustomEvents` | `acme/assistant-budget` | loin de la fin du budget (le seed le calibre autour de la moitié), la trace `fin-de-budget`, conditionnée par un `compare` à 80 %, n'enregistre rien ; l'alerte du guide reconnaît l'événement attendu et pas les autres traces |

### Pseudonymizer (`pseudonymizer_test.go`)

| Test | Modèle | Attendu |
|---|---|---|
| `TestPseudonymizer_TagStrategy_RoundTrip` | `acme/gpt-4o-mini` | le fournisseur ne voit que des jetons `⟦PERSON_…⟧`, la réponse restitue les noms, événement `sensitive-data.detected` avec `types=LOC:1,PER:1` |
| `TestPseudonymizer_NoPersonalData_Passthrough` | `acme/gpt-4o-mini` | message transmis tel quel, aucun événement de détection |
| `TestPseudonymizer_IndecisEngine_RoundTrip` | `acme/e2e-indecis` | moteur `indecis`, son modèle téléchargé au premier appel : le fournisseur ne voit ni le prénom, ni l'âge, ni la ville, ni le diagnostic, la réponse restitue le prénom et le diagnostic, événement `sensitive-data.detected` |
| `TestPseudonymizer_HashWithoutKey_FailsClosed` | `acme/gpt-4o` | 403, le fournisseur ne reçoit rien, événement `request.blocked` avec `reason=hash_key_missing` |
| `TestPseudonymizer_MessagesStreamRestoresToolCallArguments` | `acme/gpt-4o-mini` | route Messages en flux vers un fournisseur `openai` : le placeholder que le modèle recopie d'un `tool_result` dans les arguments d'un appel d'outil, découpé entre deux fragments, revient restitué dans l'`input` du `tool_use` |
| `TestPseudonymizer_MessagesRelayDoesNotRestoreAnEarlierPlaceholderToSomeoneElse` | `acme/e2e-claude` | relais vers un fournisseur `anthropic` : un placeholder d'un tour précédent, relu dans un bloc de raisonnement, n'est restitué ni à la personne de la requête en cours ni tel quel |

### Format de sortie sur `/v1/messages` (`messages_format_test.go`)

| Test | Modèle | Attendu |
|---|---|---|
| `TestMessagesRoute_OutputFormatReachesTheProvider` | `acme/e2e-fast`, `acme/e2e-claude-direct` | le schéma de `output_config.format`, ou de l'ancien `output_format`, atteint le fournisseur dans les termes de son API ; `output_config.format` l'emporte quand les deux sont présents, un autre type que `json_schema` est ignoré |
| `TestMessagesRoute_RelayedStreamKeepsAnUnknownOutputFormat` | `acme/e2e-claude-direct` | flux relayé : un type inconnu de Xolo arrive tel quel au fournisseur |
| `TestMessagesRoute_OutputFormatWithoutSchemaIsRefused` | `acme/e2e-fast`, `acme/e2e-claude-direct` | `json_schema` sans schéma objet : 400 `invalid_request_error` sans appel amont, requête relayée en flux comprise |

### Cache de prompt Anthropic (`cache_control_test.go`)

| Test | Modèle | Attendu |
|---|---|---|
| `TestCacheControl_ReachesAnthropicUpstream` | `acme/e2e-claude-direct` | le bloc `system` annoté `cache_control` arrive tel quel sur `/v1/messages`, dans le champ `system` de premier niveau |
| `TestCacheControl_NotEmittedOnOpenAIUpstream` | `acme/e2e-fast` | témoin : la même requête vers un fournisseur `openai` ne porte aucun `cache_control` |
| `TestCacheControl_SurvivesARewritingNode` | `acme/e2e-claude` | le pseudonymizer réécrit le message utilisateur sans perdre le point de cache |
| `TestCacheControl_CachedTokensAreRecorded` | `acme/e2e-claude` | l'enregistrement d'usage porte les tokens lus dans le cache et les facture au tarif « prompt en cache » ; les écritures de cache sont comptées au tarif plein |
| `TestCacheControl_OnMessageContentPart` | `acme/e2e-claude-direct` | un breakpoint posé sur une partie de contenu atteint l'amont sur le dernier bloc du message |
| `TestCacheControl_OutputWindowIsTheDefaultMaxTokens` | `acme/e2e-claude-direct` | sans `max_tokens` client, c'est la fenêtre de sortie du modèle (plafonnée à 16 384) qui part à l'amont |
| `TestCacheControl_StreamingRoundTrip` | `acme/e2e-claude-direct` | la route OpenAI en streaming traverse le provider Messages ; le faux amont flushe chaque événement SSE, les deltas reconstituent la réponse et les compteurs de cache sont enregistrés comme en non streamé |
| `TestCacheControl_MissingCachedTariffFallsBackToFullRate` | `acme/e2e-claude-direct` | sans tarif de cache, les tokens en cache sont facturés au tarif plein, jamais gratuits |

### Décisions (`decisions_test.go`)

| Test | Modèle | Attendu |
|---|---|---|
| `TestDecisions_ServedAndBilled` | `acme/e2e-jev` | `POST /api/v1/decisions` atteint `/v1/systemone` avec le modèle réel et l'état, sans le jeton Xolo ; le client reçoit les réponses et l'usage ; l'usage enregistré facture les tokens d'entrée et de sortie, alors que le middleware global du seed couvre l'organisation |
| `TestDecisions_EachModelToItsRoute` | `acme/e2e-fast`, `acme/e2e-jev` | une décision vers un modèle de complétion et une complétion vers un modèle de décision sont refusées (400) en nommant la bonne route, sans appel amont |

### Sessions OIDC (`oidc_session_test.go`)

| Test | Attendu |
|---|---|
| `TestOIDCDurableSession` | un serveur dédié, configuré avec un fournisseur OIDC factice (`httptest` : discovery, authorize, token, userinfo, JWKS), ouvre une session à la connexion ; le cookie reste valide après un redémarrage ; un `logout_token` signé envoyé sur `/auth/oidc/providers/fakeidp/backchannel-logout` le révoque ; le rejeu du même jeton répond 200 sans toucher la session suivante, un jeton invalide répond 400 |

### Cycle de vie (`lifecycle_test.go`)

| Test | Attendu |
|---|---|
| `TestLifecyclePurge` | un serveur dédié, multi-tenant, cycle de vie activé (rétention et sondage d'une seconde) : un tenant provisionné avec une organisation et un membre est supprimé (`DELETE` → 202 et `ETag`), son export se vérifie et se confirme avec son condensat ; le worker le purge, le tenant répond 404, son identifiant est refusé à la réutilisation (409 `resource_deleted`) et seul `tenant.deleted.v1` reste dans le flux à son sujet |

Le pseudonymizer est branché par quatre middlewares (`mw-e2e-pseudo-tag`,
`mw-e2e-pseudo-hash`, `mw-e2e-pseudo-claude`, `mw-e2e-pseudo-indecis`) enveloppant chacun un seul modèle ; les autres scénarios
passent par des modèles virtuels dédiés, tous déclarés dans `fixtures_test.go`
avec un petit constructeur de graphes (`newGraph().generator("gen")…`).

Le harnais ajoute quatre modèles au fournisseur factice : `acme/e2e-fast`,
`acme/e2e-strong`, `acme/e2e-indecis`, et `acme/e2e-broken` auquel le faux serveur répond toujours
503. Les plugins `mcp-bridge` (serveur MCP requis), `llm-classifier` (réponse
JSON structurée d'un modèle requise) et `fuzzy-evaluator` ne sont pas couverts.

## Ajouter un scénario

- Réutiliser `chat(t, jeton, modèle, texte)`, `env.provider.Requests()`,
  `waitForEvent` et `assertNoEvent` ; les événements étant écrits en
  arrière-plan, toujours passer par ces deux dernières plutôt que lire la
  base immédiatement.
- Un nouveau pipeline se déclare dans `virtualModelGraphs()` sous un nouveau
  nom `acme/e2e-…` ; un comportement de middleware s'ajoute dans
  `createMiddlewares`, ciblé sur un modèle du seed encore libre
  (`acme/mistral-small` par exemple) pour ne pas interférer avec les scénarios
  existants.
- Choisir des phrases de test sans entité nommée quand on veut un passe-plat :
  le modèle NER reconnaît légitimement « France » comme un lieu.
- `XOLO_E2E_KEEP=1` conserve le répertoire de travail (binaires, base,
  `server.log`) et affiche son chemin, pour analyser un échec.

## Prérequis

- Go, et l'accès réseau lors de la première exécution : le plugin télécharge le
  modèle NER français (~70 Mio) dans `~/.cache/go-anon`. Le workflow met ce
  répertoire en cache.
- Aucun Docker, aucune clé d'API réelle : les clés du seed sont factices et le
  fournisseur factice ignore l'en-tête `Authorization`.
