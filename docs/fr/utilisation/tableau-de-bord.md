# Tableau de bord

![Tableau de bord](./screenshots/tableau-de-bord/image.png)

## Qu'est-ce que le tableau de bord ?

Le tableau de bord (Dashboard) récapitule votre activité et vos dépenses dans Xolo.

## Accéder au tableau de bord

1. Connectez-vous à Xolo.
2. Xolo vous redirige vers le tableau de bord.

URL : `/usage`

## Sélecteur de période

Choisissez la période d'affichage :

- **1j** : dernières 24 heures
- **7j** : 7 derniers jours
- **30j** : 30 derniers jours
- **90j** : 90 derniers jours
- **180j** : 180 derniers jours
- **365j** : année complète

### Exporter les données

Cliquez sur **Exporter CSV** pour télécharger les données au format CSV. Si votre instance limite la [conservation de l'usage](../exploitation/configuration.md#conservation-de-lusage), l'export et la liste des requêtes s'arrêtent à cette durée, alors que les totaux et les graphiques couvrent toute la période.

Les dates de l'export sont au format RFC 3339, décalage horaire compris (`2026-12-21T10:38:20+01:00`). À l'écran, les heures sont affichées dans le fuseau horaire de votre navigateur ; survolez-en une pour lire son décalage par rapport à UTC.

## Cartes de résumé

Le tableau de bord affiche des cartes récapitulatives :

| Métrique | Description |
|----------|-------------|
| **Requêtes** | Nombre total d'appels API effectués |
| **Tokens** | Total de tokens utilisés (dont cache) |
| **Coût total** | Dépense totale dans la devise de l'organisation |
| **Énergie** | Consommation estimée en watt-heures (Wh) |
| **CO2** | Émissions de CO2 avec équivalent en km parcourus |

## Graphiques

### Coût par jour

Histogramme affichant l'évolution des coûts journaliers sur la période sélectionnée.

### Coût par modèle

Répartition des coûts sous forme de camembert, par modèle utilisé.

### Coût par fournisseur

Histogramme montrant la répartition des coûts par fournisseur LLM.

## Estimation énergétique et CO2

Xolo calcule les métriques **Énergie** et **CO2** à partir du modèle utilisé, du nombre de tokens et du niveau d'infrastructure du fournisseur. Il convertit aussi les émissions en kilomètres parcourus en voiture pour faciliter la lecture.

Pour la méthodologie complète (formules, plages d'incertitude, sources), voir la page [Estimation énergétique et carbone](../decouvrir/estimation-energetique.md).

## Tableau des requêtes

Le bas du tableau de bord affiche une liste paginée des requêtes avec :

| Colonne | Description |
|---------|-------------|
| **Date** | Horodatage de la requête |
| **Modèle** | Modèle LLM utilisé |
| **Tokens** | Nombre de tokens consommés |
| **Coût** | Coût de la requête |
| **Latence** | Délai avant le premier token d'une réponse streamée, durée de l'appel au fournisseur sinon |
| **Statut** | Raison de fin donnée par le modèle (`stop`, `length`, `tool_calls`…), ou ce qui a interrompu la requête |

Les requêtes en échec chez le fournisseur (erreur HTTP, délai dépassé) figurent
aussi dans la liste, à leur date, avec l'erreur à la place du statut. Elles ne
sont ni facturées ni décomptées des budgets, et Xolo ne les conserve que pendant
la durée de rétention des traces (30 jours par défaut).

### Détails d'une requête

Le bouton en bout de ligne ouvre le panneau de détails de la requête :

- **Latence fournisseur**, **débit** (tokens par seconde d'une réponse
  streamée), **coût** et **tokens**, dont ceux lus dans le cache du fournisseur ;
- une **vue d'ensemble** : modèle demandé et modèle utilisé, raison de fin,
  streaming, session, identifiant ;
- une **chronologie** : le routage dans Xolo, l'attente du fournisseur, puis la
  génération.

Sur vos propres modèles virtuels, la chronologie détaille chaque nœud du
pipeline. Le pipeline d'un modèle ou d'un middleware de l'organisation y tient
en une seule étape, et les clés d'API du fournisseur n'y apparaissent pas.

Sur le tableau de bord de l'organisation, ceux qui consultent ses fournisseurs
(propriétaires, administrateurs, ou rôle doté de la permission de lecture des
fournisseurs) voient la chronologie complète : chaque nœud, chaque tentative sur
une clé du fournisseur et son statut HTTP. Les autres lecteurs de l'usage n'y
voient ni les clés ni les tentatives, et le pipeline y tient en une seule étape,
y compris celui du modèle virtuel personnel d'un autre membre.

### Voir une requête sur le graphe

La section **Pipelines** du panneau liste les pipelines que la requête a
traversés : un middleware, puis le modèle virtuel qu'il enveloppe, par exemple.
Chacun ouvre son graphe en lecture seule, avec la requête superposée :

- chaque nœud affiche son propre temps de travail, à l'aller et au retour, et
  la durée de l'appel au modèle pour un nœud `model` ;
- le nœud le plus lent est mis en évidence, à partir d'une milliseconde ;
- un nœud `select` indique l'entrée qu'il a retenue, un nœud `sample` si la
  requête a été échantillonnée ;
- un nœud `block` déclenché, ou un plugin qui a refusé la requête, est encadré
  en rouge ;
- les nœuds que la requête n'a pas atteints sont estompés, et seules les
  liaisons empruntées restent en couleur.

Le bandeau prévient si le pipeline a été modifié après la requête : le graphe
affiché peut alors différer de celui qu'elle a parcouru.

Vos propres modèles virtuels s'ouvrent depuis votre tableau de bord. Ceux de
l'organisation s'ouvrent depuis son tableau de bord, pour qui voit la
chronologie complète et peut consulter le modèle virtuel ou le middleware.

Les requêtes refusées par un pipeline (nœud `block` ou plugin) figurent aussi
dans le journal, avec le statut **Refusée** : elles n'ont atteint aucun
fournisseur et ne sont ni facturées ni décomptées des budgets.

## Changer d'organisation

Si vous appartenez à plusieurs organisations, utilisez le menu déroulant dans l'en-tête pour passer de l'une à l'autre.

## Tableau de bord de l'organisation

En tant qu'administrateur, vous accédez aussi au tableau de bord de l'organisation :

URL : `/orgs/{slug}/usage`

Il affiche les mêmes informations pour l'ensemble de l'organisation.

### Performance

Sous les graphiques de coût, la section **Performance** décrit les requêtes de
la période et du filtre choisis (équipe, utilisateurs, applications) :

- la **latence médiane** et la **latence p95** : le délai jusqu'à la première
  réponse du fournisseur (sa réponse complète, hors streaming) ; 95 % des
  requêtes ont eu leur réponse en moins que la latence p95 ;
- le **taux d'erreur** : la part des appels que les fournisseurs ont fait
  échouer (erreur HTTP, délai dépassé, flux interrompu, erreur réseau) ;
- les **refus des pipelines** : les requêtes arrêtées par un modèle virtuel ou
  un middleware avant d'atteindre un fournisseur, comptées à part ;
- le **débit en streaming** : les tokens de sortie générés par seconde, sur les
  réponses en streaming.

Deux graphiques en montrent l'évolution jour par jour (mois par mois au-delà
d'un trimestre), et deux tableaux les détaillent par modèle et par fournisseur,
les plus sollicités en tête, pour repérer celui qui ralentit ou échoue.
Un lecteur de l'usage d'une équipe n'y voit que les requêtes de son équipe.
