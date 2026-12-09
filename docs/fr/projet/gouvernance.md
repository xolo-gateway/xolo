# Gouvernance

Traduction française de [GOVERNANCE.md](../../../GOVERNANCE.md) ; la version
anglaise fait foi.

Xolo est porté par l'**association Xolo**, association loi 1901 fondée le
6 novembre 2026. L'association détient les actifs communs du projet et
organise la coopération entre les entreprises, les contributeurs et les
utilisateurs qui construisent sur Xolo. Elle ne développe pas elle-même le
logiciel : les décisions techniques relèvent du **comité technique** (TSC),
selon les règles fixées par ce document.

## L'association

Les statuts confient quatre missions à l'association : détenir et protéger le
nom, le logo, les noms de domaine et les comptes publics de Xolo ;
administrer les infrastructures communes (l'organisation Git, l'intégration
continue, les registres de paquets, les clés de signature) ; promouvoir le
projet ; veiller à ce qu'il reste publié sous GNU AGPL ou sous une licence
libre garantissant des libertés équivalentes.

Elle réunit ses membres en trois collèges :

- **Membres du consortium** : des entreprises qui contribuent de façon
  substantielle et durable à Xolo et ont signé la convention de partenariat
  qui les lie. Les membres fondateurs sont [Cadoles](https://www.cadoles.com)
  et [BeeWii](https://beewii.fr).
- **Membres contributeurs** : des personnes qui contribuent au projet, parmi
  lesquelles les mainteneurs et les committers.
- **Membres utilisateurs** : des personnes ou des organisations qui utilisent
  Xolo ou soutiennent son objet.

Le conseil d'administration compte un siège par membre du consortium, deux
sièges élus par les contributeurs et un siège élu par les utilisateurs. Les
membres du consortium ne peuvent jamais détenir plus de la moitié des sièges.
La composition actuelle du conseil et du bureau figure dans
[MAINTAINERS.md](../../../MAINTAINERS.md).

Le conseil adopte la politique de marque, statue sur les demandes de licence
de marque, approuve les dépenses communes et les communiqués publiés au nom du
projet, et désigne les administrateurs des infrastructures communes. Un petit
nombre de **décisions protégées** relève de l'assemblée générale et requiert,
en plus d'une majorité des deux tiers, l'unanimité des membres du
consortium : changer de licence, céder la marque, un nom de domaine principal
ou l'organisation Git, admettre ou radier un membre du consortium, abandonner
le projet, dissoudre l'association.

Être membre de l'association, quel que soit le collège, ne confère aucun rôle
dans le projet. Devenir committer, mainteneur ou membre du TSC suit les règles
ci-dessous, et rien d'autre.

Pour adhérer, écrivez à l'adresse indiquée dans
[MAINTAINERS.md](../../../MAINTAINERS.md) en précisant le collège demandé.

## Engagement de licence

Xolo est distribué sous licence GNU Affero General Public License version 3
([AGPL-3.0](../../../LICENSE.md)) et le restera. Le projet ne publiera pas
d'édition propriétaire et n'adoptera pas de double licence.

La seule évolution de licence que le projet s'autorise est la bascule vers
une version ultérieure de la GNU AGPL ou une licence libre garantissant des
libertés équivalentes. Cette bascule est une décision protégée de
l'association, et elle exige en outre l'autorisation de chaque titulaire de
droits. Édition propriétaire et double
licence sont exclues d'emblée par les statuts de l'association : c'est sur
cet engagement que la communauté peut construire.

Les plugins sont un cas à part. Le SDK plugins (`pkg/pluginsdk`) est
distribué sous licence Apache 2.0, et
[LICENSE-EXCEPTION](../../../LICENSE-EXCEPTION) permet aux plugins qui
dialoguent avec Xolo via son interface gRPC d'être diffusés sous n'importe
quelle licence. Le cœur reste copyleft ; la frontière des plugins est
ouverte.

Le nom et le logo Xolo sont des marques, détenues par William Petit, qui
s'est engagé à les céder à l'association. Leur usage est régi par
[TRADEMARK.md](../../../TRADEMARK.md).

Les contributeurs conservent le droit d'auteur sur leurs contributions. Le
projet utilise le [Developer Certificate of Origin](../../../DCO), pas un
accord de contribution (CLA) : personne ne se voit demander de céder ses
droits ni d'accorder une licence exclusive au projet ou à l'association.

## Rôles

**Utilisateur.** Utilise Xolo, signale des bugs, propose des évolutions,
participe aux discussions.

**Contributeur.** A au moins une contribution intégrée, de quelque nature que
ce soit : code, documentation, traduction, tri des issues.

**Committer.** Peut fusionner des pull requests. Nommé par le TSC.

**Mainteneur.** Porte une responsabilité de décision sur tout ou partie du
projet : feuille de route, arbitrage, publications, réponse aux incidents de
sécurité. Nommé par le TSC.

**Membre du TSC.** Siège au comité technique, décrit ci-dessous.

L'accès aux rôles de committer et de mainteneur est public et repose sur :

- la qualité et la régularité des contributions ;
- la capacité à relire le travail des autres ;
- la connaissance du projet ;
- le respect des règles de sécurité et du code de conduite ;
- la capacité à agir dans l'intérêt général du projet.

Travailler pour un membre du consortium, ou financer le projet ou
l'association, ne confère aucun rôle en soi. Les titulaires actuels des rôles
sont listés dans [MAINTAINERS.md](../../../MAINTAINERS.md).

## Comité technique

Le TSC est l'autorité technique du projet. Il :

- définit l'architecture et administre la feuille de route technique ;
- adopte les standards de développement ;
- nomme les committers et les mainteneurs ;
- approuve les RFC et les dépendances structurantes ;
- fixe les politiques de compatibilité, de sécurité et de maintenance, dont
  les branches maintenues et leur fin de vie ;
- autorise les versions officielles et fixe le calendrier du rôle de release
  manager.

Il compte trois sièges :

- un mainteneur présenté par Cadoles ;
- un mainteneur présenté par BeeWii ;
- un **siège communautaire**, occupé par un mainteneur qui n'est ni salarié
  ni dirigeant d'un membre du consortium.

Ces trois sièges forment tout le comité. L'entrée d'une entreprise dans le
consortium ne lui donne aucun droit à un siège ; ajouter ou supprimer un
siège, ou en modifier les règles, y compris pour un nouveau membre du
consortium, passe par le processus de RFC applicable à ce document.
Remplacer le titulaire d'un siège n'y est pas soumis.

Lorsque le titulaire du siège de Cadoles ou de BeeWii le quitte, ce membre du
consortium présente un contributeur pour le remplacer ; le siège reste
vacant d'ici là. Le TSC nomme cette personne mainteneur si elle ne l'est pas
déjà, par consensus tacite, et elle prend le siège. Une entreprise qui
quitte le consortium perd son siège.

Le siège communautaire est élu pour deux ans par les contributeurs dont une
contribution a été intégrée dans les douze mois précédant l'ouverture de
l'élection. Le TSC publie la liste des votants à l'ouverture des
candidatures. Jusqu'au début du vote, chacun peut demander l'ajout d'un nom
manquant : le nom est ajouté dès que le dépôt montre une contribution
intégrée de cette personne dans la période, et tout refus est publié avec
son motif. La liste est close à l'ouverture du vote.

Le TSC ouvre l'élection publiquement dès qu'un mainteneur remplit les
critères du siège, puis à chaque fin de mandat. Les
candidatures restent ouvertes au moins quatorze jours et le vote au moins
sept ; le candidat qui recueille le plus de voix est élu. Un siège devenu
vacant avant la fin d'un mandat est pourvu par une nouvelle élection, pour un
mandat complet. Tant qu'aucun mainteneur ne remplit les critères, le siège
reste vacant ; c'est en nommant des committers et des mainteneurs extérieurs
aux membres du consortium qu'il pourra être pourvu.

Les membres initiaux ont été désignés par le conseil d'administration de
l'association. Les membres actuels sont listés dans
[MAINTAINERS.md](../../../MAINTAINERS.md).

Les membres du TSC agissent dans l'intérêt du projet, et non dans celui de
leur employeur ou de leurs clients. Chacun déclare par écrit, à sa prise de
fonction et à chaque changement, ses liens avec un membre du consortium, un
client ou un concurrent du projet, et s'abstient sur toute décision qui le
concerne directement, lui, son employeur ou un client qu'il a déclaré.

Le TSC décide par consensus tacite, comme le reste du projet. Lorsque le
consensus ne se dégage pas, il vote. Les membres qui s'abstiennent en
application de la règle ci-dessus ne sont pas comptés ; une décision requiert
les voix de plus de la moitié des membres qui prennent part au vote, et au
moins deux voix pour. À défaut, y compris lorsque les abstentions ne laissent
qu'un seul membre en mesure de voter, la procédure de désaccord ci-dessous
s'applique. Il publie ses décisions non confidentielles, avec leurs motifs,
dans le dépôt du projet.

## Jusqu'à la première version stable

Jusqu'à la publication de la première version stable de Xolo (version
1.0.0), William Petit ([@Bornholm](https://github.com/Bornholm)), fondateur
du projet, en reste le **mainteneur principal** et le **release manager**.

En tant que mainteneur principal, il préside le TSC et coordonne la feuille
de route technique et le travail des mainteneurs, dans les limites des
pouvoirs que ce document confie au TSC. En tant que release manager, il
prépare et publie chaque version ; chacune requiert toujours l'approbation
d'au moins un autre mainteneur.

Ces deux rôles prennent fin d'eux-mêmes avec la première version stable,
sans modification de ce document. Le rôle de release manager commence alors
à alterner entre les membres du consortium.

S'il est indisponible d'ici là, le conseil d'administration de
l'association le constate, à sa demande ou lorsqu'il n'a pas répondu au TSC
pendant trente jours. Le TSC désigne alors un mainteneur pour tenir les deux
rôles par intérim ; s'il ne l'a pas fait sous quatorze jours, le conseil en
désigne un sans délai, sans passer par la procédure de désaccord. L'intérim
prend fin lorsque le conseil constate qu'il est de nouveau disponible, ou
avec la première version stable.

## Prise de décision

Les décisions courantes sont prises par consensus tacite, en public. Une
proposition publiée dans les canaux de discussion du projet est considérée
comme acceptée si elle n'a soulevé aucune objection motivée au bout de
**trois jours ouvrés**.

Une objection doit présenter :

- le risque identifié ;
- les éléments techniques sur lesquels elle repose ;
- une alternative, ou les conditions dans lesquelles elle serait levée.

Les décisions structurantes passent par une RFC publique, ouverte aux
commentaires pendant au moins **sept jours ouvrés**, et sont approuvées par le
TSC. Sont notamment considérées comme structurantes :

- une évolution majeure de l'architecture ;
- une rupture de compatibilité, y compris les changements incompatibles de
  l'interface gRPC des plugins (`pkg/pluginsdk/proto/plugin.proto`) ;
- l'ajout d'une dépendance centrale ;
- un changement de format de données ;
- une modification significative du modèle de sécurité ;
- la suppression d'une fonctionnalité publique ;
- la création ou la suppression d'un composant principal ;
- les modifications de ce document ou du régime de licence de l'interface et
  du SDK plugins (`pkg/pluginsdk`), qui restent ouvertes au moins
  **trente jours**.

Lorsqu'un désaccord technique persiste :

1. les positions sont formalisées dans la RFC, et une consultation de sept
   jours ouvrés est ouverte ;
2. le TSC recherche une voie réversible ou expérimentale ;
3. à défaut, le conseil d'administration de l'association peut désigner un
   expert indépendant, dont l'avis est consultatif ;
4. tant qu'aucune décision n'est acquise, le statu quo est maintenu, pendant
   soixante jours au plus ; au-delà, le conseil statue ou saisit l'expert.

En cas d'urgence de sécurité, l'équipe sécurité peut prendre les mesures
conservatoires nécessaires. Le TSC les réexamine dès que la confidentialité
de l'incident le permet. Quelle que soit l'issue, les décisions et leurs
motifs sont publiés.

## Règles de développement

- Aucune modification n'atteint une branche protégée sans revue ; l'auteur
  d'une contribution n'en est jamais le seul approbateur.
- Les tests automatisés obligatoires doivent passer.
- Les modifications structurantes référencent une RFC ou une décision
  d'architecture.
- Les commits identifient leur auteur et leur origine (voir le DCO dans
  [CONTRIBUTING.md](../../../CONTRIBUTING.md)).
- Les correctifs de sécurité suivent [SECURITY.md](../../../SECURITY.md).

## Versions officielles

Une version est officielle lorsqu'elle est construite depuis le dépôt
officiel, suit le processus de publication, passe les contrôles automatisés,
porte un numéro de version et des notes de version, est signée ou attestée,
et est approuvée par le release manager et au moins un autre mainteneur.

À partir de la première version stable, le rôle de release manager alterne
entre les membres du consortium selon un calendrier fixé par le TSC.
Jusque-là, il est tenu par le mainteneur principal (voir plus haut).

Toute distribution modifiée publiée par quiconque, membres du consortium
compris, doit permettre d'identifier ses différences avec la version
officielle.

## Développements financés

Chacun peut financer le développement d'une fonctionnalité, le client d'un
membre du consortium comme n'importe qui d'autre. Le financement ne confère
aucun droit automatique à l'intégration dans le cœur, à l'inclusion dans une
version donnée, à la modification des standards techniques, à un rôle de
mainteneur ni à une exclusivité fonctionnelle. Les développements financés
suivent le même processus de contribution que le reste.

Les extensions propres à une entreprise doivent être clairement
identifiables comme telles, et ne peuvent être présentées comme des
composants officiels sans l'accord du TSC.

## Sécurité

Les vulnérabilités sont signalées en privé et traitées en divulgation
coordonnée par une équipe sécurité restreinte, qui comprend au moins un
représentant habilité de chaque membre du consortium. Les informations
relatives à une vulnérabilité non publiée sont confidentielles, et personne
ne peut en faire état, commercialement ou autrement, avant la publication de
l'avis. Voir [SECURITY.md](../../../SECURITY.md).

## Infrastructures communes

L'association détient, ou à défaut administre, les infrastructures communes
du projet. Chaque infrastructure critique a au moins deux administrateurs
issus de membres du consortium distincts, une authentification multifacteur
obligatoire, des secrets conservés dans un gestionnaire sécurisé, des
procédures de récupération documentées et une revue des accès au moins une
fois par an. Aucun membre ne doit pouvoir rendre seul le projet durablement
inaccessible.

## Évolution de ce document

Les modifications substantielles passent par le processus de RFC ci-dessus,
avec la période de commentaires de trente jours, et sont approuvées par le
TSC. L'engagement de licence ci-dessus échappe à ce processus : c'est une
décision protégée de l'association, qui exige en outre l'autorisation de
chaque titulaire de droits.

Ce document reste cohérent avec les statuts de l'association et avec la
convention de partenariat qui lie les membres du consortium. En cas de
contradiction, les statuts prévalent pour l'association et les actifs
qu'elle détient, la convention pour les obligations réciproques des membres
du consortium.
