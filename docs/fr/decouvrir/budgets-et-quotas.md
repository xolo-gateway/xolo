# Budgets et quotas

Les budgets limitent les dépenses d'une organisation, d'une équipe ou d'un membre. Une fois un plafond atteint, les nouvelles requêtes API sont bloquées.

> Les budgets s'appliquent uniquement aux fournisseurs en mode **Pay-as-you-go**. Les fournisseurs en mode abonnement disposent de leurs propres limites de plan.

## Hiérarchie des budgets

Les budgets fonctionnent à plusieurs niveaux :

| Niveau | Description |
| --- | --- |
| Organisation | Budget global de l'organisation |
| Membre | Budget personnel d'un membre dans l'organisation, toutes requêtes confondues |
| Membre hors équipe | Budget d'un membre pour les requêtes qu'il n'adresse à aucune équipe |
| Équipe | Enveloppe d'une [équipe](../organisation/equipes.md), tous ses membres confondus |
| Membre dans une équipe | Budget d'un membre pour les requêtes qu'il adresse à une équipe |

Une requête attribuée à une équipe est vérifiée contre chaque niveau de son chemin : le budget de l'organisation, celui du membre, celui de l'équipe et celui du membre dans l'équipe. Elle est refusée dès que l'un d'eux est atteint. Une requête attribuée à l'organisation seule ne lit pas les niveaux d'équipe. Elle est vérifiée contre le budget hors équipe du membre et, quand l'organisation réserve les enveloppes de ses équipes, contre ce qu'elles laissent de son budget (voir [Réservation des enveloppes d'équipe](#reservation-des-enveloppes-dequipe)).

Les budgets d'un membre valent pour une seule organisation. Un membre de plusieurs organisations a un budget distinct dans chacune.

Chaque niveau peut définir un budget **journalier**, **mensuel** et/ou **annuel**. Un champ laissé vide signifie « illimité ».

## Calcul du budget effectif

Pour chaque période, Xolo prend le **minimum** des budgets définis :

- Si l'organisation a un budget mensuel de 100 € et un membre de 50 €, le membre est limité à 50 €/mois.
- Si le membre n'a pas de budget personnel, il utilise le budget de l'organisation.

## Partage équitable du budget

L'option **Partager le budget équitablement**, dans les [Paramètres](../organisation/parametres.md) de l'organisation, divise le budget de l'organisation entre tous ses membres.

**Exemple** : avec 500 €/mois et 5 membres, chaque membre dispose de 100 €/mois.

Cette règle ne s'applique qu'aux membres sans quota individuel défini :

1. si un membre a un quota personnel, Xolo utilise ce quota ;
2. sinon, Xolo utilise le quota partagé (budget de l'organisation ÷ nombre de membres).

> Xolo recalcule le partage à chaque modification du nombre de membres.

Quand l'organisation réserve les enveloppes de ses équipes, Xolo partage le reliquat, et non le budget entier. La part de chaque membre limite alors ses seules dépenses hors équipe, et elle ne s'applique qu'aux membres sans budget hors équipe défini. Avec 1 000 €/mois, deux équipes à 400 € et 4 membres, chaque membre peut dépenser 50 €/mois hors équipe.

Une équipe a la même option, sur sa page. Son enveloppe est alors divisée entre ses membres sans budget propre dans l'équipe.

La division est entière et arrondie à l'inférieur, au millionième de l'unité monétaire près. Partagé entre 3 membres, un budget de 1 € donne 0,333333 € à chacun. Le reste ne peut pas être dépensé.

Une équipe qui partage son enveloppe mais n'a plus de membres n'a rien à diviser. Une requête qui lui est encore attribuée, par une application rattachée par exemple, est bornée par l'enveloppe entière.

## Répartition entre niveaux

Le budget d'une organisation contraint ceux de ses équipes, et le budget d'une équipe ceux de ses membres, selon la règle de **répartition** choisie sur le niveau parent. La règle s'applique à l'enregistrement d'un budget, d'un enfant comme du parent :

| Règle | Effet |
| --- | --- |
| **Libre** | Aucune contrainte. Seules les limites vérifiées à chaque requête s'appliquent. Règle par défaut d'une équipe. |
| **Plafonnée** | Chaque budget enfant est au plus égal à celui du parent, période par période. Leur somme peut le dépasser. |
| **Partagée** | La somme des budgets enfants ne dépasse pas le budget du parent, période par période. L'enveloppe est répartie entre les enfants. Règle proposée pour un nouveau budget d'organisation. |

Xolo refuse donc de baisser le budget d'un parent si les budgets enfants déjà enregistrés n'y tiennent plus. Il faut d'abord baisser ces derniers.

Un enfant sans budget propre sur une période n'est pas contraint. Il reste borné par le parent à chaque requête.

### Réservation des enveloppes d'équipe

Les requêtes sans équipe sont courantes : le rôle intégré **Membre** donne accès aux modèles de l'organisation, et les applications non rattachées à une équipe sont imputées à l'organisation seule. Sans réservation, ces dépenses consomment le budget que l'organisation a promis à ses équipes.

Quand le budget de l'organisation est en répartition **partagée**, les enveloppes de ses équipes lui sont réservées :

- à l'enregistrement, les enveloppes des équipes, les budgets hors équipe des membres et les budgets des applications rattachées à aucune équipe totalisent au plus le budget de l'organisation. Un budget personnel de membre, qui couvre aussi ses dépenses dans les équipes, ne prend pas de part : il est seulement plafonné par le budget de l'organisation ;
- à chaque requête sans équipe, Xolo compare les dépenses hors équipe de l'organisation au reliquat, c'est-à-dire au budget de l'organisation moins les enveloppes de ses équipes. Une fois le reliquat atteint, les requêtes sans équipe reçoivent un `429`, et les équipes continuent de dépenser leur enveloppe. Un membre sans budget hors équipe, dans une organisation qui ne partage pas son budget, n'a pas d'autre limite hors équipe que ce reliquat, commun à tous.

**Exemple** : une organisation à 1 000 €/mois, deux équipes à 400 €. Le reliquat est de 200 €. Une fois 200 € dépensés hors équipe, les membres doivent passer par une équipe, et chaque équipe peut encore dépenser ses 400 €.

Rattacher une application à une équipe, ou l'en détacher, déplace son budget d'un côté à l'autre de la somme. Xolo vérifie donc aussi ce changement.

Une configuration enregistrée avant cette règle peut la dépasser. La page Budget de l'organisation le signale, et Xolo refuse seulement les enregistrements qui aggravent le dépassement.

La garantie porte sur une enveloppe, pas sur une réservation stricte. Xolo compare les dépenses déjà enregistrées : la requête qui franchit une limite passe, comme les requêtes concurrentes tant que le compteur reste sous la limite, et le cache des totaux admet jusqu'à `XOLO_STORAGE_DATABASE_CACHE_QUOTA_TTL` de retard entre répliques.

## Consulter son propre budget

Un utilisateur lit son propre budget dans une organisation avec `GET /api/v1/quota?organization=<orgID>`. Cette route accepte les mêmes authentifications que le proxy : jeton d'utilisateur, ID token OIDC ou session. Une application peut ainsi afficher à ses utilisateurs leur consommation en relayant leur ID token.

La réponse porte sur le niveau de l'utilisateur, c'est-à-dire le budget comparé à son propre compteur :

- son quota personnel s'il en a un (`"source": "personal"`) ;
- sinon sa part du budget de l'organisation, si celle-ci le partage équitablement sans réserver les enveloppes de ses équipes (`"shared"`) ;
- sinon aucun budget (`"none"`).

Le champ `out_of_team` décrit de la même façon son budget hors équipe, comparé à ses seules dépenses hors équipe : son budget hors équipe s'il en a un (`"personal"`), sinon sa part du reliquat si l'organisation réserve les enveloppes de ses équipes et partage son budget (`"shared"`), sinon aucun (`"none"`).

Le champ `teams` liste les équipes dont il est membre actif dans l'organisation. Pour un jeton rattaché à une équipe, seule cette équipe apparaît. Chaque entrée donne deux budgets, comparés chacun à son propre compteur :

- `team` : le budget de l'équipe, comparé aux dépenses de toute l'équipe ;
- `member` : son budget dans l'équipe, comparé à ses seules dépenses dans l'équipe. C'est son budget de membre s'il en a un (`"member_source": "personal"`), sinon sa part du budget de l'équipe si celle-ci le partage équitablement (`"shared"`), sinon aucun (`"none"`).

Le champ `subscriptions` donne, pour chaque fournisseur facturé par abonnement, sa part de chaque contrainte du forfait. Ce sont les valeurs qu'applique la passerelle, les mêmes que les jauges du [tableau de bord](../utilisation/tableau-de-bord.md) :

- pour une fenêtre glissante ou fixe (`"kind": "rolling_window"`) : sa durée (`window_seconds`), sa consommation et sa part en tokens (`tokens`) et en valeur (`value`, en millionièmes de la devise du fournisseur), ce qu'il lui reste, la règle qui a produit sa part (`mode`), le nombre d'utilisateurs actifs et de membres sur lequel elle est calculée (`allocation`), et quand elle se libère : `resets_at` pour une fenêtre fixe, `frees_up_from` pour une fenêtre glissante ;
- pour une limite de concurrence (`"kind": "concurrency"`) : ses requêtes en cours et sa part des requêtes simultanées ;
- `exhausted` quand le fournisseur a refusé le forfait pour le moment.

Quand les utilisateurs actifs n'ont pas pu être comptés, `allocation.degraded` vaut `true` : la passerelle partage alors entre tous les membres, ce qui donne la part la plus étroite, et c'est celle-ci qui est renvoyée. Ces chiffres sont réutilisés pendant au plus 15 secondes, car les calculer lit la consommation de chaque contrainte. Si une de ces lectures échoue ou dure plus de 10 secondes, `subscriptions_complete` vaut `false` : `subscriptions` ne contient alors que ce qui a pu être lu, parfois rien, ce qui ne veut pas dire que l'organisation n'a pas d'abonnement.

Le budget de l'organisation a son propre compteur et n'est pas renvoyé : il peut donc bloquer une requête avant ceux de l'utilisateur.

Quand le budget de l'organisation est inférieur à celui de l'utilisateur, les requêtes s'arrêtent au montant de l'organisation. `remaining` n'est alors qu'une borne supérieure. Le refus peut être signalé au niveau de l'utilisateur (`User daily budget exceeded`, par exemple), car son compteur est comparé au plus petit des deux.

```json
{
  "organization_id": "00000000-0000-0000-0000-000000000102",
  "source": "personal",
  "currency": "EUR",
  "periods": {
    "daily":   {"budget": 1000000, "spent": 120000, "remaining": 880000, "resets_at": "2026-10-14T00:00:00+02:00"},
    "monthly": {"budget": null, "spent": 2400000, "remaining": null, "resets_at": "2026-11-01T00:00:00+01:00"},
    "yearly":  {"budget": null, "spent": 9800000, "remaining": null, "resets_at": "2027-01-01T00:00:00+01:00"}
  },
  "out_of_team": {
    "source": "none",
    "periods": {
      "daily":   {"budget": null, "spent": 40000, "remaining": null, "resets_at": "2026-10-14T00:00:00+02:00"},
      "monthly": {"budget": null, "spent": 900000, "remaining": null, "resets_at": "2026-11-01T00:00:00+01:00"},
      "yearly":  {"budget": null, "spent": 3100000, "remaining": null, "resets_at": "2027-01-01T00:00:00+01:00"}
    }
  }
}
```

Les montants sont en millionièmes de l'unité monétaire. `budget` et `remaining` valent `null` quand la période est illimitée, et `remaining` ne descend pas sous zéro. `spent` compte les dépenses de l'utilisateur dans l'organisation depuis le début de la période, hors usage couvert par un abonnement. Les périodes suivent le fuseau horaire du serveur.

L'organisation est choisie dans cet ordre :

1. celle du jeton, pour un jeton rattaché à une organisation ;
2. sinon le paramètre `organization` ;
3. sinon la plus ancienne organisation encore active dont il est membre. Une personne membre de plusieurs organisations nomme celle qu'elle veut dans le paramètre `organization` : la passerelle facture une requête sans jeton d'organisation à l'organisation que nomme son modèle.

Un utilisateur membre d'aucune organisation reçoit `400`. Si ses organisations n'ont pas pu être lues, la passerelle ne facture aucune organisation, et l'appel sans paramètre reçoit aussi `400` : il faut alors passer `organization`. Une organisation dont il n'est pas membre actif, ou différente de celle du jeton, donne `404`. Un jeton d'application reçoit `403`, car son budget est celui de l'application. Aucune permission n'est requise, car chacun ne lit que son propre budget.

`GET /api/v1/me/usage` renvoie la même réponse pour chacune de ses organisations actives, dans un tableau `organizations`. Un jeton rattaché à une organisation n'y voit que celle-ci, et rien si l'utilisateur n'en est plus membre. Un jeton d'application reçoit `403`.

Comme `GET /api/v1/models`, ces deux routes échappent à la limite de débit par adresse IP. Les applications les appellent souvent depuis une seule adresse pour tous leurs utilisateurs. Leur description complète est dans la [description OpenAPI de l'API](../reference/api.md).

## Permissions associées

| Action | Permission requise |
| --- | --- |
| Consulter les budgets | `quota:read` |
| Modifier les budgets | `quota:write` |

Voir la page [Budget](../organisation/budget.md) pour la marche à suivre.
