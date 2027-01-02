# pseudonymizer

> Plugin livré par défaut, famille « Transformation de la requête ». Retour à la [vue d'ensemble des nœuds](../index.md).

**pseudonymizer** remplace les données personnelles par des pseudonymes avant l'appel au modèle, puis rétablit les valeurs d'origine dans la réponse.

## Ports

| Port | Sens | Type | Requis |
| --- | --- | --- | --- |
| `request` | entrée | request | oui |
| `request` | sortie | request | — |

## Configuration

Ce plugin ouvre son propre écran de configuration dans le panneau de droite.

| Champ | Rôle | Défaut |
| --- | --- | --- |
| `engine` | Moteur de détection : `crf` ou `indecis` | `crf` |
| `strategy` | Stratégie d'anonymisation : `tag`, `hash` ou `redact` (`consistent` produit les mêmes jetons que `tag`) | `tag` |
| `language` | Langue | `auto` |
| `fallback_language` | Langue de repli | `fr` |
| `bias` | Prudence du moteur `indecis`, de 0 à 10 | 3 |
| `min_confidence` | Confiance minimale | 0,3 |
| `skip_types` | Types d'entités à ignorer, ceux que l'écran laisse décochés |  |
| `blocklist` | Liste de blocage |  |
| `builtin_regex_patterns` | Détection des identifiants par expressions régulières ; l'écran l'active tant qu'un identifiant est coché | `true` |
| `builtin_secret_patterns` | Détection des secrets ; l'écran l'active tant qu'un secret est coché | `true` |
| `reversible_secrets` | Restituer les secrets dans la réponse plutôt que de les caviarder définitivement (voir plus bas) | `false` |
| `process_attachments` | Traiter les pièces jointes documentaires, y compris un fichier renvoyé par un outil | `true` |
| `unsupported_attachments` | Pièces jointes non traitables | `block` |
| `max_attachment_bytes` | Taille maximale par pièce jointe, en octets | 10 485 760 |
| `max_attachment_chars` | Longueur maximale du texte extrait d'une pièce jointe, et de chaque texte renvoyé par un outil, en caractères | 200 000 |
| `inject_instruction` | Instruction de préservation des jetons | `true` |
| `verification` | Observer les fuites sans bloquer | `true` |
| `verification_strict` | Mode strict : avec `verification_on_leak` à `block`, refuse une requête sur fuite | `false` |
| `verification_on_leak` | `block` refuse la requête ; `allow` ramène le mode strict à l'observation | `allow` |
| `on_failure` | Si la pseudonymisation est impossible : `block` refuse la requête, `allow` la transmet en clair (voir plus bas) | `block` sur un nœud ajouté depuis l'éditeur ; sinon voir plus bas |
| `detection_cache` | Garder en mémoire la position des données trouvées dans les textes déjà lus (voir plus bas) | `true` |
| `verification_cache` | Garder en mémoire le résultat de la vérification des fuites des textes déjà vérifiés (voir plus bas) | `true` |
| `cache_dir` | Répertoire de cache des modèles |  |
| `manifest_url` | URL du manifest des modèles `crf` |  |
| `model_url` | URL d'un miroir du modèle `indecis` |  |
| `model_dir` | Répertoire d'un modèle `indecis` déjà présent |  |
| `offline` | Mode hors-ligne | `false` |

## Moteur de détection

Deux moteurs trouvent les données à remplacer ; les expressions régulières (adresses électroniques, téléphones, IBAN, SIRET, SIREN, adresses IP, secrets) s'ajoutent à l'un comme à l'autre.

- `crf`, par défaut, est le modèle d'entités nommées de go-anon. Il compte un modèle par langue (français, anglais, espagnol) et trouve les personnes (`PER`), les lieux (`LOC`), les organisations (`ORG`) et le reste (`MISC`). Il reste précis sur les demandes courtes, celles qu'on adresse d'ordinaire à un LLM.
- `indecis` est le modèle de masquage d'[indecis-ner](https://github.com/Bornholm/indecis-ner), le même que celui d'[indecis-caviardage](https://github.com/beewii/indecis-caviardage). Un seul modèle lit toutes les langues, et `language` ne choisit plus que la langue de l'instruction donnée au LLM. Il masque aussi les identifiants indirects (âge, métier, proches, événements de vie) et les catégories particulières de données de l'article 9 du RGPD (santé, convictions, origine…), que le moteur `crf` laisse lisibles. Ses types sont `PERSON`, `CODE` (numéros de dossier, de compte…), `LOC`, `ORG`, `DEM` (caractéristiques d'une personne), `DATETIME`, `QUANTITY` et `MISC`.

Le moteur `indecis` masque largement. Dans « Explique la différence entre TCP et UDP », il masque `TCP` et `UDP`, et dans une demande de code, des mots du code. Il convient aux contenus riches en données personnelles (comptes rendus, courriers, dossiers, pièces jointes), pas à un assistant de code ou à des questions techniques. La prudence (`bias`) règle ce compromis. Plus elle est haute, moins il reste de données lisibles, et plus il y a de passages masqués inutilement. Sur les décisions de justice du jeu de test TAB, avec une prudence de 3, aucun identifiant direct n'est resté lisible en anglais ni en espagnol, 2 sur 366 en français, pour environ deux tiers de passages masqués à raison. La confiance minimale s'applique aussi aux passages détectés par le modèle. À 0,3, elle écarte la plupart des masques superflus d'une demande courte.

Le modèle `indecis` (environ 310 Mo) est téléchargé depuis la release d'indecis-ner au premier appel, vérifié par son empreinte SHA-256, puis gardé dans `cache_dir` (par défaut, le dossier `indecis-ner` du répertoire de cache de l'utilisateur). Un miroir peut le servir (`model_url`), avec les mêmes empreintes, et `model_dir` désigne un modèle déjà présent sur la machine, utilisé tel quel. Le premier appel attend la fin du téléchargement ; s'il est interrompu, la requête passe sans pseudonymisation et l'événement `passthrough` le signale, comme pour un modèle `crf` absent. Le modèle lit au plus quatre textes à la fois, toutes requêtes confondues, car chaque lecture occupe déjà tous les cœurs. Un texte qui attend sa place plus de 30 secondes n'est pas pseudonymisé ; il part tel quel et l'événement `passthrough` donne l'erreur (« le modèle indecis est occupé »), comme pour tout échec d'anonymisation. Une requête abandonnée par son client arrête son attente et sa lecture.

`PER` et `PERSON` désignent le même type dans `skip_types` et `blocklist`. Une configuration écrite pour un moteur ignore et bloque les mêmes personnes avec l'autre.

Avec le moteur `crf`, les fichiers d'une langue (100 à 160 Mo en mémoire) sont chargés une fois par réplica, à la première requête dans cette langue, et servent à tous les nœuds, quels que soient leurs réglages. Seuls `cache_dir`, `manifest_url` et `offline` demandent un chargement à part. Trois jeux de fichiers restent en mémoire, de quoi couvrir les trois langues lues. Au-delà, le moins récemment utilisé est libéré. Pendant un chargement, les requêtes dans une langue déjà chargée n'attendent pas. Une nouvelle version publiée est prise en compte sans redémarrage : la première requête reçue six heures après le dernier contrôle en lance un autre en arrière-plan, et le modèle n'est rechargé que si ses fichiers ont changé. Si une liste de noms ou de lieux n'a pas pu être téléchargée, le nœud lit sans elle, et ce délai passe à dix minutes. Un jeu de fichiers complet n'est pas remplacé par une version dont une liste annoncée n'a pas pu être téléchargée : elle est prise en compte une fois la liste obtenue. Une liste que la nouvelle version ne publie plus n'est, elle, plus utilisée.

## Cache des détections

Un client, un agent surtout, renvoie tout l'historique de la conversation à chaque requête. Pour ne pas le relire en entier à chaque fois, le plugin retient ce que le moteur a trouvé dans chaque texte et ne lit que les textes nouveaux. Les jetons, eux, sont attribués à chaque requête comme sans cache : la requête envoyée au modèle est la même.

- Le cache ne contient ni les textes ni les données trouvées, seulement leur type, leur position et leur score, sous une empreinte calculée avec une clé tirée au démarrage du plugin.
- Rien n'est partagé entre deux utilisateurs ni entre deux organisations.
- Il reste en mémoire, jamais sur disque. Il est limité à 32 Mio par réplica, tous utilisateurs confondus, et une entrée expire après une heure sans lecture.
- Un changement de configuration du nœud ou de modèle de détection fait relire les textes.

La première requête d'une longue conversation, ou la première après un redémarrage ou sur un autre réplica, lit tout. Un texte modifié, même légèrement, est relu en entier. Décochez l'option pour que chaque requête relise tout.

## Cache des vérifications

La vérification des fuites relit la sortie pseudonymisée et tout le matériau qui l'a produite (le texte d'origine, les jetons et les entités trouvées). Sur un historique rejoué à chaque tour, elle représentait encore jusqu'à la moitié du temps passé par le plugin après le cache des détections. Le plugin retient donc le résultat de cette vérification, une heure, dans une borne de 32 Mio par réplica.

- Rien du texte n'est conservé, seulement les fuites trouvées (leur nature, leur type et leur position) sous une empreinte du matériau vérifié, calculée avec une clé tirée au démarrage du processus.
- Une entrée ne rend que le résultat qu'une vérification complète du même matériau produirait : un texte, des jetons ou des entités qui changent, même légèrement, la font recalculer. Le cache n'est pas vidé à un changement de configuration ou de modèle : l'entrée est simplement réutilisée quand le matériau vérifié n'a pas changé.
- Rien n'est partagé entre deux utilisateurs ni entre deux organisations.
- Avec la stratégie `redact`, la longueur de chaque bloc caviardé est tirée au hasard : la sortie d'un texte qui contient des données personnelles change à chaque requête, et ce texte est presque toujours vérifié à nouveau. Le cache ne sert alors qu'aux textes sans données personnelles.

Décochez l'option pour que chaque requête vérifie à nouveau.

## En pratique

Il agit dans les deux sens, sur la requête puis sur la réponse. Xolo doit donc attendre la fin de la réponse avant de la renvoyer quand le plugin a remplacé quelque chose, ou quand la conversation montre au modèle un de ses jetons, même rendu inerte. Un jeton est le pseudonyme que le plugin écrit à la place d'une valeur. Le plugin émet un événement quand il détecte une donnée sensible. Au retour, les jetons sont restitués dans le texte de la réponse et dans les arguments des appels d'outils qu'elle contient. Le modèle dérive ses nouveaux appels de l'historique pseudonymisé qu'il vient de lire, et un jeton laissé dans un `Read(path=…)` ferait exécuter l'appel sur un chemin qui n'existe pas.

Il arrive que le modèle invente des jetons. Après avoir vu beaucoup de noms communs remplacés, il en écrit lui-même de nouveaux, avec le bon format et le bon nonce, mais qu'aucune correspondance ne permet de restituer. Ces jetons sont rendus inertes dans la réponse (`⟦LOCATION_15_95881f⟧` devient `[[LOCATION_15_95881f]]`), texte et arguments d'appels d'outils compris, et l'événement `placeholders.neutralized` le signale. Au tour suivant, un jeton du nœud trouvé dans la requête reçoit le même traitement avant la pseudonymisation. Le client ne voit jamais que du texte restitué, donc un tel jeton dans son historique est un reste de ce genre, ou une tentative d'en faire restituer un. Sans cette étape, l'anonymiseur refusait le contenu qui le portait, et ce contenu partait en clair pour le reste de la conversation.

Avec les stratégies `tag` et `consistent`, le numéro d'un jeton ne suit pas l'ordre d'apparition. Il est dérivé de la valeur remplacée à l'aide d'une clé. Cette clé est tirée au hasard pour le nœud au premier usage, conservée dans ses secrets (`index_key`), puis déclinée pour chaque utilisateur. Une même personne garde ainsi son jeton d'un tour à l'autre, ce qui stabilise aussi le préfixe envoyé au fournisseur pour son cache. Le modèle peut relire des jetons d'un tour précédent dans un bloc de raisonnement, que le nœud transmet sans le modifier. Un tel jeton, si la valeur qu'il remplaçait n'est plus dans la requête, n'est restitué à personne et devient inerte. Avec une numérotation dans l'ordre d'apparition, il aurait désigné la première personne de la requête en cours. Deux valeurs d'un même type peuvent tomber sur le même numéro, une chance sur un million environ. La seconde prend alors le numéro libre suivant, et son jeton peut changer d'un tour à l'autre. Aucune correspondance n'est conservée au-delà de la requête. Sans magasin de secrets, ou s'il est en erreur, la numérotation revient à l'ordre d'apparition et l'événement `index-key.unavailable` le signale. La clé est lue une fois par processus. Remplacer le secret `index_key` ne prend effet qu'au redémarrage de Xolo, et d'ici là deux réplicas peuvent numéroter différemment.

Chaque nœud ne traite ainsi que ses propres jetons, reconnus à leur nonce, qui dépend du nœud. Un middleware qui enveloppe un modèle virtuel peut placer deux pseudonymiseurs sur la même requête. Le nœud intérieur reçoit les jetons du nœud extérieur, les laisse intacts, pseudonymise le reste, et laisse au nœud extérieur le soin de les restituer au retour. Les jetons sans nonce (stratégie `hash`, marqueur `⟦…_REDACTED⟧` d'un secret caviardé) sont toujours laissés intacts. Ils ne font plus refuser le contenu, mais un jeton haché inventé par le modèle n'est pas neutralisé.

Devant un client agentique, il traite aussi les blocs d'outils du format Messages d'Anthropic. Le traitement varie selon ce que chaque forme de bloc autorise. Le nœud réécrit le contenu d'un `tool_result` et les arguments d'un `tool_use`. Il fait de même pour leurs équivalents côté serveur et MCP : les arguments de `server_tool_use` et de `mcp_tool_use`, le contenu de `mcp_tool_result` et de `bash_code_execution_tool_result`. Pour ce dernier, seuls `stdout` et `stderr` sont réécrits ; `return_code` et le reste de l'objet restent intacts. Les champs `id`, `tool_use_id` et `name`, qui apparient un appel à son résultat, restent intacts, de même que les noms d'arguments. Un fichier qu'un outil renvoie dans un `tool_result` (un bloc `document` aux données incluses) est lu comme une pièce jointe, avec les mêmes réglages : `process_attachments`, `max_attachment_bytes` et `max_attachment_chars`. Son texte pseudonymisé remplace le fichier, sous un en-tête qui reprend son titre, pseudonymisé lui aussi. Une fuite que la vérification bloquante trouve dans ce texte fait refuser la requête, comme pour une pièce jointe. Un contenu que le nœud ne sait pas lire, l'image d'une capture d'écran par exemple, est remplacé par une note. Le retirer laisserait l'appel correspondant orphelin. La note garde le point de cache (`cache_control`) que le client avait placé sur le bloc, et l'événement `sensitive-data.detected` compte ces remplacements par type de bloc, une capture d'écran devenant `tool_result/image`. La politique `unsupported_attachments` ne s'applique pas ici : un résultat d'outil ne fait jamais refuser la requête.

Chaque texte renvoyé par un outil est coupé à `max_attachment_chars` caractères avant la pseudonymisation, et le modèle est prévenu de la coupure. Cela vaut pour le contenu d'un `tool_result`, pour `stdout` et `stderr`, et pour un message de rôle `tool` au format OpenAI. La borne s'applique à chaque texte, pas au bloc entier : un résultat fait de plusieurs blocs de texte en garde autant. Sans cette borne, un outil qui lit un fichier entier le ferait relire par le moteur de détection à chaque tour de la session. La coupure tombe au même endroit d'un tour à l'autre, ce qui préserve le cache du fournisseur. Les arguments d'un appel, écrits par le modèle, ne sont pas coupés.

Plusieurs formes traversent le nœud sans réécriture, chacune pour une raison différente, mais jamais sans signalement. Ce qui part sans être réécrit est scanné en lecture seule (`Detect`, jamais `Anonymize` : pas de session, rien de réécrit). Le résultat alimente l'événement `sensitive-data.detected` sous `leak_entities`/`leak_types`. Ces attributs sont tenus à part de `entities`/`types`, qui ne comptent que ce qui a été pseudonymisé. `entities` et `leak_entities` dénombrent tous deux des valeurs distinctes, et `leak_types` les répartit sur la même base. Une même adresse citée cinq fois dans un raisonnement compte pour une fuite, pas cinq, et la même valeur écrite de deux façons n'en fait qu'une. Ce scan a deux limites. Les champs qui ne portent jamais de texte libre, `encrypted_content`, `data`, `signature` et les identifiants, ne sont pas lus quand ils portent une chaîne, car les relire à chaque tour d'une conversation agentique coûte cher pour ne rien trouver. Une entrée de `content` qui n'est pas un objet JSON (une chaîne nue) est transmise sans être scannée.

Un bloc `thinking` ou `redacted_thinking` (raisonnement étendu) n'est ni retiré ni pseudonymisé. Le fournisseur le signe et vérifie la signature au tour suivant. Réécrire le texte du raisonnement invaliderait cette signature, tout comme modifier le champ `signature` lui-même. `redacted_thinking` ne porte de toute façon aucun texte lisible, seulement un bloc chiffré opaque. `web_search_tool_result` traverse lui aussi sans modification. La documentation exige que les blocs de contenu de l'assistant reviennent inchangés dans leur ensemble pour ce tour, `encrypted_content` inclus, et pas seulement ce champ. Même `title`, qui est bien du texte libre, n'est donc pas isolé pour être réécrit. Pour la même raison, les arguments d'un `server_tool_use` dont le `name` vaut `web_search` (la requête de recherche) ne sont pas réécrits non plus, à la différence des autres outils serveur et MCP. Le nœud tient cette contrainte pour spécifique à la recherche web, sur la seule foi de la documentation. Si elle valait pour le tour entier, réécrire les arguments d'un `server_tool_use` `code_execution` ou le `stdout` d'un `bash_code_execution_tool_result` exposerait ces tours-là au même risque d'erreur 400. Seul un test réel contre le fournisseur permettrait de trancher. Enfin, `text_editor_code_execution_tool_result` (les opérations de fichiers du nœud d'exécution de code) et tout autre type de bloc que le nœud ne reconnaît pas encore ne reçoivent aucun traitement particulier, car leur forme varie trop pour être devinée sans risque. Ce sont des limites connues, pas des oublis.

Pour le texte ordinaire, les trois types de bloc sont couverts : `text` (routes Messages et Chat Completions), `input_text` et `output_text` (OpenAI Responses, respectivement le tour utilisateur et le tour assistant), qui portent leur texte dans le même champ. Un `search_result`, résultat de recherche que le client fournit au modèle pour qu'il le cite, est pseudonymisé lui aussi, qu'il arrive seul ou dans un `tool_result` : son titre et ses blocs de texte sont réécrits et bornés par `max_attachment_chars`, comme une sortie d'outil. Sa `source` reste telle quelle pour que la citation reste résoluble, et ce qui est transmis tel quel est analysé à la recherche de fuites.

Plus largement, hors fichier inclus, le nœud transmet tel quel tout type de bloc qu'il ne reconnaît pas, qu'il s'agisse d'un nouveau bloc ajouté par un fournisseur ou de `text_editor_code_execution_tool_result` cité plus haut. Il ne le refuse pas et ne le traite pas comme une pièce jointe illisible. Seuls les types qui portent effectivement un fichier attaché par un humain (`file`, `input_file`, `input_image`, `input_audio`, `image_url`, `document`, `image`, `container_upload`) suivent la politique `unsupported_attachments`, ainsi que tout bloc d'un autre type qui porte un fichier inclus, reconnu à sa forme : une `source` en base64 ou en texte, un `file_data`, une URI `data:` dans `image_url`, ou un objet du nom du type qui porte un champ `data`, comme `input_audio`. Un nouveau type de fichier bâti sur l'une de ces formes ne passe donc pas en clair en attendant d'être ajouté à la liste. Un bloc d'un type inconnu qui ne fait que désigner un fichier, par un `file_id` ou une URL distante, ne porte pas d'octets : il reste transmis tel quel. Ce choix fait passer la continuité de la conversation avant l'exhaustivité de la pseudonymisation. Transmettre un bloc inconnu a un coût borné. Refuser la requête rendrait inutilisable toute une catégorie de clients, pour un type de bloc que le nœud ne sait pas encore traiter.

Le **prompt système de haut niveau** de la route Messages est pseudonymisé comme le reste de la conversation : Xolo le présente au pipeline comme le premier message, de rôle `system`, et les entités qu'il contient partagent les jetons du reste de la conversation. L'instruction sur les jetons lui est ajoutée à la fin, et le tout repart vers le fournisseur dans le champ `system`.

Les appels d'outils au format OpenAI sont couverts eux aussi. Leurs arguments se trouvent dans `tool_calls[].function.arguments`, en dehors du contenu du message, sous la forme d'un document JSON encodé dans une chaîne. Le nœud le décode, remplace ses valeurs textuelles, puis le réencode. L'`id` de l'appel, son `type` et le nom de la fonction sont préservés, comme pour un `tool_use`.

Le mode strict ne sert qu'à refuser. Avec `verification_on_leak` à `block`, une fuite détectée après pseudonymisation fait refuser la requête, et l'événement `sensitive-data.leak` le signale. Avec `allow`, il équivaut à l'observation, c'est-à-dire que la fuite est signalée et la requête part pseudonymisée. Dans les deux cas, l'événement `sensitive-data.leak` est émis une fois par requête, et son attribut `action` dit ce qu'il est advenu de la requête. En observation, il compte une fuite par valeur distincte ; quand la requête est bloquée, il compte les occurrences du contenu refusé, go-anon ne rendant pas ce contenu avec l'erreur. Il faisait auparavant partir la requête **entière** en clair, moins protégée qu'en observation.

Le mode strict ne couvre que les fuites trouvées **après** la pseudonymisation. `on_failure` décide de ce qui se passe quand elle n'a pas pu se faire : modèle indisponible (téléchargement impossible ou interrompu), moteur `indecis` saturé, requête ou configuration du nœud illisible, échec sur un contenu.

- Avec `block`, la requête est refusée et rien ne part au fournisseur, même si un seul contenu a échoué. Le message de refus donne le motif sans citer de contenu. L'événement `plugin.pseudonymizer.request.blocked` ajoute l'erreur technique.
- Avec `allow`, ce qui n'a pas pu être pseudonymisé part en clair, et l'événement `plugin.pseudonymizer.passthrough` le signale après coup.

Un nœud ajouté depuis l'éditeur démarre avec `block`. Un pipeline importé garde les réglages de son fichier. Un nœud enregistré sans ce réglage suit sa conduite en cas de fuite : `block` s'il refuse une requête sur fuite, `allow` sinon. Une configuration illisible fait refuser la requête, sauf si elle porte encore `"on_failure": "allow"`.

`on_failure` ne change rien aux contenus que le nœud transmet tels quels par conception, décrits plus haut (raisonnement signé, recherche web, types de bloc inconnus). Un fichier dont le texte n'a pas pu être pseudonymisé n'est jamais transmis, quel que soit le réglage : une pièce jointe suit `unsupported_attachments`, un fichier renvoyé par un outil est remplacé par une note.

Trois limites à connaître. Le champ `function_call`, l'ancêtre déprécié de `tool_calls` que quelques clients anciens émettent encore, n'est pas traité, et ses arguments partent tels quels. Comme une conversation agentique fait presque toujours remplacer quelque chose, ces échanges perdent le streaming. La réponse n'est renvoyée qu'une fois complète. Enfin, `builtin_secret_patterns` caviarde par défaut les secrets détectés (clé API, jeton…) sans conserver de correspondance réversible. Si un agent lit un fichier contenant un secret puis le réécrit, le marqueur de caviardage se retrouve dans le fichier à la place de la valeur d'origine, qui est définitivement perdue.

Activez `reversible_secrets` sur le modèle virtuel concerné si des agents doivent pouvoir modifier des fichiers contenant des identifiants réels. Un secret reçoit alors un jeton comme toute autre entité (`⟦API_KEY_1_a1b2c3⟧`), et la réponse le restitue, y compris dans les arguments d'un appel d'outil. L'agent qui réécrit le fichier y remet donc la valeur d'origine.

- **Ce qui ne change pas.** Le fournisseur ne voit toujours pas le secret, et l'événement `sensitive-data.detected` n'en porte pas la valeur.
- **Ce qui change.** La valeur du secret reste dans la correspondance de la requête, en mémoire, le temps de la requête. Si le modèle recopie le jeton dans sa réponse, le client reçoit le secret en clair. Deux occurrences d'un même secret partagent aussi un jeton, ce qui les relie aux yeux du fournisseur.
- **Sous la stratégie `redact`,** le réglage n'a pas d'effet : un secret y est caviardé comme le reste.

L'écran du plugin suit l'ordre des décisions : le moteur et la langue des messages, ce qui est masqué (chaque type a sa case, ce qui permet par exemple de masquer les personnes et de laisser les lieux lisibles), le remplacement (avec la clé HMAC de la stratégie `hash`, enregistrée à part dans les secrets du nœud), la conduite en cas de fuite, puis les pièces jointes. Les réglages fins (confiance minimale, limites par passage, SIREN contextuel, prénoms et fusion du moteur `crf`, stockage des modèles) sont repliés sous « Réglages avancés ». Les champs propres à un moteur ou à une stratégie suivent le choix fait sur la page, avant même l'enregistrement. Les valeurs par défaut conviennent à un déploiement français.
