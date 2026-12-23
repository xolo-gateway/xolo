# Règles d'inscription

## Qu'est-ce qu'une règle d'inscription ?

Une règle d'inscription fait d'une identité un membre de votre organisation dès sa connexion, sans invitation ni action d'un administrateur. Elle associe une condition, sur le domaine de l'email ou sur un claim OIDC, à un rôle.

Une règle s'applique aussi aux jetons OIDC présentés directement à l'API : une application de discussion qui transmet le jeton de chaque personne n'a rien d'autre à faire.

## Accéder aux règles

1. Allez dans votre organisation : `/orgs/{slug}/`
2. Cliquez sur **Règles d'inscription** dans le menu admin

> **Note** : Vous devez disposer de la permission `invites:read` pour consulter les règles, et `invites:write` pour les gérer, sur l'organisation entière.

## Créer une règle

| Champ | Description |
|-------|-------------|
| **Nom** | Pour vous repérer dans la liste |
| **Condition** | Domaine de l'email ou claim OIDC |
| **Nom du claim** | Pour une condition sur un claim, par exemple `groups` |
| **Domaine ou valeur** | `example.org`, ou la valeur attendue du claim |
| **Rôle** | Rôle donné au nouveau membre : tout rôle de l'organisation, sauf Propriétaire |
| **Activée** | Une règle désactivée ne s'applique plus |

## Approbation par un administrateur de la plateforme

Une règle créée par un administrateur d'organisation reste **en attente d'approbation** et ne s'applique pas. Un administrateur de la plateforme vérifie que le domaine ou le claim appartient bien à l'organisation, puis l'approuve depuis **Approbation des inscriptions** dans la console de la plateforme (`/admin/enrollment-rules`) ou depuis la page des règles de l'organisation.

Modifier la condition d'une règle approuvée (type, nom du claim, domaine ou valeur) ou son rôle la remet en attente : l'approbation couvre les personnes que la règle inscrit et le rôle qu'elle donne. Changer son nom ou l'activer ne demande pas de nouvelle approbation. Une règle créée ou modifiée par un administrateur de la plateforme est approuvée d'emblée, de même qu'une règle écrite par l'API de provisioning, sauf si celle-ci envoie `"approved": false`.

Sans cette approbation, un administrateur d'organisation pourrait faire entrer dans son organisation les comptes d'une autre entreprise ou de tout le fournisseur d'identité, et exposer leurs données sans base légale.

### Domaine de l'email

La règle ne s'applique qu'à un email que le fournisseur d'identité affirme vérifié (`email_verified`). Le domaine est comparé tel quel : `example.org` ne couvre pas `sub.example.org`.

Les domaines des messageries ouvertes à tous (`gmail.com`, `outlook.com`, `proton.me`, `orange.fr`…) sont refusés : leurs comptes n'ont rien en commun avec l'organisation.

### Claim OIDC

La valeur doit être égale à celle du claim, ou à l'une de ses valeurs pour une liste comme `groups`. Un booléen se compare à `true` ou `false`.

Les claims ne sont lus que pour un fournisseur qui prouve son émetteur : sur GitHub, le titulaire du compte écrit lui-même son profil. Les règles n'en tiennent compte que pour les fournisseurs OIDC et Gitea avec document de découverte, et Google. À une connexion interactive, seules les valeurs que des règles comparent sont conservées dans le cookie de session : rien d'autre de ce que le fournisseur affirme n'est stocké. Celles qui n'y tiennent pas (1 Kio en tout, 32 valeurs par claim) sont ignorées, et un avertissement dans les journaux du serveur les nomme. **Une règle sur un claim ne s'applique donc à une session web ouverte qu'à sa prochaine connexion** : une règle créée, ou une valeur comparée modifiée, après la connexion de la personne ne trouve rien dans sa session d'ici là. Les règles sur un domaine ne sont pas concernées, ni les jetons d'identité présentés à l'API, dont les claims sont lus à chaque requête. Le cookie n'est chiffré que si `XOLO_HTTP_SESSION_KEYS` comporte une clé de chiffrement : voir la [configuration](../exploitation/configuration.md). Un jeton d'identité présenté à l'API n'est pas conservé et garde des claims plus grands (16 Kio, 256 valeurs par claim) ; au-delà, un claim que des règles comparent est réduit aux valeurs qu'elles comparent, et un avertissement nomme celui qui ne tient toujours pas.

Pour inscrire tous les comptes d'un fournisseur d'identité, utilisez le claim `iss` avec l'URL de son émetteur. Xolo compare l'émetteur que le fournisseur a prouvé, même quand le profil renvoyé omet ce claim, comme celui de Google : une telle règle s'applique aussi à une session web ouverte.

## Ce que fait une règle

Quand une identité correspond à une règle activée :

- elle devient membre de l'organisation, avec le rôle de la règle ;
- le compte que sa connexion crée est activé, même avec `XOLO_HTTP_AUTHN_ACTIVE_BY_DEFAULT=false` ; un compte inactif qui existait déjà le reste, car un administrateur a pu le désactiver ;
- l'événement `member.enrolled` est enregistré dans l'explorateur d'événements.

## Information du membre

Une personne inscrite par une règle n'a rien accepté : elle en est informée. À sa connexion suivante à l'interface web, la première page qu'elle ouvre l'envoie sur **Mes inscriptions** (`/profile/enrollments`), qui nomme l'organisation et la règle, et rappelle que les administrateurs de l'organisation voient son nom, son email et son utilisation. Elle y confirme en avoir pris connaissance, et peut à tout moment **quitter** une organisation où une règle l'a inscrite. Ses règles ne l'y réinscrivent pas ; un administrateur peut toujours l'inviter. Un membre devenu propriétaire de l'organisation doit d'abord transmettre ce rôle.

## Une règle agit une fois par compte

**Ce qu'un administrateur modifie ensuite prévaut sur la règle.** Un membre retiré de l'organisation n'y revient pas à sa connexion suivante, même par une autre règle de l'organisation, et un compte désactivé le reste.

Un membre existant garde son rôle et son statut, y compris suspendu : la règle ne le modifie pas et ne le réactive pas.

Une règle créée après coup s'applique aux comptes existants à leur prochaine connexion. Modifier une règle ne la rejoue pas pour les comptes déjà traités. Supprimer une règle conserve les membres qu'elle a inscrits, et l'organisation s'en souvient : une règle recréée ne fait pas revenir ceux qu'un administrateur a retirés.

## Limites

- Une règle modifiée peut mettre jusqu'à 30 secondes à s'appliquer sur les autres répliques.
- Un rôle personnalisé ne peut pas être supprimé tant qu'une règle l'attribue : modifiez ou supprimez d'abord la règle.
- Quand les membres ou les adhésions appartiennent au système de pilotage (`XOLO_OWNERSHIP`), les règles ne s'appliquent pas et leurs pages sont masquées.
- Avec plusieurs tenants, une règle ne concerne que le tenant de son organisation.
- Une règle qui échoue lors de la connexion qui crée un compte est retentée aux requêtes suivantes. Elle n'active plus ce compte passé une heure : un administrateur doit alors l'activer.

## Données conservées

Pour chaque compte sur lequel une règle a agi, la table `enrollment_applications` conserve l'identifiant de la règle, de l'organisation et du compte, l'adhésion créée, la date d'inscription et celle à laquelle la personne en a été informée. Elle ne contient ni email ni claim. Elle est conservée tant que le compte et l'organisation existent, même après le départ du membre ou la suppression de la règle : c'est ce qui empêche une règle de réinscrire un membre retiré. Elle est supprimée avec le compte ou l'organisation. `enrollment_pending_activations` ne retient que l'identifiant d'un compte qu'une règle doit encore activer : il disparaît une fois le compte activé, ou au plus tard dix minutes après l'heure pendant laquelle une règle peut encore l'activer, quand un nettoyage supprime les lignes plus anciennes.

Les règles se gèrent aussi par l'[API de provisioning](../exploitation/provisioning.md#ressources-metier).
