# script-processor

> Plugin livré par défaut, famille « Décision ». Retour à la [vue d'ensemble des nœuds](../index.md).

**script-processor** exécute un script [Tengo](https://github.com/d5/tengo) avec des ports libres.

## Ports

Les ports d'entrée et de sortie se déclarent dans la configuration, un nom et un type chacun. Les entrées acceptent aussi `request` et `response`, les sorties `request`.

## Configuration

Ce plugin ouvre son propre écran de configuration dans le panneau de droite.

| Champ | Rôle | Défaut |
| --- | --- | --- |
| `script` | Script Tengo, un module qui exporte `func(ctx)` (65536 caractères au plus) |  |
| `inputs` | Ports d'entrée |  |
| `outputs` | Ports de sortie |  |
| `timeout_ms` | Durée maximale d'exécution du script, en millisecondes (plafonnée à 10000) | 500 |

La limite couvre la compilation et l'exécution du script ; un script terminé juste à la limite peut échouer au lieu de réussir. La compilation n'est pas interruptible : elle est bornée par la taille du script (65536 caractères au plus). La préparation des entrées (`ctx.inputs`, `ctx.request`, `ctx.headers`) précède le minuteur et n'entre pas dans la limite.

## En pratique

Le script reçoit `ctx.inputs`, `ctx.request` et `ctx.headers`, renvoie `{ outputs: {...} }` et peut réécrire les messages en renvoyant aussi `messages`. Un script qui réécrit les messages doit déclarer une sortie de type `request`, reliée au nœud suivant sur le chemin du modèle. Xolo alimente lui-même cette sortie avec la requête reçue et les messages renvoyés. Le script n'a rien à mettre dans `outputs` pour elle. Sans cette liaison, la requête est refusée, sauf si le script renvoie les messages à l'identique.

`ctx.request["messages"]` contient les messages qui entrent dans le nœud. Sur la route Anthropic Messages, le prompt système du client en fait partie, en tête et avec le rôle `system`, comme sur la route chat completions. Un script qui ne le renvoie pas le retire de la requête.

Ce nœud sert de recours pour tout ce que les nœuds déclaratifs ne couvrent pas. Un script qu'un `compare` et un `select` pourraient remplacer mérite d'être remplacé.

`ctx.headers` contient les en-têtes de la requête que l'instance autorise (`XOLO_PLUGINS_HEADER_ALLOWLIST`), sous leur nom canonique : `ctx.headers["X-Xolo-Project"]`. Un en-tête absent ou non autorisé vaut `undefined`. Sans liste d'autorisation, `ctx.headers` est vide.
