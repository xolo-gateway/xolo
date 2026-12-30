# Applications

![Page Application](./screenshots/applications/image1.png)

## Qu'est-ce qu'une application ?

Une application est une configuration M2M (machine-to-machine) qui permet à des services externes de se connecter à Xolo. Chaque application dispose de ses propres jetons API pour l'authentification.

### Cas d'usage

- **OpenWebUI** : intégration avec l'interface web OpenWebUI
- **Scripts automatisés** : scripts ou services qui interrogent l'API Xolo
- **CI/CD** : intégration dans des pipelines de développement
- **Applications personnalisées** : toute application nécessitant un accès programmatique

## Accéder aux applications

1. Allez dans votre organisation : `/orgs/{slug}/`
2. Cliquez sur **Applications** dans le menu admin
   ![Page Application](./screenshots/applications/image1.png)

> **Note** : Vous devez disposer de la permission `applications:write` pour créer ou modifier des applications.

La liste indique, pour chaque application, ses **requêtes** et son **coût**
des 30 derniers jours, dans la devise de l'organisation (les requêtes couvertes
par un abonnement comptent pour leur valeur équivalente). Ces deux colonnes ne
sont remplies que pour qui peut consulter l'usage de l'organisation
(`usage:read`).

## Créer une application

1. Cliquez sur **Nouvelle application**
   ![Nouvelle application](./screenshots/applications/image2.png)

2. Remplissez les informations :
   ![Formulaire application](./screenshots/applications/image3.png)

| Champ           | Description                                       |
| --------------- | ------------------------------------------------- |
| **Nom**         | Nom de l'application (par exemple « OpenWebUI Production ») |
| **Description** | Description optionnelle                           |
| **Équipe**      | Équipe à laquelle l'application est rattachée (optionnel) |

3. Cliquez sur **Enregistrer**.

Une application rattachée à une [équipe](./equipes.md) utilise les modèles de l'équipe, et toutes ses requêtes sont débitées sur le budget de l'équipe. Elle ne peut pas nommer une autre équipe. Ses rôles continuent de régler les sections d'administration qu'elle atteint et, avec `model:use:org`, l'accès à tous les modèles de l'organisation.

## Gérer les tokens API

Chaque application peut disposer de plusieurs tokens API.

### Générer un token

1. Ouvrez l'application en modification
   ![Modification application](./screenshots/applications/image4.png)
2. Dans la section **Jetons d'API**, remplissez :
   - **Libellé** : nom descriptif (par exemple « Jeton production »)
   - **Expiration (jours)** : durée de validité (par exemple 365 pour un an)
3. Cliquez sur **Générer un jeton**
   ![Générer un token](./screenshots/applications/image5.png)
4. Résultat :
   ![Résultat](./screenshots/applications/image6.png)

### Révoquer un token

Un token révoqué devient invalide immédiatement. Pour en révoquer un :

- Cliquez sur l'icône **Révoquer** (corbeille) sur la ligne du token concerné, puis confirmez
  ![Révoquer](./screenshots/applications/image7.png)

> **Attention** : Un token révoqué ne peut pas être récupéré. Vous devez en générer un nouveau.

### Expiration des tokens

| Situation                     | Comportement                                         |
| ----------------------------- | ---------------------------------------------------- |
| **Date d'expiration définie** | Le token devient invalide à la date indiquée         |
| **Aucune expiration**         | Le token reste valide jusqu'à sa révocation manuelle |

## Modifier ou désactiver une application

1. Cliquez sur **Modifier** sur la ligne de l'application
2. Modifiez les informations :
   - **Nom** : nouveau nom de l'application
   - **Description** : nouvelle description
   - **Active** : cochez ou décochez la case pour activer ou désactiver l'application

> **Note** : Une application désactivée ne peut plus utiliser ses tokens API.

## Supprimer une application

1. Ouvrez l'application en modification
2. Dans la **Zone de danger**, cliquez sur **Supprimer l'application**

> **Attention** : Cette action supprime également tous les tokens associés. Les services utilisant ces tokens perdront immédiatement leur accès.

## Jetons d'application vs jetons utilisateurs

Xolo propose deux types de jetons d'authentification :

| Caractéristique | Jetons d'application                               | Jetons API utilisateurs                 |
| --------------- | -------------------------------------------------- | --------------------------------------- |
| **Création**    | Par un admin, dans les paramètres de l'application | Par chaque utilisateur, dans son profil |
| **Expiration**  | Configurable (par exemple 365 jours)                     | Configurable, ou illimitée              |
| **Cas d'usage** | Services M2M (OpenWebUI, scripts)                  | Accès personnel à l'API                 |
| **Identité**    | L'application est identifiée, pas l'utilisateur    | L'utilisateur est identifié             |

### Recommandations

- Utilisez les **jetons d'application** pour les services automatisés (CI/CD, scripts, OpenWebUI)
- Utilisez les **jetons API utilisateurs** pour l'accès personnel à l'API

## Utilisation des tokens API

### Format d'authentification

Utilisez le token dans l'en-tête HTTP `Authorization` :

```bash
Authorization: Bearer <votre_token_api>
```

### Exemple avec curl

```bash
curl -X POST https://xolo.example.com/api/v1/chat/completions \
  -H "Authorization: Bearer xlo_abc123def456" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "mon-org/gpt-4o",
    "messages": [{"role": "user", "content": "Hello!"}]
  }'
```

### Portée d'un token et endpoint `GET /api/v1/models`

Un token, d'application ou d'utilisateur, est rattaché à une seule organisation,
celle dans laquelle il a été émis. Cette portée s'applique de la même
manière à toutes les requêtes authentifiées par ce token, y compris
`GET /api/v1/models`, qui renvoie uniquement les modèles activés de cette
organisation.

Concrètement :

- **Jeton d'application** : `GET /api/v1/models` renvoie les modèles activés de l'organisation de l'application.
- **Jeton d'utilisateur multi-organisations** : `GET /api/v1/models` ne renvoie que les modèles activés de l'organisation du jeton. Les autres appartenances de l'utilisateur sont ignorées, comme pour le proxy. Les modèles virtuels personnels (`~/...`) suivent une règle distincte. Ils sont inclus dès que l'utilisateur dispose, dans l'organisation du jeton, de la permission `personal-vm:create` ou du rôle Propriétaire. La liste n'est cependant pas filtrée par organisation : un modèle virtuel personnel appartient à son utilisateur, pas à une organisation, et tous les `~/...` de cet utilisateur sont donc renvoyés.
- **Session OIDC (utilisateur humain)** : `GET /api/v1/models` renvoie l'union des modèles activés de toutes les organisations dont l'utilisateur est membre. Un appel au proxy est alors imputé à l'organisation que désigne le nom du modèle.
- **Équipes** : un modèle accessible par une équipe est listé sous la forme `<organisation>/<équipe>/<modèle>`, une fois par équipe. Un modèle accessible par `model:use:org` l'est sous la forme `<organisation>/<modèle>`. Un jeton rattaché à une équipe ne voit que les noms de son équipe.
- **Session issue de `POST /auth/token/login`** : Xolo crée la session à partir d'un jeton Xolo, d'utilisateur ou d'application, et la rattache à l'organisation du jeton. `GET /api/v1/models` ne renvoie alors que les modèles activés de cette organisation, comme pour le jeton correspondant. Les autres appartenances de l'utilisateur sont ignorées. Pour une application, il s'agit de l'organisation de l'application. Seul le canal d'authentification distingue ce cas de celui du jeton : un cookie de session au lieu de l'en-tête `Authorization`.

### Capacités et tarif des modèles listés

Chaque modèle de `GET /api/v1/models` suit le format OpenRouter :

- `description` ;
- `context_length` ;
- `top_provider.context_length` et `top_provider.max_completion_tokens`, la fenêtre de contexte et le nombre maximal de tokens que le modèle peut écrire dans une réponse, pour dimensionner `max_tokens`. Un modèle virtuel publie les plus petites fenêtres de ses candidats, ou sa surcharge `MaxOutputTokens`. Une fenêtre inconnue est omise, et seuls les modèles de complétion ont cet objet. `per_request_limits` reste la limite de tokens fixée par l'opérateur ;
- `architecture.input_modalities`, qui contient `image` quand le modèle lit les images ;
- `supported_parameters`, qui contient `tools` et `reasoning` selon ses capacités ;
- `pricing.prompt` et `pricing.completion`, exprimés en unités monétaires pour 1 000 tokens, et `pricing.input_cache_read`, le prix des tokens de prompt que le fournisseur sert depuis son cache (le prix du prompt quand le modèle n'en fixe pas). `pricing.input_cache_write` est le prix des tokens que le fournisseur écrit dans son cache, avec la même règle. Une complétion compte ces tokens dans `usage.prompt_tokens_details.cached_tokens`, que `usage.prompt_tokens` inclut.

Xolo y ajoute un objet `xolo` :

```json
"xolo": {
  "capabilities_declared": true,
  "currency": "EUR",
  "kind": "completion",
  "source": {
    "scope": "team",
    "org": {"slug": "acme", "name": "Acme"},
    "team": {"slug": "juridique", "name": "Juridique"},
    "model": "gpt-4o"
  }
}
```

- `capabilities_declared` vaut `false` pour un modèle virtuel dont le pipeline ne permet pas de déduire les capacités et qui n'en déclare pas dans son catalogue. Sa fiche ressemble alors à celle d'un modèle texte seul et gratuit. Ces valeurs nulles signifient « inconnu », pas « absent ».
- `currency` est la devise du fournisseur du modèle. Elle est absente quand le prix n'est pas connu, par exemple pour un modèle virtuel non déduit, pour des candidats facturés dans des devises différentes, ou quand la liste des fournisseurs n'a pas pu être lue.
- `kind` indique les routes auxquelles le modèle répond : `completion`, `embeddings` pour `/embeddings`, ou `decision` pour `/decisions` seulement.
- `source` indique d'où vient le nom de la fiche, pour qu'un client n'ait jamais à analyser l'`id` : un nom local peut contenir `/`, et `acme/meta/llama` peut être le modèle `meta/llama` de l'organisation `acme`.
  - `scope` vaut `org` pour un nom `<organisation>/<modèle>`, `team` pour `<organisation>/<équipe>/<modèle>`, `personal` pour `~/<modèle>`.
  - `org` et `team` donnent le `slug` et le nom affichable `name`. `org` est renseigné pour les portées `org` et `team`, `team` pour la portée `team` ; une fiche personnelle peut porter les deux, comme décrit plus bas. Un `name` qui n'a pas pu être lu est vide.
  - `model` est le nom local. Avec `org.slug`, il regroupe les fiches d'un même modèle listé sous plusieurs noms.
  - Sur une fiche personnelle, `team` est l'équipe à laquelle les requêtes du modèle sont imputées dans l'organisation de la requête, avec cette organisation dans `org`. Cette organisation est celle du jeton, sinon, pour une session ou un jeton d'un fournisseur d'identité, l'organisation que le membre a rejointe en premier : l'équipe du jeton quand il est rattaché à une équipe, sinon l'équipe configurée sur le modèle, sinon, quand le modèle n'en configure aucune et que le membre n'a pas l'accès à toute l'organisation, la seule équipe du membre. Les deux sont absents quand aucune équipe n'est imputée : l'organisation seule l'est, ou la requête serait refusée (le membre n'est plus dans cette équipe, doit en choisir une parmi plusieurs, ou ne peut pas utiliser de modèles virtuels personnels dans cette organisation).
  - Une fiche sans `source` vient d'une version antérieure de Xolo.

> **Note** : Dans les versions antérieures à la correction du ticket [#48](https://github.com/xolo-gateway/xolo/issues/48), un jeton d'application recevait une liste vide sur `GET /api/v1/models`.

## Intégration avec OpenWebUI

OpenWebUI se connecte à Xolo comme à n'importe quelle API compatible OpenAI : il suffit de lui donner l'URL de base de Xolo et un jeton d'application.

### Configuration

Dans l'interface d'administration d'OpenWebUI, ajoutez une connexion OpenAI avec l'URL `https://xolo.example.com/api/v1` et le jeton de l'application comme clé.

### Variables d'environnement

La même connexion se déclare au démarrage d'OpenWebUI :

```bash
OPENAI_API_BASE_URL=https://xolo.example.com/api/v1
OPENAI_API_KEY=xlo_votre_token_application
```

### Vérification

Après configuration, les modèles Xolo apparaissent dans la liste des modèles disponibles d'OpenWebUI.

## Permissions

| Action                     | Permission requise   |
| -------------------------- | -------------------- |
| Consulter les applications | `applications:read`  |
| Créer, modifier, supprimer | `applications:write` |
