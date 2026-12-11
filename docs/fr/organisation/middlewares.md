# Middleware

![Panneau de gestion des middlewares](./screenshots/middlewares/image1.png)

## Qu'est-ce qu'un middleware ?

Un middleware est un traitement transparent appliqué aux requêtes avant qu'elles n'atteignent le modèle LLM. Il permet d'ajouter des contrôles de sécurité, de filtrage ou de transformation sans modifier le code de l'application cliente.

### Cas d'usage courants

- **Contrôle horaire** : limiter l'accès à certaines heures
- **Filtrage de contenu** : vérifier ou modifier les prompts
- **Garde-fous** : ajouter des règles de sécurité
- **Journalisation** : tracer les requêtes

## Accéder aux middlewares

1. Allez dans votre organisation : `/orgs/{slug}/`
2. Cliquez sur **Middlewares** dans le menu admin

> **Note** : Vous devez disposer de la permission `middlewares:write` pour créer ou modifier des middlewares.

## Créer un middleware

1. Cliquez sur **Nouveau middleware** (bouton en haut à droite)
   ![Nouveau middleware](./screenshots/middlewares/image2.png)

2. Remplissez les informations :
   ![Formulaire middleware](./screenshots/middlewares/image3.png)

   ### Champs du formulaire

   | Champ           | Description                                |
   | --------------- | ------------------------------------------ |
   | **Nom**         | Nom du middleware (par exemple « contrôle horaire ») |
   | **Description** | Description optionnelle                    |

3. Cliquez sur **Enregistrer**.

## Configurer le middleware

Après création, vous pouvez configurer le middleware :
![Configuration middleware](./screenshots/middlewares/image4.png)

### Champs de configuration

| Champ                            | Description                                                             |
| -------------------------------- | ----------------------------------------------------------------------- |
| **Activé**                       | Active ou désactive le middleware                                       |
| **Priorité**                     | Ordre d'application (la plus petite valeur s'applique en premier)        |
| **Appliquer à tous les modèles** | Si coché, le middleware s'applique à tous les modèles de l'organisation |
| **Modèles ciblés**               | Si la case précédente n'est pas cochée, sélectionnez les modèles concernés |

### Pipeline

Le pipeline définit le traitement appliqué. Pour le configurer, cliquez sur **Configurer le pipeline** après avoir créé le middleware.

## Gérer les middlewares

### Liste des middlewares

La page principale affiche tous les middlewares avec :

| Information     | Description                                    |
| --------------- | ---------------------------------------------- |
| **Nom**         | Nom du middleware                              |
| **Description** | Description                                    |
| **Statut**      | Activé ou Désactivé                            |
| **Portée**      | « Tous les modèles » ou nombre de modèles ciblés |
| **Priorité**    | Ordre d'exécution                              |
| **Exécutions · 30 j** | Requêtes qui ont traversé le middleware ces 30 derniers jours, avec le nombre de celles que ses propres nœuds ou plugins ont refusées |

### Actions disponibles

| Action        | Description                           |
| ------------- | ------------------------------------- |
| **Pipeline**  | Configurer le pipeline de traitement  |
| **Modifier**  | Modifier les paramètres du middleware |
| **Supprimer** | Supprimer le middleware               |

Supprimer un middleware le retire aussi des équipes auxquelles il était rattaché. Si les paramètres de l'une d'elles sont gérés par le système de pilotage, la suppression est refusée : retirez d'abord le middleware de cette équipe dans le système de pilotage.

## Ordre d'exécution

Xolo applique les middlewares par ordre de priorité croissant, de la plus petite valeur à la plus grande. Plusieurs traitements peuvent ainsi s'enchaîner.

Un middleware rattaché à une ou plusieurs [équipes](./equipes.md) ne s'applique qu'aux requêtes de ces équipes. Les middlewares de l'organisation, ceux qui ne sont rattachés à aucune équipe, s'appliquent toujours en premier. Ils portent les règles de conformité, qui ne doivent pas dépendre de l'équipe choisie par le membre. Les middlewares de l'équipe de la requête suivent, chacun dans son ordre de priorité.

Les modèles nommés dans la configuration des nœuds d'un middleware sont accessibles à toutes les requêtes auxquelles il s'applique, comme pour un modèle virtuel.

**Exemple** :

1. Journalisation (priorité 1)
2. Contrôle horaire (priorité 10)
3. Filtrage de contenu (priorité 20)

Pour la différence entre middleware et modèle virtuel, voir le concept [Fournisseurs, modèles et pipelines](../decouvrir/fournisseurs-modeles-pipeline.md).

## Permissions

| Action                     | Permission requise  |
| -------------------------- | ------------------- |
| Consulter les middlewares  | `middlewares:read`  |
| Créer, modifier, supprimer | `middlewares:write` |
