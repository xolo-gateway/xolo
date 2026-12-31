# Nœuds de pipeline : intégrés et plugins

Un pipeline de [modèle virtuel](../../organisation/modeles-virtuels.md) ou de [middleware](../../organisation/middlewares.md) est un graphe. Chaque nœud lit des valeurs sur ses ports d'entrée et en produit sur ses ports de sortie. Le moteur exécute les nœuds dans l'ordre des liaisons, du nœud `generator` jusqu'au nœud `sink`.

Cette page décrit chaque nœud livré avec Xolo : ce qu'il fait, ses ports, ce qu'on configure, et quand s'en servir. Pour écrire un plugin sur mesure, voir le [guide de développement](../../developpement/plugins.md).

![Un pipeline qui combine la plupart des nœuds décrits ici](./screenshots/pipeline-overview.png)

La palette de gauche liste les nœuds intégrés puis les plugins chargés. Le panneau de droite configure le nœud sélectionné et rappelle ses ports.

![La palette de l'éditeur](./screenshots/palette.png)

## Les ports

Un port a un type. L'éditeur n'accepte de relier qu'une sortie et une entrée de même type.

| Type | Contenu |
| --- | --- |
| `request` | La requête de complétion, messages compris |
| `response` | La réponse du modèle |
| `string` | Une chaîne, le plus souvent un nom de modèle |
| `number` | Un nombre, le plus souvent un score entre 0 et 1 |
| `boolean` | Vrai ou faux |

Un port d'entrée marqué requis doit être connecté, sinon le bandeau en bas de l'éditeur le signale et le pipeline ne s'enregistre pas. Un port d'entrée non requis peut rester libre. Le nœud applique alors sa valeur de configuration, ou ignore ce port.

### Ce que transporte `request`

Un nœud lit la requête qui arrive par sa liaison `request`, et elle seule. L'ordre dans lequel les liaisons ont été tracées n'y change rien.

- `generator` émet la requête d'origine. Tous les nœuds reliés directement à lui lisent cette même requête, même si un autre nœud la réécrit ailleurs dans le graphe.
- Un nœud qui réécrit les messages (`system-prompt`, `pseudonymizer`, un `script-processor` qui renvoie `messages`) émet la requête réécrite sur sa sortie `request`.
- Un nœud qui ne réécrit rien émet la requête qu'il a reçue.
- Le modèle reçoit la requête qui arrive sur son port `request`. Si c'est un modèle virtuel, son `generator` émet cette requête.

Ainsi, un `prompt-guard` relié à `generator.request` analyse le texte d'origine. Relié à `pseudonymizer.request`, il analyse le texte pseudonymisé.

Une entrée `request` ne reçoit qu'une seule liaison. Un nœud relié à la fois à `generator.request` et à `pseudonymizer.request` sur la même entrée lirait la requête de la liaison tracée en dernier : Xolo refuse la requête avec une erreur 500 qui nomme le nœud et son entrée. Gardez la liaison qui amène la requête voulue, en général celle du `pseudonymizer`.

Un nœud qui réécrit les messages doit se trouver sur le chemin `request` qui mène au modèle. Sinon, le modèle recevrait le texte sans ses modifications, et en clair dans le cas du `pseudonymizer`. Xolo refuse alors la requête avec une erreur 500 qui nomme le nœud à relier.

Un nœud qui renvoie les messages tels qu'il les a reçus ne réécrit rien : la requête passe. Un `pseudonymizer` mal relié laisse donc passer une requête sans donnée à masquer, et fait refuser la première qui en contient. Xolo le signale à chaque requête par un avertissement dans les journaux du serveur.

Un nœud sans port d'entrée s'exécute au début. C'est le cas de `value`, `model_ref`, `sample`, `context` et `date_range`.

Chaque nœud intégré accepte un libellé libre, dans le panneau de droite. Quand il est renseigné, la carte l'affiche à la place de son résumé calculé. « modèle selon complexité » sur un `select` ou « soirée ? » sur un `compare` disent ce que le nœud décide, là où « > 0,6 » dit seulement comment il est réglé. Sur un `trace`, le libellé devient aussi le message de l'événement.

## Nœuds intégrés

Ils font partie du serveur. Ils n'exigent aucun binaire de plugin et se comportent de la même façon sur toutes les installations. Chacun est décrit dans [Nœuds intégrés](./noeuds-integres.md).

| Nœud | Rôle |
| --- | --- |
| [`generator et sink`](./noeuds-integres.md#generator-et-sink) | Entrée et sortie obligatoires du pipeline |
| [`model`](./noeuds-integres.md#model) | Appelle un modèle réel ou virtuel |
| [`model_ref`](./noeuds-integres.md#model_ref) | Émet le nom d'un modèle choisi dans une liste |
| [`model_fallback`](./noeuds-integres.md#model_fallback) | Essaie plusieurs modèles dans l'ordre jusqu'au premier qui répond |
| [`value`](./noeuds-integres.md#value) | Émet une valeur fixe |
| [`compare`](./noeuds-integres.md#compare) | Compare un nombre à un seuil et émet un booléen |
| [`select`](./noeuds-integres.md#select) | Choisit une chaîne selon un booléen |
| [`math`](./noeuds-integres.md#math) | Combine jusqu'à quatre nombres |
| [`sample`](./noeuds-integres.md#sample) | Sélectionne un pourcentage des requêtes |
| [`context`](./noeuds-integres.md#context) | Expose l'heure, le jour et d'autres faits sur la requête |
| [`date_range`](./noeuds-integres.md#date_range) | Émet vrai pendant des périodes du calendrier |
| [`trace`](./noeuds-integres.md#trace) | Enregistre des valeurs dans un événement |
| [`block`](./noeuds-integres.md#block) | Refuse la requête quand un booléen est vrai |
| [`note`](./noeuds-integres.md#note) | Bloc de texte sur le canevas, sans effet |

## Plugins livrés par défaut

Les plugins sont des binaires séparés, chargés depuis `XOLO_PLUGINS_DIR`. L'image Docker officielle les embarque tous. Un plugin absent d'une installation apparaît en erreur dans l'éditeur.

Ceux qui ont leur propre écran de configuration l'ouvrent dans le panneau de droite. Les autres présentent un formulaire généré depuis leur schéma de configuration.

### Analyse de la requête

Ces plugins lisent la requête et produisent des mesures. Ils ne modifient rien. Ils servent à alimenter un routage. Leurs sorties vont dans `compare`, `math`, `select`, `fuzzy-evaluator` ou `script-processor`.

| Plugin | Rôle |
| --- | --- |
| [`request-inspector`](./plugins/request-inspector.md) | Relève les faits structurels |
| [`complexity-scorer`](./plugins/complexity-scorer.md) | Évalue la difficulté de la demande courante |
| [`text-classifier`](./plugins/text-classifier.md) | Range la demande dans une catégorie sans appeler de modèle |
| [`llm-classifier`](./plugins/llm-classifier.md) | Fait classer la demande par un modèle de l'organisation, via la passerelle |
| [`energy-estimator`](./plugins/energy-estimator.md) | Estime l'énergie d'une inférence |
| [`budget-pressure`](./plugins/budget-pressure.md) | Mesure la part du budget déjà consommée par l'utilisateur |
| [`prompt-guard`](./plugins/prompt-guard.md) | Cherche les tentatives de manipulation de l'assistant sans appeler de modèle |

### Décision

Ces plugins transforment des mesures en décision quand `compare` et `select` ne suffisent plus.

| Plugin | Rôle |
| --- | --- |
| [`fuzzy-evaluator`](./plugins/fuzzy-evaluator.md) | Applique des règles de logique floue à des nombres |
| [`script-processor`](./plugins/script-processor.md) | Exécute un script [Tengo](https://github.com/d5/tengo) avec des ports libres |

### Transformation de la requête

| Plugin | Rôle |
| --- | --- |
| [`system-prompt`](./plugins/system-prompt.md) | Ajoute un prompt système, ou remplace celui de la requête |
| [`pseudonymizer`](./plugins/pseudonymizer.md) | Remplace les données personnelles par des pseudonymes avant l'appel au modèle, puis rétablit les valeurs d'origine dans la réponse |
| [`time-restriction`](./plugins/time-restriction.md) | Refuse les requêtes hors des plages horaires hebdomadaires configurées, avec un fuseau horaire |

### Outils et test

| Plugin | Rôle |
| --- | --- |
| [`mcp-bridge`](./plugins/mcp-bridge.md) | Connecte un serveur MCP et expose ses outils au modèle |
| [`dummy-model`](./plugins/dummy-model.md) | Remplace le modèle par une réponse écrite à l'avance |

## Assemblages types

Quatre guides assemblent ces briques pas à pas, chacun autour d'un cas d'usage : [protéger les données personnelles](../../guides/donnees-personnelles.md), [un agent outillé protégé des injections](../../guides/agent-outille.md), [choisir le modèle automatiquement](../../guides/selection-automatique.md) et [lever des événements personnalisés](../../guides/evenements-personnalises.md).

Politique de refus composée. `prompt-guard.risk` entre dans `compare` avec le seuil 0,6, `result` entre dans `block`. Le plugin mesure, le graphe décide, et le seuil se lit sur le canevas au lieu d'être enfoui dans la configuration du plugin. Pour combiner plusieurs signaux, `risk` et `pressure` par exemple, placez un `math` en `max` devant le `compare`. La requête est refusée dès que l'un d'eux dépasse le seuil.

Garde-fou sans blocage. `prompt-guard.suspicious` va dans `select`, avec en `when_true` un `model_ref` vers un modèle virtuel dépourvu d'outils et en `when_false` le modèle habituel. Une requête douteuse reçoit une réponse, mais d'un modèle qui n'a aucun outil pour agir. Un `trace` branché sur `risk` et `top_rule` enregistre ce qui a déclenché la bascule.

Routage par capacité. `request-inspector.has_vision` va dans `select`, avec un `model_ref` vision en `when_true` et le modèle habituel en `when_false`. La sortie alimente `model.model_name`.

Routage horaire avec repli. `context.hour` entre dans `compare` avec le seuil 19 et l'opérateur `gte`, `select` bascule sur le modèle léger le soir, et `model_fallback` garde un second fournisseur en réserve.

![Routage horaire et repli](./screenshots/fallback-context.png)

Changement de modèle à une date. Un `date_range` qui finit le dernier jour du contrat entre dans `select`, avec en `when_true` le modèle actuel et en `when_false` son remplaçant. La bascule se fait seule le lendemain, sans intervention.

Déploiement canari. Le nouveau modèle ne sert d'abord qu'une petite part des requêtes. Il faut un `sample` à 10 % par utilisateur, un `select` entre le nouveau modèle et l'ancien, un `trace` qui enregistre `selected` et le nom retenu, et une `note` qui dit quand augmenter le pourcentage. Après une semaine d'événements, on augmente le pourcentage ou on retire le nœud.

![Déploiement progressif avec sample, select et trace](./screenshots/canary-sample-trace.png)
