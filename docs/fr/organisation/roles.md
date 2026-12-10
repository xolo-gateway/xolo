# Rôles & Permissions

![Panneau de gestion des rôles](./screenshots/roles/image1.png)

## Qu'est-ce qu'un rôle ?

Un rôle est un ensemble de permissions qui définit ce qu'un membre peut faire dans l'organisation. Un membre peut recevoir plusieurs rôles.

Un rôle ne donne accès à aucun modèle précis. Les modèles se règlent sur les [équipes](./equipes.md). Un rôle peut aussi être attribué à un membre sur une seule équipe, depuis la page de l'équipe. Seules ses permissions marquées « équipe » dans l'éditeur s'appliquent alors, et seulement à cette équipe.

### Rôles intégrés

| Rôle       | Description                                                             |
| ---------- | ----------------------------------------------------------------------- |
| **Propriétaire** | Contrôle total de l'organisation (ne peut pas être modifié ni supprimé) |
| **Administrateur** | Gestion complète de l'organisation sauf suppression                     |
| **Membre** | Accès de base à l'organisation                                          |

### Rôles personnalisés

Vous pouvez créer vos propres rôles en combinant les permissions de votre choix.

## Accéder aux rôles

1. Allez dans votre organisation : `/orgs/{slug}/`
2. Cliquez sur **Rôles** dans le menu admin

> **Note** : Vous devez disposer de la permission `roles:write` pour créer ou modifier des rôles.

## Créer un rôle

1. Cliquez sur **Nouveau rôle** (bouton en haut à droite)

2. Remplissez les informations :
   ![Formulaire de création de rôle](./screenshots/roles/image2.png)

### Champs du formulaire

| Champ           | Description                                        |
| --------------- | -------------------------------------------------- |
| **Nom du rôle** | Nom affiché du rôle (par exemple « Lecteur » ou « Développeur ») |
| **Description** | Description optionnelle du rôle                    |

3. Cochez les permissions souhaitées dans les différentes catégories

4. Cliquez sur **Enregistrer**.

## Permissions disponibles

Les permissions sont organisées par catégorie :

### Membres

| Permission            | Description                            |
| --------------------- | -------------------------------------- |
| Consulter les membres | Voir la liste des membres              |
| Gérer les membres     | Inviter, modifier, retirer des membres |

### Rôles & permissions

| Permission          | Description                          |
| ------------------- | ------------------------------------ |
| Consulter les rôles | Voir les rôles existants             |
| Gérer les rôles     | Créer, modifier, supprimer des rôles |

### Équipes

| Permission                       | Description                                                       |
| -------------------------------- | ----------------------------------------------------------------- |
| Consulter les équipes            | Voir les équipes de l'organisation                                |
| Gérer les équipes et leurs accès | Créer, modifier, supprimer des équipes, choisir leurs modèles et middlewares |

### Fournisseurs & modèles

| Permission                            | Description                                        |
| ------------------------------------- | -------------------------------------------------- |
| Consulter les fournisseurs et modèles | Voir les configurations LLM                        |
| Gérer les fournisseurs et modèles     | Créer, modifier, supprimer fournisseurs et modèles |

### Modèles virtuels

| Permission                     | Description                                     |
| ------------------------------ | ----------------------------------------------- |
| Consulter les modèles virtuels | Voir les modèles personnalisés                  |
| Gérer les modèles virtuels     | Créer, modifier, supprimer des modèles virtuels |

### Middlewares

| Permission                | Description                                |
| ------------------------- | ------------------------------------------ |
| Consulter les middlewares | Voir les middlewares configurés            |
| Gérer les middlewares     | Créer, modifier, supprimer des middlewares |

L'interface de configuration d'un plugin, ouverte depuis un nœud de l'éditeur
de pipeline, demande « Gérer les modèles virtuels » ou « Gérer les
middlewares ». Elle ne sait pas quel pipeline elle configure, et elle n'échange
que la configuration du nœud, déjà présente dans le graphe.

Le sélecteur de modèle de l'éditeur de pipeline liste les modèles et les
modèles virtuels de l'organisation. Il demande « Consulter les modèles
virtuels » ou « Consulter les middlewares ».

### Budget

| Permission          | Description              |
| ------------------- | ------------------------ |
| Consulter le budget | Voir les budgets définis |
| Gérer le budget     | Modifier les budgets     |

### Invitations

| Permission                | Description                                |
| ------------------------- | ------------------------------------------ |
| Consulter les invitations | Voir les invitations en attente            |
| Gérer les invitations     | Créer, révoquer, supprimer des invitations |

### Applications

| Permission                 | Description                                 |
| -------------------------- | ------------------------------------------- |
| Consulter les applications | Voir les applications configurées           |
| Gérer les applications     | Créer, modifier, supprimer des applications |

### Paramètres

| Permission               | Description                           |
| ------------------------ | ------------------------------------- |
| Consulter les paramètres | Voir les paramètres de l'organisation |
| Gérer les paramètres     | Modifier les paramètres               |

### Usage

| Permission        | Description                         |
| ----------------- | ----------------------------------- |
| Consulter l'usage | Voir les statistiques d'utilisation |

### Événements & alertes

| Permission                          | Description                                  |
| ----------------------------------- | -------------------------------------------- |
| Consulter les événements globaux    | Voir tous les événements de l'organisation   |
| Gérer les alertes de l'organisation | Créer, modifier, supprimer des alertes d'organisation |
| Créer des alertes personnelles      | Créer des alertes sur ses propres événements |

### Usage des modèles

| Permission                                  | Description                       |
| ------------------------------------------- | --------------------------------- |
| Utiliser tous les modèles de l'organisation | Accès à tous les modèles LLM, sans passer par une équipe |
| Utiliser tous les modèles virtuels          | Accès à tous les modèles virtuels, sans passer par une équipe |

### Permissions applicables à une équipe

Les permissions suivantes portent la marque « équipe » dans l'éditeur. Attribuées par un rôle sur une équipe, elles ne valent que pour cette équipe : `members:read`, `members:write`, `quota:read`, `quota:write`, `usage:read`, `events:read:all`, `invites:read` et `invites:write`. Les autres permissions d'un rôle attribué sur une équipe ne s'appliquent pas.

### Personnel

| Permission                            | Description                       |
| ------------------------------------- | --------------------------------- |
| Créer des modèles virtuels personnels | Créer des modèles virtuels privés |

## Modifier un rôle

1. Cliquez sur l'icône **Modifier** (crayon) sur la ligne du rôle

> **Attention** : Les rôles intégrés (Propriétaire, Administrateur, Membre) ne peuvent pas être supprimés, et ni leur nom ni leur description ne peuvent être modifiés.

## Supprimer un rôle

1. Cliquez sur l'icône **Supprimer** (poubelle) sur la ligne du rôle personnalisé

> **Attention** : La suppression d'un rôle retire immédiatement les permissions associées à tous les membres qui le détenaient.

## Permissions

| Action                     | Permission requise |
| -------------------------- | ------------------ |
| Consulter les rôles        | `roles:read`       |
| Créer, modifier, supprimer | `roles:write`      |

## Règle implicite

Attribuer une permission d'écriture (`*:write`) accorde aussi la permission de lecture correspondante (`*:read`).

Pour le modèle de permissions dans son ensemble (rôles intégrés, équipes), voir le concept [Organisation, rôles et permissions](../decouvrir/organisation-et-permissions.md).
