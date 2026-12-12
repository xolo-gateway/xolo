# mcp-bridge

> Plugin livré par défaut, famille « Outils et test ». Retour à la [vue d'ensemble des nœuds](../index.md).

**mcp-bridge** connecte un serveur MCP (Model Context Protocol) et expose ses outils au modèle.

## Ports

| Port | Sens | Type | Requis |
| --- | --- | --- | --- |
| `request` | entrée | request | oui |
| `request` | sortie | request | — |

## Configuration

Ce plugin ouvre son propre écran de configuration dans le panneau de droite.

| Champ | Rôle | Défaut |
| --- | --- | --- |
| `endpoint` | URL du serveur MCP, avec des variables résolues à chaque requête |  |
| `authHeaderName` | Nom de l'en-tête d'authentification |  |
| `toolFilter` | Outils autorisés, vide pour tous |  |
| `toolPrefix` | Préfixe des noms d'outils présentés au modèle, au format `<prefixe>_<outil>` | vide |
| `resources` | Ressources MCP lues et injectées avant le premier appel, une par ligne |  |
| `prefetchTool` | Outil appelé une fois avant le premier appel au modèle, à chaque requête |  |
| `prefetchArguments` | Arguments JSON de cet outil, avec jetons | `{}` |
| `prefetchLabel` | Titre du bloc injecté |  |
| `prefetchResultTemplate` | Gabarit du résultat, `{{result}}` remplacé par le texte |  |
| `timeoutSeconds` | Délai maximal en secondes |  |
| `maxConsecutiveToolCalls` | Appels d'outils consécutifs au maximum |  |

## En pratique

Le modèle peut appeler les outils pendant la génération. La passerelle exécute l'appel et lui renvoie le résultat. Les secrets d'authentification ne sont jamais écrits dans le graphe. Un résultat d'outil peut contenir des instructions adressées au modèle, ce qu'on appelle une injection indirecte. [`prompt-guard`](./prompt-guard.md) inspecte ces résultats à chaque tour de la boucle d'outils quand il est présent dans le pipeline.

Un modèle n'appelle pas un outil parce qu'on le lui demande, il l'appelle quand il estime en avoir besoin. Quand il saute une recherche documentaire, il répond avec assurance sans s'appuyer sur aucun document. Deux champs règlent ce problème sans écrire de prompt.

`prefetchTool` nomme un outil que la passerelle appelle elle-même avant le premier appel au modèle, à chaque requête. Le résultat est ajouté à la conversation, et le modèle le lit comme un contexte qu'on lui donne. `prefetchArguments` dit avec quoi l'appeler. Ses valeurs peuvent contenir des jetons : `{{last_user_message}}`, `{{user_id}}`, `{{org_id}}`, `{{display_name}}` et `{{session_id}}`. Une requête dont le dernier message utilisateur est vide ne déclenche pas l'appel. Un outil de recherche interrogé avec une question vide renvoie un résultat vide, que le modèle devrait ensuite interpréter. `prefetchResultTemplate` encadre le résultat et `prefetchLabel` lui donne un titre. L'outil pré-appelé doit figurer parmi les outils autorisés. Le pré-appel ne contourne pas le filtre fixé par l'administrateur.

`endpoint` peut dépendre de la requête. Un même nœud interroge alors une destination différente selon l'utilisateur, l'organisation, l'équipe, la conversation ou le projet annoncé par le client, sans dupliquer le nœud ni le modèle virtuel. Les variables reconnues sont `{{user_id}}`, `{{org_id}}`, `{{team_slug}}`, `{{session_id}}` et `{{header:Nom}}`. Cette dernière ne lit qu'un en-tête autorisé par `XOLO_PLUGINS_HEADER_ALLOWLIST` (voir la [configuration](../../../exploitation/configuration.md)). Le filtre `|slug` réduit une valeur à des lettres minuscules, des chiffres et des tirets, sans accents : `{{header:X-Xolo-Project|slug}}` transforme `Mon-Orga/Mon-Projet` en `mon-orga-mon-projet`. Chaque valeur est codée en pourcentage, à l'exception des lettres, des chiffres et de `-`, `.`, `_` et `~`. Une valeur ne peut donc ajouter ni segment de chemin, ni paramètre de requête, ni fragment, où que soit placée la variable : un `/` reçu devient `%2F`, un `&` devient `%26`.

Une variable sans valeur pour la requête rend le nœud inapplicable. C'est le cas d'un en-tête absent ou non autorisé, ou d'une valeur que `|slug` vide entièrement. Le nœud ne propose alors aucun outil, ne lit aucune ressource, ne déclenche aucun pré-appel et ne contacte aucun serveur. Le reste du pipeline continue sans lui. Pour comprendre pourquoi un nœud ne propose rien, passez la journalisation de Xolo au niveau debug (`XOLO_LOGGER_LEVEL=-4`) : chaque requête concernée y laisse une ligne `node not applicable` qui nomme le nœud et la variable restée vide, sans les valeurs de la requête. Une variable ou un filtre inconnu, ou une accolade non appariée, est une erreur de configuration, refusée à l'enregistrement du formulaire.

L'URL résolue identifie la destination. Chaque destination a sa propre session MCP, et en mode OAuth sa propre autorisation : un utilisateur qui passe d'un projet à l'autre n'a pas à autoriser de nouveau le premier. Les autorisations obtenues avant cette version restent valables pour l'URL pour laquelle elles ont été données.

Les variables ne sont acceptées que dans le chemin ou les paramètres de l'URL, après l'adresse du serveur : le schéma, l'hôte et le port s'écrivent en entier. `https://{{org_id}}.memoire.example.com/mcp` ou `https://{{header:X-Host}}/mcp` sont refusés à l'enregistrement, et un nœud déjà configuré ainsi échoue comme mal configuré sans contacter de serveur. Une requête ne choisit donc jamais le serveur qui reçoit le secret du nœud ou vers lequel part la découverte OAuth.

Sur ce serveur, un en-tête et `{{session_id}}` sont envoyés par le client, sans vérification : avec `{{header:X-Xolo-Project}}` seul, un client peut viser le projet de n'importe quelle organisation. `{{user_id}}`, `{{org_id}}` et `{{team_slug}}`, eux, sont établis par Xolo : l'équipe n'est attribuée que si le membre y a accès. Deux usages sont sûrs.

- **Restreindre le choix au périmètre de l'appelant.** L'URL contient aussi `{{org_id}}` ou `{{user_id}}`, par exemple `https://memoire.example.com/{{org_id}}/{{header:X-Xolo-Project|slug}}`. La valeur de l'en-tête étant codée, le client ne peut pas sortir de son organisation, ou de son propre espace avec `{{user_id}}`. Avec `{{org_id}}`, un membre peut viser tous les projets de son organisation. Le serveur MCP doit cloisonner ses données selon ce chemin.
- **Laisser le serveur MCP contrôler l'accès.** En mode OAuth, chaque appel porte le jeton de l'utilisateur, et le serveur vérifie ses droits sur le projet demandé. C'est la seule façon de réserver un projet à certains membres d'une organisation.

En authentification statique, le serveur reçoit le même secret de tous les appelants et ne peut pas les distinguer : une URL dont un en-tête ou `{{session_id}}` choisit seul la destination ouvre à chaque client toutes les destinations du serveur. Xolo l'accepte, car le serveur peut ne rien exposer de sensible, mais c'est à l'administrateur d'en juger.

`toolPrefix` permet de placer dans un même pipeline plusieurs serveurs MCP qui exposent des outils de même nom, par exemple deux mémoires offrant chacune `recall` et `retain`. Sans préfixe, le modèle recevrait deux outils homonymes, ce que certains fournisseurs refusent, et l'appel serait ambigu. Avec le préfixe `projet`, l'outil `recall` du serveur est présenté au modèle sous le nom `projet_recall`, et le plugin retire le préfixe avant d'appeler le serveur. Un appel qui ne porte pas le préfixe est refusé sans contacter le serveur. `toolFilter` et `prefetchTool` gardent les noms du serveur, sans préfixe. L'outil de connexion OAuth reçoit lui aussi le préfixe. Le préfixe n'accepte que des lettres, des chiffres, `_` et `-`, les seuls caractères que les fournisseurs admettent dans un nom d'outil, et 31 caractères au plus, ce qui laisse la moitié du nom à l'outil du serveur. OpenAI, entre autres, refuse un nom d'outil de plus de 64 caractères, et toute la requête échoue alors. Un outil dont le nom préfixé dépasserait cette limite n'est donc pas proposé au modèle, et le plugin le signale dans ses journaux, au niveau avertissement. Les autres outils du nœud restent proposés.

Deux outils de même nom dans un pipeline, qu'ils viennent de deux nœuds, d'un seul, ou d'un nœud et du modèle virtuel ou du middleware qu'un nœud modèle du pipeline appelle, font échouer la requête (`500 pipeline_error`). Le message d'erreur nomme l'outil et les nœuds qui l'exposent, le nœud modèle tenant lieu du pipeline qu'il appelle. L'outil de connexion OAuth, `mcp_bridge_connect`, porte le même nom dans chaque nœud MCP Bridge : deux nœuds en mode OAuth sans préfixe entrent donc en collision. Choisissez des préfixes distincts, ou un préfixe qui ne produit pas le nom d'un outil d'un autre nœud (le préfixe `projet` donne `projet_recall`, qu'un serveur sans préfixe peut aussi exposer). Un outil envoyé par le client sous le nom d'un outil du pipeline est retiré de la requête et l'outil du pipeline est conservé : c'est lui qui répond à tous les appels de ce nom. Xolo le signale dans ses journaux, au niveau avertissement.

`resources` liste, une par ligne, des ressources MCP désignées par leur URI ou par le nom que le serveur leur donne. Elles sont lues à chaque requête et injectées de la même façon. Une ressource absente ou illisible ne fait pas échouer la requête. Le texte injecté le signale, et l'opérateur le voit dans la réponse du modèle. Un serveur qui n'annonce pas la capacité *resources* n'est pas interrogé. Le contenu binaire est signalé par son type plutôt qu'encodé dans la requête.

Le pré-appel et les ressources passent par les mêmes inspecteurs de résultats d'outils que les appels venant du modèle. Un contexte pré-appelé peut porter une injection indirecte, au même titre qu'une page web rapportée par un outil.

Le contexte injecté est ajouté au dernier message de l'utilisateur, pas dans un message à part. Deux messages utilisateur consécutifs sont refusés par les fournisseurs qui imposent l'alternance des rôles, et fusionnés sans avertissement par les autres. Sans message utilisateur à compléter, le bloc forme le message à lui seul.

Un contenu bloqué par un inspecteur fait refuser la requête, comme un résultat d'outil que `prompt-guard` rejette. Un appel qui échoue, lui, ne fait pas échouer la requête. Le texte injecté dit « the tool failed » et le modèle répond avec ce qu'il a. La différence est voulue. Un serveur injoignable est un incident passager, alors que le rejet d'un contenu jugé hostile est une décision.

Le plugin ouvre **une session MCP par conversation**, et non une par appel. Une session porte l'état que le serveur garde de son côté, une transaction ou un jeu de résultats paginé par exemple. La rouvrir à chaque tour d'outil perdrait cet état. La conversation est celle que la passerelle reçoit du client. Quand le client n'en envoie pas, la passerelle en dérive une de l'utilisateur, de l'organisation, du jeton et du **premier message** de la conversation. Deux conversations qui commencent par le même message partagent alors la même session, et donc l'état que le serveur garde de son côté. Une requête pour laquelle aucune clé n'est dérivable (pas d'organisation ni d'utilisateur résolus) n'est pas mutualisée. Elle ouvre une session pour elle seule et la referme. La session reste ouverte cinq minutes après le dernier appel, puis se referme. Une session que le serveur a terminée est détectée à l'appel suivant, qui la remplace et réessaie une fois.
