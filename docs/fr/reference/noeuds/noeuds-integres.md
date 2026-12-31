# Nœuds intégrés

> Retour à la [vue d'ensemble des nœuds](./index.md).

Ils font partie du serveur. Ils n'exigent aucun binaire de plugin et se comportent de la même façon sur toutes les installations.

## generator et sink

`generator` émet la requête entrante, telle que reçue, sur son port `request` (voir [ce que transporte `request`](./index.md#ce-que-transporte-request)). `sink` reçoit la réponse finale sur son port `response`. Tout pipeline commence par l'un et finit par l'autre. On ne peut pas les supprimer.

## model

Appelle un modèle réel ou virtuel. Le nom vient du port `model_name` s'il est connecté, sinon du champ **Modèle appelé**, qui propose la liste des modèles de l'organisation.

Ports : `request` (requis), `model_name` en entrée, `response` en sortie.

Si le nom désigne un modèle virtuel, son pipeline s'exécute à l'intérieur du nœud. Xolo détecte les cycles et refuse un modèle virtuel qui s'appelle lui-même.

La case **Passthrough** remplace le modèle fixe par celui que l'appelant a demandé. Elle sert aux middlewares, qui s'appliquent à des modèles qu'ils ne connaissent pas à l'avance.

Le champ **Modèle appelé** ne peut pas nommer une équipe (`acme/juridique/gpt-4o`). Un modèle virtuel est partagé entre les équipes qui y ont accès, et la requête choisit l'équipe débitée. Toute équipe qui a accès à un modèle virtuel ou à un middleware de l'organisation atteint, à travers lui, les modèles nommés dans sa configuration. Xolo vérifie pendant la requête un nom reçu sur le port `model_name`. Il l'accepte si l'équipe de la requête a accès au modèle, ou s'il fait partie des modèles nommés dans la configuration du pipeline. Dans un modèle virtuel personnel, chaque modèle appelé doit être accessible à l'équipe qu'il débite.

## model_ref

Émet sur `model_name` le nom d'un modèle choisi dans une liste. C'est un nœud `value` qui connaît les noms de modèles.

Préférez-le à `value` chaque fois qu'une chaîne représente un modèle. On ne se trompe pas de nom, et l'aperçu du pipeline montre un modèle plutôt qu'une chaîne quelconque. En contexte personnel, la liste inclut vos modèles personnels sous la forme `~/nom` et les modèles de vos organisations sous la forme `slug/nom`.

![Sélecteur de modèle du nœud model_ref](./screenshots/inspector-big.png)

## model_fallback

Un nœud `model` avec une liste ordonnée de modèles réels. Le premier est appelé. S'il échoue sur une erreur du fournisseur, un dépassement de délai ou un code 429, le deuxième prend le relais, puis le troisième.

Ports : `request` (requis), `model_name` en entrée, `response` en sortie. Un `model_name` connecté passe avant la liste configurée.

Le repli n'a lieu que si l'appel échoue avant que la réponse ne commence. Une fois le flux entamé, changer de modèle mettrait bout à bout deux réponses différentes. L'erreur est donc renvoyée telle quelle.

La consommation est attribuée au modèle qui a répondu, pas au premier de la liste. Les modèles virtuels ne sont pas acceptés comme candidats. Ils portent leur propre pipeline, dont les nœuds de post-traitement ne pourraient pas s'exécuter depuis une chaîne de repli.

Avant d'appeler le premier candidat, Xolo écarte ceux que la passerelle refuserait de toute façon sur le budget ou le plan : budget journalier épuisé, modèle à facturation par abonnement dont le plan est en cooldown après un 429 du fournisseur. Ces contrôles d'admission sont en lecture seule : les fenêtres glissantes d'un plan et la réservation des clés restent vérifiées après le nœud, sur le modèle élu. La chaîne élit donc le premier candidat que ces contrôles laissent passer au lieu du premier de la liste. Quand tous les candidats sont refusés, le nœud renvoie le refus du premier, le même 429 qu'aurait donné un nœud `model` simple.

Si vous n'ajoutez qu'un seul nœud à un pipeline existant, c'est probablement celui-ci. Une passerelle sans repli renvoie l'erreur du fournisseur à l'utilisateur au premier incident.

![Liste ordonnée des modèles du nœud model_fallback](./screenshots/inspector-fb.png)

## value

Émet une valeur fixe. On choisit le type, `string`, `number` ou `boolean`, et la valeur.

Il sert à alimenter un port qu'on veut fixer sans le calculer. Dans le pipeline « auto » fourni en exemple, la sensibilité énergétique est un `value` à 0,6 branché sur le `fuzzy-evaluator`.

## compare

Compare `value` à un seuil et émet `result`, un booléen.

Ports : `value` (number), `threshold` (number) et `text` (string) en entrée, `result` (boolean) en sortie. Configuration : l'opérateur (`gt`, `gte`, `lt`, `lte`, `eq`, `ne`), le seuil, utilisé quand le port `threshold` n'est pas connecté, et la chaîne attendue.

Il faut connecter `value` ou `text`, pas les deux. Avec `text`, la chaîne reçue est comparée à la chaîne attendue, sans tenir compte de la casse ni des espaces autour. Seuls `eq` et `ne` s'appliquent, et la chaîne attendue est obligatoire. Un opérateur d'ordre ou une chaîne vide font échouer la requête plutôt que de produire un booléen constant. Le bandeau de l'éditeur signale ces trois cas avant l'enregistrement. C'est ainsi qu'une catégorie émise par `llm-classifier` ou `text-classifier` devient un booléen pour un `select` ou un `block`, sans script.

![Configuration du nœud compare](./screenshots/inspector-cmp.png)

## select

Émet `when_true` ou `when_false` selon `condition`.

Ports : `condition` (boolean), `when_true` et `when_false` (string), tous trois requis, `value` (string) en sortie. Rien à configurer.

`compare` suivi de `select` remplace l'essentiel des scripts de routage. Par exemple : `complexity` du `complexity-scorer` entre dans `compare` avec le seuil 0,6, `result` entre dans `select`, deux `model_ref` remplissent `when_true` et `when_false`, et `value` va sur le `model_name` du nœud `model`. Quatre nœuds, aucune ligne de Tengo, et le graphe se lit d'un coup d'œil.

![Routage par complexité avec compare et select](./screenshots/routing-compare-select.png)

## math

Combine jusqu'à quatre nombres. Ports `a`, `b`, `c`, `d` en entrée. Aucun n'est requis, mais il faut en connecter au moins un. `result` en sortie.

Opérations : `sum`, `avg`, `min`, `max`, `product`, `weighted`. La moyenne pondérée lit les poids de la configuration, dans l'ordre des ports. Les ports non connectés sont ignorés.

Quand la logique floue est superflue, une moyenne pondérée de `complexity`, `budget_pressure` et `energy_cost` suffit à produire un score de puissance.

## sample

Sélectionne une part du trafic. Sorties : `selected` (boolean) et `bucket` (number entre 0 et 100).

Configuration : le pourcentage sélectionné, la clé de stabilité, et un sel.

La clé de stabilité désigne ce qui reçoit toujours le même tirage. Avec `user`, un même utilisateur tombe toujours du même côté. Avec `token`, le tirage est stable par jeton d'API. Avec `random`, chaque requête est tirée au sort. Changer le sel redistribue les utilisateurs sans changer le pourcentage.

Il sert au déploiement progressif. Branchez `selected` sur un `select` dont `when_true` est le nouveau modèle et `when_false` l'ancien. Commencez à 5 %, regardez les événements et les coûts, puis augmentez le pourcentage.

![Configuration du nœud sample](./screenshots/inspector-sample.png)

## context

Expose ce que la passerelle sait de la requête, sans plugin. Sorties : `user_id`, `org_id`, `token_id`, `display_name`, `team_id`, `team_slug`, `requested_model` (string), `hour` (number, heure décimale, 14,5 pour 14 h 30), `weekday` (string, `monday` à `sunday`), `is_weekend` (boolean).

Configuration : le fuseau horaire IANA, `Europe/Paris` par exemple. UTC par défaut.

`requested_model` n'est renseigné que dans un middleware, où il désigne le modèle demandé par l'appelant, tel qu'il l'a écrit, équipe comprise. `team_id` et `team_slug` désignent l'équipe débitée par la requête. Ils sont vides quand seule l'organisation est débitée. Un pipeline peut ainsi choisir une branche selon l'équipe.

![Ports du nœud context](./screenshots/inspector-ctx.png)

## date_range

Émet vrai pendant une ou plusieurs périodes du calendrier. Aucune entrée. Une sortie : `active` (boolean), vraie si le jour courant tombe dans l'une des périodes.

Configuration : la liste des périodes et le fuseau horaire IANA, UTC par défaut.

| Réglage d'une période | Effet |
| --- | --- |
| **Début** et **Fin** | Premier et dernier jour, tous deux compris. Une borne vide laisse la période ouverte de ce côté |
| **Annuel** | Répète la période chaque année, sans tenir compte de l'année des dates. Il faut alors un début et une fin, à moins d'un an d'écart. Une période réduite au 29 février n'est active que les années bissextiles |

Les périodes sont en jours entiers. Le jour change à minuit dans le fuseau du nœud : sans fuseau, une période qui finit le 31 janvier finit à 1 h du matin le 1er février à Paris. Pour changer à une heure précise, combinez le nœud avec `context.hour`.

Branchez `active` sur un `select` pour changer de modèle, ou sur un `block` pour refuser les requêtes. Par exemple :

- jusqu'à la fin d'un contrat : une fin au dernier jour du contrat, sans début ;
- à partir du retrait d'un modèle : un début au jour du retrait, sans fin ;
- pendant une fermeture annuelle : du 24 décembre 2026 au 2 janvier 2027, **Annuel** coché ;
- les jours fériés : une période d'un jour par date, début et fin identiques. **Annuel** convient à ceux qui tombent à date fixe ; Pâques, l'Ascension et la Pentecôte changent chaque année et se saisissent une par une.

Une période sans aucune borne, une date invalide ou une fin avant le début font échouer la requête avec une erreur 500. L'éditeur le signale sous le canevas avant l'enregistrement.

## trace

Enregistre les valeurs connectées dans un événement Xolo de type `pipeline.trace`. Les ports d'entrée se déclarent dans la configuration, un nom et un type chacun, autant qu'on veut, comme pour `script-processor`. Aucune sortie. Configuration : une sévérité et la liste des ports, plus le libellé commun à tous les nœuds.

Ports : `condition` (boolean, facultatif), puis les ports déclarés. Sans liaison sur `condition`, l'événement s'enregistre à chaque requête. Avec une liaison, il ne s'enregistre que lorsque la valeur est vraie ; un nombre compte comme vrai s'il n'est pas nul. Une condition sans valeur, ou d'un autre type, laisse l'événement s'enregistrer, avec un avertissement dans le journal pour le second cas. Une trace sert à observer, et une observation perdue à cause d'une erreur de câblage passerait inaperçue. La condition n'est pas enregistrée en attribut. Xolo refuse d'enregistrer un graphe dont une trace déclare un port nommé `condition`. Un graphe enregistré avant l'apparition de cette entrée et qui déclare un tel port garde l'ancien comportement : le port est enregistré comme une valeur, l'événement s'enregistre toujours, et le journal du serveur demande de le renommer.

Les valeurs apparaissent dans les attributs de l'événement sous `port.<nom>`. Nommez les ports d'après ce qu'ils reçoivent, `complexity`, `model_name`, `selected`, et l'événement se lit sans consulter le graphe. On les retrouve dans la page Événements et on peut écrire une [alerte eventql](../eventql.md) dessus.

Avec une condition, une trace devient un événement personnalisé. Reliez à `condition` un `compare` sur `budget-pressure.budget_pressure`, et l'événement n'est enregistré que lorsqu'un budget approche de sa fin. Le [guide des événements personnalisés](../../guides/evenements-personnalises.md) construit cet exemple jusqu'à l'alerte.

Posez-en un après le scorer quand un routage vous surprend. C'est le seul moyen de savoir ce que les nœuds ont produit en production sans le deviner.

![Ports déclarés dans la configuration du nœud trace](./screenshots/inspector-trace.png)

## block

Refuse la requête quand `condition` est vrai. L'appelant reçoit un 403 avec le message configuré, aucun modèle n'est appelé, et un événement `request.blocked` est enregistré avec l'identifiant du nœud, son libellé et le message. Quand la condition est fausse, le nœud ne fait rien.

Une condition non connectée, ou qui n'est ni un booléen ni un nombre, ne laisse pas passer la requête. Le pipeline échoue avec une erreur 500 tant que le graphe n'est pas réparé, comme pour `select` et `compare`.

Ports : `condition` (boolean, requis) en entrée, aucune sortie. Configuration : le message renvoyé à l'appelant, plus le libellé commun à tous les nœuds. Sans message, un texte générique est renvoyé.

Les plugins qui refusent le font chacun derrière leur propre seuil. `block` déplace la décision dans le graphe. `prompt-guard` fournit `risk`, `compare` pose le seuil, `block` refuse, et toute la politique de refus est visible sur le canevas. On combine ensuite les signaux comme on veut, un `math` en `max` de `risk` et de `pressure`, un `compare` sur `context.hour`, sans attendre que chaque plugin sache bloquer.

Le nœud s'exécute avant tout nœud modèle quelle que soit sa position sur le canevas, comme les autres nœuds sans port de sortie. Il n'a pas besoin d'être placé sur le chemin de la requête. Sa condition doit en revanche venir de nœuds situés en amont du modèle. Un `block` alimenté, même indirectement, par la sortie `response` d'un nœud `model` ne pourrait jamais s'exécuter. Xolo refuse ce graphe à la première requête plutôt que de servir la réponse sans signaler que la politique de refus est inactive.

## note

Un bloc de texte sur le canevas. Aucun port, aucun effet à l'exécution. Écrivez-y pourquoi le seuil vaut 0,6 et pas 0,5. La personne qui relira le graphe dans six mois en aura besoin, et ce sera peut-être vous.
