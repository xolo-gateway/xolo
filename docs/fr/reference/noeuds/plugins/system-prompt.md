# system-prompt

> Plugin livré par défaut, famille « Transformation de la requête ». Retour à la [vue d'ensemble des nœuds](../index.md).

**system-prompt** ajoute un prompt système, ou remplace celui de la requête.

## Ports

| Port | Sens | Type | Requis |
| --- | --- | --- | --- |
| `request` | entrée | request | non |
| `request` | sortie | request | — |

## Configuration

Ce plugin ouvre son propre écran de configuration dans le panneau de droite.

| Champ | Rôle | Défaut |
| --- | --- | --- |
| `system_prompt` | Le prompt système |  |
| `append` | Ajouter au prompt existant plutôt que le remplacer | `false` |

## Comportement

Quel que soit le mode, la conversation réécrite par le plugin contient **un seul message système, en tête**, même si le client en envoie plusieurs.

- **Remplacement** (`append: false`) : les messages système du client sont supprimés ; seul le prompt configuré est envoyé.
- **Ajout** (`append: true`) : les messages système du client sont regroupés dans l'ordre, séparés par une ligne vide, et le prompt configuré est ajouté à la fin. Il a donc le dernier mot. Si un bloc du client porte un point de cache (`cache_control`), le prompt prend la forme d'une liste de blocs de texte : chaque bloc du client garde son point de cache, et le prompt configuré suit dans un bloc à part. Les blocs sont alors séparés par leur seule frontière : aucune ligne vide n'est ajoutée à leur texte, qui reste celui du client. Sans cela, le cache du fournisseur ne servirait plus le prompt du client.

Un message système envoyé par le client au milieu de la conversation est remonté en tête. En mode ajout, seul le texte des messages système est conservé : le même texte que celui que donne la conversion OpenAI du proxy, quelle que soit la forme des parties de contenu (typées ou non, document texte inclus…). Les pièces jointes (image, audio, fichier binaire) sont ignorées. Ce texte est aussi celui que donne la conversion Anthropic, utilisée sur `/v1/messages`, à l'exception de quelques types de blocs structurels que seule l'une des deux ignore (`refusal`, `server_tool_use`, `web_search_tool_result`) ; aucun n'a sa place dans un message système.

Sur l'endpoint au format Anthropic `/v1/messages`, le champ `system` de premier niveau est traité comme un message système du client : Xolo le place en tête de la conversation que le plugin réécrit, puis renvoie au fournisseur, dans ce même champ, le prompt système qui en résulte. Le fournisseur reçoit donc là aussi un seul prompt système, en remplacement comme en ajout.

> **Attention** : seuls les messages de rôle `system` sont traités. Le proxy considère aussi le rôle `developer` comme un prompt système, mais le plugin le laisse en place : en mode remplacement, les instructions `developer` du client sont conservées, et dans les deux modes le fournisseur peut recevoir plusieurs prompts système.

## En pratique

Reliez sa sortie `request` au nœud suivant, sinon la modification est perdue.
