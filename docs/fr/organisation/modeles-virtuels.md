# Modèle virtuel

## Qu'est-ce qu'un modèle virtuel ?

Un modèle virtuel est un modèle personnalisé qui applique des traitements automatiques aux requêtes. Il peut par exemple anonymiser les prompts ou ajouter un prompt système.

Une fois créé, il fonctionne comme un modèle classique. L'utilisateur ne voit pas les traitements que les plugins appliquent.

![accueil](./screenshots/modeles-virtuels/image1.png)

## Création d'un modèle virtuel

Pour créer un modèle virtuel :

1. Cliquez sur `Nouveau modèle virtuel`
   ![création](./screenshots/modeles-virtuels/image2.png)
2. Renseignez les informations demandées
3. Cliquez sur `Enregistrer`
   ![création](./screenshots/modeles-virtuels/image3.png)
4. Votre modèle est créé et prêt à être configuré
   ![modele](./screenshots/modeles-virtuels/image4.png)

## Publication sur l'API

Le commutateur **Publié sur l'API** du formulaire d'un modèle virtuel décide s'il est appelable directement. Il est activé par défaut. Un modèle virtuel hors API n'apparaît pas dans `GET /api/v1/models` et répond `404` `model_not_found` quand on l'appelle par son nom. Les autres modèles virtuels et les middlewares de l'organisation peuvent toujours l'utiliser : c'est le cas d'une brique commune, ou d'un modèle en cours de test. La liste signale un modèle virtuel hors API par le badge **Hors API**, et l'export puis l'import le conservent.

## Indicateurs d'un modèle virtuel

Sous l'aperçu du pipeline, chaque modèle virtuel affiche ce que son pipeline a
fait ces 30 derniers jours :

- **Appels 30 j** : les requêtes qui l'ont exécuté, qu'elles l'aient appelé
  directement ou l'aient atteint par un autre graphe (un modèle virtuel qui y
  délègue, un middleware qui l'enveloppe) ;
- **Latence ajoutée p50** : la médiane du temps que les nœuds du pipeline ont
  ajouté à chaque requête, hors appels aux modèles et hors pipelines vers
  lesquels il délègue ;
- **Refus 30 j** : les requêtes que ses propres nœuds `block` ou plugins ont
  refusées.

Les modèles personnels affichent les mêmes indicateurs sur la page **Mes
modèles**, visibles de leur seul auteur : ils comptent ses requêtes dans toutes
ses organisations.

## Présentation de l'éditeur de pipeline

![pipeline_editor](./screenshots/modeles-virtuels/image5.png)

Cet éditeur configure les traitements appliqués aux requêtes et aux réponses du modèle.

La palette de gauche liste d'abord les nœuds intégrés, puis les plugins chargés sur cette installation. Le panneau de droite configure le nœud sélectionné. Chaque nœud, ses ports et sa configuration sont décrits dans [Nœuds de pipeline](../reference/noeuds/index.md). Le fonctionnement général du pipeline est expliqué dans [Fournisseurs, modèles et pipelines](../decouvrir/fournisseurs-modeles-pipeline.md).

## Exemple : configuration du plugin `system-prompt`

Voici comment configurer le plugin `system-prompt` pour ajouter un prompt système personnalisé :

1. Dans la palette de gauche, cliquez sur le plugin `system-prompt` pour l'ajouter au graphe
   ![system-prompt](./screenshots/modeles-virtuels/system-prompt-plugin.png)
2. Reliez les ports des nœuds en faisant glisser un port de sortie vers un port d'entrée
   ![nodes](./screenshots/modeles-virtuels/image7.png)
3. Sélectionnez le nœud du plugin, dont le panneau de configuration s'ouvre à droite de l'éditeur
   ![Configuration du plugin](./screenshots/modeles-virtuels/system-prompt-config.png)
4. Saisissez votre prompt système. La case **Ajouter au prompt système existant** détermine si le
   prompt complète celui de la requête ou le remplace entièrement
   ![system-prompt](./screenshots/modeles-virtuels/promptsystemedit.png)
5. Cliquez sur `Sauvegarder` pour valider la configuration du nœud
6. Ajoutez un nœud `model` depuis la palette, reliez-le, puis sélectionnez-le et renseignez le
   **Modèle appelé** dans son panneau de configuration
   ![Modèle LLM](./screenshots/modeles-virtuels/image10.png)
7. Pour rendre ce nom dynamique, ajoutez un nœud `model_ref` depuis la palette. Un nœud `value` de
   type `string` fonctionne aussi, mais il faut alors taper le nom sans se tromper
   ![Valeur](./screenshots/modeles-virtuels/image11.png)
8. Choisissez le modèle sous-jacent dans la liste, puis reliez la sortie `model_name` du nœud au
   port `model_name` du nœud `model`
   ![modele](./screenshots/modeles-virtuels/image12.png)
9. Le bandeau bas indique **Graphe valide** lorsque tous les ports requis sont connectés. Cliquez
   sur `Enregistrer` pour publier le pipeline
   ![modele](./screenshots/modeles-virtuels/image13.png)

### Résultat

Dans cet exemple, `acme/assistant-espagnol` s'appuie sur le modèle `acme/gpt-4o-mini` et répond uniquement en espagnol, grâce au plugin `system-prompt` configuré.

Le modèle virtuel est exposé aux utilisateurs sous la forme `nom-de-l'organisation/nom_du_modele`, soit `acme/assistant-espagnol` dans cet exemple.

Pour l'utilisateur final, ce modèle fonctionne comme n'importe quel autre modèle. Il ne voit pas les traitements du pipeline.

## Tester un pipeline

Le bouton `Tester` de l'éditeur ouvre une conversation avec le modèle virtuel. Les réponses s'affichent au fil de l'eau, avec les tokens consommés, et peuvent être interrompues. Le menu `Modèle` permet de comparer avec les autres modèles de l'organisation que vous pouvez appeler.

- Le test passe par la version enregistrée : un avertissement signale les modifications qui ne le sont pas.
- Les messages sont des requêtes ordinaires, faites en votre nom : ils suivent les budgets, apparaissent dans l'usage et sont facturés.
- Pour un middleware, choisissez l'un des modèles auxquels il s'applique, les seuls proposés. Rattaché à des équipes, il ne s'exécute que si la requête est imputée à l'une d'elles.
- La conversation reste dans la page et disparaît avec elle.

## Concevoir un pipeline avec l'assistant

Le bouton `Assistant` de l'éditeur ouvre une conversation où vous décrivez le pipeline voulu, ou ce qu'il faut changer dans celui-ci. L'assistant construit le graphe, le vérifie, corrige ses erreurs, puis l'affiche sur le canevas avec un résumé de ce qui change.

- **Rien n'est enregistré sans vous.** Relisez le graphe, puis cliquez sur `Enregistrer`. `Annuler` rétablit celui d'avant, sans les modifications faites depuis.
- **Il peut écrire des scripts** `script-processor` quand aucun autre nœud ne convient. Le code est affiché dans la proposition, avec les essais qu'il a passés. Lisez-le avant d'enregistrer : il s'exécutera sur chaque requête qui traverse le nœud.
- **Il travaille dans votre navigateur, en votre nom.** Ses commandes s'exécutent dans un bac à sable sans accès au réseau. Il ne voit ni les secrets des nœuds, ni un modèle ou un plugin que l'éditeur ne vous montre pas. Le graphe, scripts compris, est envoyé au modèle choisi.
- **Ses requêtes sont facturées** à l'organisation comme les vôtres. Une demande en fait plusieurs, trente au plus.
- Choisissez dans le panneau un modèle qui accepte les outils. Votre choix est gardé par le navigateur.
- **Décrivez le besoin, pas les nœuds.** « Refuse les questions sans rapport avec le portail » suffit : l'assistant connaît ce que mesure chaque sortie, nœuds de plugin compris, et regarde d'abord celles que votre graphe n'utilise pas encore. Quand aucun nœud ne répond au besoin, il doit vous le dire.
- Avant de proposer, il calcule quel modèle répond selon la valeur de chaque condition du graphe, ce qui révèle une condition inversée. Un script ou une décision de plugin ne sont connus qu'à l'exécution. Relisez donc le résultat, surtout avec un petit modèle.
- Le bouton `Réorganiser` dispose les nœuds en colonnes selon leurs liaisons ; `Annuler la disposition` rétablit les places d'avant des nœuds encore présents, sans retirer les nœuds ajoutés depuis. L'assistant peut aussi réorganiser le graphe qu'il propose.
- L'assistant n'exécute pas le pipeline lui-même : enregistrez-le, puis essayez-le avec `Tester`.

Sa première ouverture télécharge environ 6 Mo. Le bouton n'apparaît pas sur un serveur construit sans ces fichiers.

## Nœuds de plugin et secrets

Les secrets d'un nœud de plugin, comme une clé d'API ou un jeton, sont enregistrés pour l'organisation, le plugin et l'identifiant du nœud. Les modèles virtuels et les middlewares d'une organisation ne peuvent donc pas contenir deux nœuds du même plugin portant le même identifiant : ils partageraient les mêmes secrets, et retirer le nœud de l'un les effacerait pour l'autre. Les modèles virtuels personnels d'un membre suivent la même règle entre eux.

- **Importer un bundle** depuis la page Modèles virtuels donne un nouvel identifiant à chaque nœud de plugin déjà utilisé par un autre pipeline de l'organisation. C'est le cas quand on importe deux fois le même bundle, ou qu'on importe un bundle exporté de la même organisation.
- **Importer** dans l'éditeur donne un nouvel identifiant à chaque nœud de plugin que le pipeline en cours d'édition ne contient pas déjà. Un nœud du pipeline lui-même garde son identifiant et ses secrets.
- Un bundle ne contient aucun secret : après un import, saisissez de nouveau les secrets des nœuds de plugin.
- L'enregistrement d'un pipeline auquel on ajoute un nœud de plugin déjà utilisé ailleurs est refusé, avec le nom de ce nœud et celui du pipeline qui l'utilise. Supprimez le nœud et ajoutez-le de nouveau depuis la palette pour lui donner un identifiant propre.
- Deux pipelines qui partageaient déjà un nœud avant cette règle restent enregistrables, depuis l'interface comme par l'API de provisionnement. Attention : retirer ce nœud de l'un efface ses secrets pour les deux. Pour les séparer, ajoutez un nouveau nœud du même plugin à l'un des deux, saisissez ses secrets, puis retirez l'ancien nœud de ce pipeline et saisissez de nouveau les secrets de l'autre. Les pages « Modèles virtuels » et « Middlewares » de l'organisation, et la page des modèles virtuels personnels pour ceux d'un membre, signalent ces nœuds partagés par une alerte qui nomme le plugin, l'identifiant du nœud et les pipelines qui le contiennent.

## Supprimer un modèle virtuel

Supprimer un modèle virtuel retire aussi l'accès des équipes à ce modèle, et le retire des cibles des middlewares qui le visaient. Si l'une de ces équipes ou l'un de ces middlewares est géré par le système de pilotage, la suppression est refusée : retirez d'abord le modèle de cette équipe ou de ce middleware dans le système de pilotage.

## Voir une requête sur le graphe

Depuis le panneau de détails d'une requête du tableau de bord de l'organisation, la section
**Pipelines** ouvre le graphe du modèle virtuel en lecture seule, la requête superposée : durée de
chaque nœud, branche retenue par un `select`, échantillonnage d'un `sample`, `block` déclenché,
nœuds non atteints. Voir [Tableau de bord](../utilisation/tableau-de-bord.md#voir-une-requete-sur-le-graphe).
