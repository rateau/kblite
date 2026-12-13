# kblite

Une base de connaissances pour les humains et les agents, dans un seul binaire (`kb`).

- Les fiches sont des fichiers Markdown dans `docs/` : lisibles, éditables, versionnables dans Git.
- Un agent (n'importe quel LLM compatible OpenAI) transforme du texte brut — tickets, notes, pages — en fiches, écarte les doublons, prépare les fusions et pose des questions quand une information manque.
- Rien n'est publié par l'agent sans validation humaine : ses propositions attendent dans `inbox/`.
- Des mémoires : des notes courtes, un fait chacune, que vous ou vos agents enregistrez directement et qui se cherchent comme le reste.
- Recherche hybride : par mots-clés (BM25, insensible aux accents) et par le sens. « Quand joindre l'assistance ? » trouve la fiche sur les horaires du support sans un seul mot en commun. Le sens se calcule dans le binaire, sans service externe ni GPU, ou par l'API de votre choix.
- Posez une question, recevez la meilleure réponse : rédigée uniquement à partir de vos fiches, avec ses sources, ou « la base ne contient pas la réponse » plutôt qu'une invention.
- Quatre façades sur le même cœur : CLI, API REST, serveur MCP, petite interface web.
- Un serveur peut héberger des milliers de bases, une par client, séparées en tout : dossier, index, token et clé de chiffrement.
- Chiffrement au repos en option : index et fichiers chiffrés, clés enveloppées en post-quantique (ML-KEM-768 + X25519), partage et rotation des clés.

Go pur, sans cgo : `go build` donne un binaire statique qui tourne tel quel sur Linux, macOS et Windows, et la cross-compilation se fait en une ligne (`GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o kb ./cmd/kb`).

## Démarrer

Go 1.26 ou plus récent.

```sh
git clone https://github.com/rateau/kblite && cd kblite
go mod tidy
CGO_ENABLED=0 go build -o kb ./cmd/kb

mkdir ma-base && cd ma-base
kb init
kb ask comment ajouter une fiche
kb serve            # http://127.0.0.1:8080
```

Sans aucun modèle configuré, tout fonctionne sauf l'agent et la recherche par le sens : recherche par mots-clés, lecture, et ajout de fiches à la main dans `docs/` (puis `kb resync`, ou attendre 10 s si `kb serve` ou `kb mcp` tourne).

## Configurer l'agent et la recherche par le sens

`kb.json`, créé par `kb init` :

```json
{
  "id": "k7m2-9qdx-h4fn",
  "listen": "127.0.0.1:8080",
  "token": "",
  "llm": {
    "base_url": "https://api.openai.com/v1",
    "api_key": "",
    "model": ""
  },
  "embed": {
    "base_url": "",
    "api_key": "",
    "model": ""
  }
}
```

`id` identifie la base. `kb init` le tire au hasard ; il ne sert à rien en local, mais c'est l'adresse de la base en version hébergée (voir plus bas), et il la suit quand on passe de l'une à l'autre.

`llm` sert à l'agent, `embed` à la recherche par le sens. Les deux sont indépendants : on peut activer l'un sans l'autre. `embed.base_url` et `embed.api_key` reprennent ceux de `llm` s'ils sont vides, il suffit donc souvent de renseigner `embed.model`.

Tout fournisseur compatible OpenAI convient, par exemple Mistral (hébergé dans l'UE) : `"base_url": "https://api.mistral.ai/v1"` avec un modèle Mistral, ou votre propre serveur vLLM. L'agent n'utilise que `/chat/completions` avec une sortie JSON, la recherche par le sens que `/embeddings`.

### Recherche par le sens, sans service externe

```sh
kb model pull                      # une fois : ~500 Mo, dans ~/.cache/kblite/models
```

puis dans `kb.json` : `"embed": {"model": "local"}`.

Le binaire calcule alors lui-même les vecteurs, avec [potion-multilingual-128M](https://huggingface.co/minishlab/potion-multilingual-128M) (MinishLab, licence MIT) : 101 langues, 256 dimensions, distillé de BAAI/bge-m3. C'est un modèle statique : chaque token a son vecteur, celui d'un texte est leur moyenne. Une fiche de 500 caractères s'encode en moins d'un dixième de milliseconde sur un cœur, sans GPU ni réseau, et le fichier du modèle est projeté en mémoire : seules les lignes des tokens rencontrés sont lues.

Contrepartie : un modèle statique ne lit pas l'ordre des mots. Sa qualité est un cran sous celle d'un modèle transformer servi par une API (selon ses auteurs, environ 91 % de LaBSE sur le banc multilingue MMTEB). La recherche hybride compense en partie : les mots-clés restent là pour les termes exacts.

Autres modèles Model2Vec : `kb model pull auteur/nom` puis `"model": "local:auteur/nom"`, ou `"model": "local:/chemin/du/dossier"`. `KB_MODELS_DIR` change le dossier des modèles, `HF_ENDPOINT` pointe vers un miroir de Hugging Face, `HF_TOKEN` donne accès à un modèle privé. En mode hébergé, toutes les bases partagent le même modèle chargé une fois.

Le découpage en tokens (tokenizer.json de Hugging Face : WordPiece et Unigram, normalisations BERT et SentencePiece) est réécrit en Go et vérifié contre la bibliothèque de référence : mêmes tokens et mêmes vecteurs à 10⁻⁵ près, sur des textes choisis pour piéger (accents, ponctuation, emoji composés, chinois, japonais, coréen, caractères de contrôle, pleine chasse, tokens spéciaux écrits en clair, textes de plusieurs milliers de mots). Les tokenizers BPE ne sont pas pris en charge : un tel modèle est refusé au chargement plutôt que mal découpé.

### Par un service


Pour ne pas écrire de secret dans le fichier, les variables d'environnement l'emportent : `KB_LLM_API_KEY`, `KB_LLM_MODEL`, `KB_LLM_BASE_URL`, `KB_EMBED_API_KEY`, `KB_EMBED_MODEL`, `KB_EMBED_BASE_URL`, `KB_TOKEN`.

`token` protège l'API, le MCP HTTP et l'interface web. `kb serve` refuse d'écouter ailleurs qu'en local sans token.

## Format d'une fiche

```markdown
---
title: Comment résilier mon abonnement ?
aliases: [annuler mon contrat, mettre fin à l'abonnement]
tags: [facturation]
lang: fr
product: talk
---

Depuis l'espace client, rubrique Abonnement, ou par courrier avec un préavis d'un mois.
```

Une fiche répond à une question. `title` est la question telle qu'on la pose, `aliases` les autres façons de la poser : c'est ce qui permet à une recherche par mots-clés de trouver la fiche même formulée autrement. Le frontmatter n'accepte que `clé: valeur` et `clé: [a, b]` ; les clés inconnues sont conservées.

`kb.db` n'est qu'un index : on peut le supprimer, il se reconstruit.

## CLI

```
kb init                      crée une base
kb resync                    réindexe docs/
kb add <fichier|url|->       confie du texte brut à l'agent  (-source "ticket 4821")
kb ask <question>            la meilleure réponse, avec ses sources  (-lang, -product, -tag, -json)
kb search <mots>             (-lang, -product, -tag, -n)
kb show <id>
kb remember <texte|->        enregistre une mémoire  (-title, -tags a,b)
kb analyze                   recalcule la carte des sujets et les trous
kb gaps                      liste les trous de la dernière analyse
kb inbox                     liste les propositions
kb inbox show <id>
kb inbox approve <id>        (-answer "…" pour une question, -body fichier pour corriger le texte)
kb inbox reject <id>
kb serve                     web + API + MCP HTTP
kb mcp                       MCP sur stdio

kb init -encrypt             crée une base chiffrée
kb encrypt                   chiffre une base existante
kb keys                      liste les destinataires
kb keys new | public         crée une identité | affiche sa clé publique
kb keys add <kbpub1…>        donne l'accès  (-label nom)
kb keys remove <empreinte>   retire l'accès
kb keys rotate               nouvelle clé de données, tout est rechiffré
kb export <dossier>          copie en clair, noms lisibles

kb host create               crée la base d'un client  (-dir, -domain, -recipient kbpub1…)
kb host serve                sert toutes les bases du dossier  (-dir, -domain, -listen)
kb host list                 liste les bases
```

`-root dossier` (ou `KB_ROOT`) désigne la base, sinon le dossier courant.

## API REST

| Méthode | Chemin | |
|---|---|---|
| POST | `/api/ask` `{"question", "lang", "product", "tag", "kind"}` | la meilleure réponse, avec ses sources (aussi en `GET /api/ask?q=`) |
| GET | `/api/search?q=&lang=&product=&tag=&kind=&limit=` | recherche (enregistrée sauf avec `log=0`) |
| GET | `/api/docs` · `/api/docs/{id}` | liste, fiche |
| POST | `/api/add` `{"text": "...", "source": "..."}` | analyse par l'agent |
| GET | `/api/inbox` | propositions |
| POST | `/api/inbox/{id}/approve` `{"title", "body", "answer", "tags", "aliases"}` | publier, avec corrections éventuelles |
| POST | `/api/inbox/{id}/reject` | rejeter |
| POST | `/api/resync` | réindexer |
| POST | `/api/docs` `{"title", "body", "tags", "aliases"}` | publier directement une fiche |
| POST | `/api/memories` `{"text", "title", "tags"}` | enregistrer une mémoire |
| GET | `/api/files` · `/api/files/{id}` | fichiers de `docs/`, contenu brut en-tête compris |
| PUT | `/api/files/{id}` `{"content"}` | remplacer le contenu brut d'un fichier |
| DELETE | `/api/files/{id}` | supprimer un fichier |
| GET | `/api/map` | dernière analyse : sujets, demande, trous |
| POST | `/api/analyze` | recalculer l'analyse |
| POST | `/api/gaps/dismiss` `{"key"}` | écarter un trou |
| GET | `/api/facets` | langues, produits et tags utilisés (pour les filtres) |

Avec un token : en-tête `Authorization: Bearer <token>`.

## Interface web

`kb serve` sert une interface pensée pour vider la file de validation vite : la file à gauche, une proposition à la fois à droite.

- Une mise à jour s'affiche en différences au mot près : ajouts surlignés, retraits barrés.
- Titre, texte, tags et autres formulations se corrigent avant de publier.
- Une question de l'agent se publie avec votre réponse, qui devient une fiche.
- Au clavier : `j` / `k` pour passer d'une proposition à l'autre, `p` pour publier, `r` deux fois pour rejeter, `e` pour modifier le texte, `⌘ Entrée` pour publier depuis un champ, `/` pour chercher, `?` pour l'aide.

L'onglet Fichiers lit directement les fichiers de `docs/` : fiches et mémoires, rendues ou en brut avec leur en-tête. On y corrige un fichier dans un champ texte, on le supprime (deux clics, c'est définitif), et on crée une fiche ou une mémoire, publiée aussitôt puisque c'est un humain qui l'écrit.

Dans l'onglet Rechercher, les fiches s'affichent pendant la frappe ; `Entrée` demande la réponse rédigée, avec ses sources cliquables. L'onglet filtre par langue, produit et tag ; l'onglet Ajouter envoie un texte brut à l'agent. Le tout tient dans un seul fichier HTML embarqué dans le binaire, sans build ni dépendance.

## MCP

Outils : `ask`, `search`, `get`, `list`, `propose`, `remember`, `topics` et `gaps`.

- `ask` renvoie la meilleure réponse et ses sources ; `found` est faux quand la base n'a pas la réponse. `search` renvoie les fiches, pour que l'agent les lise lui-même.
- `propose` ajoute une fiche : elle passe par la détection de doublons, puis par la validation humaine. Avec `"agents_publish": true` dans `kb.json`, une fiche nouvelle est publiée directement ; une mise à jour d'une fiche existante attend toujours la relecture.
- `remember` enregistre une mémoire, tout de suite et sans validation. Un texte identique à une mémoire existante n'est pas dupliqué.
- `search` et `list` acceptent `kind` : `doc` pour les fiches, `memory` pour les mémoires.

Claude Desktop, Cursor et la plupart des clients, en local :

```json
{
  "mcpServers": {
    "kb": { "command": "/usr/local/bin/kb", "args": ["-root", "/chemin/vers/ma-base", "mcp"] }
  }
}
```

Pour une base partagée, `kb serve` expose le MCP en HTTP sur `/mcp`, avec le token en en-tête `Authorization`.

## Carte des sujets et trous

L'onglet Carte montre de quoi parle la base et ce qui lui manque.

- **Les sujets** : les fiches sont regroupées par le sens (k-means sur leurs vecteurs), en une douzaine de thèmes au plus, eux-mêmes découpés en sous-sujets à partir de 8 fiches. Le modèle nomme chaque groupe ; le nom reste en cache tant que le groupe garde les mêmes fiches. Sans modèle d'embeddings, les sujets sont simplement les tags. Les mémoires n'entrent pas dans la carte.
- **La treemap** : la taille d'une case suit la demande, c'est-à-dire les recherches des 30 derniers jours rattachées au sujet (ou le nombre de fiches, au choix). La couleur suit la couverture : orange quand une bonne part de ces recherches n'a pas trouvé de réponse.
- **Les trous** : recherches fréquentes sans bonne réponse, regroupées par le sens ; questions de l'agent sans réponse depuis plus d'une semaine ; sujets très demandés mais mal couverts. Chaque trou mène à « Écrire la fiche » (titre prérempli) ou peut être écarté pour de bon.

Une recherche compte comme « sans bonne réponse » quand aucune fiche n'en est assez proche par le sens (`analysis.gap_threshold`, 0,5 par défaut). Ce seuil dépend du modèle d'embeddings : à ajuster en regardant les trous remontés.

La demande vient du journal des recherches : ce qui est cherché via l'API, le MCP et l'interface (seule la recherche sur laquelle on s'arrête est gardée, pas chaque frappe), plus les questions que l'agent tire des tickets ajoutés. Seul le texte est conservé, sans identité, et purgé après 90 jours. Réglages dans `kb.json` :

```json
"analysis": { "log_queries": true, "retention_days": 90, "nightly_hour": 3, "gap_threshold": 0.5 }
```

La carte se recalcule chaque nuit à `nightly_hour` (heure locale, -1 pour désactiver) dans `kb serve` et `kb mcp`, à la demande avec le bouton Recalculer ou `kb analyze`, et dès le premier démarrage. `kb gaps` liste les trous ; les agents y ont accès par les outils MCP `topics` et `gaps`.

## Comment marche la recherche

Deux classements sont calculés puis fusionnés par RRF (reciprocal rank fusion) : BM25 sur le titre, les reformulations, les tags et le corps (dans cet ordre d'importance), et la similarité cosinus entre la question et chaque fiche. Une fiche bien placée dans les deux remonte en tête. Chaque résultat indique comment il a été trouvé (`match` : `keyword`, `semantic` ou `both`) et, pour le sens, sa similarité.

Les vecteurs sont calculés une fois par fiche et recalculés seulement quand elle change ; changer de modèle les recalcule tous. Ils sont stockés dans `kb.db` et gardés en mémoire.

En mémoire, les vecteurs sont compressés en int8 : un octet par dimension au lieu de quatre, soit 79 Mo au lieu de 307 pour 50 000 fiches en 1 536 dimensions, et les similarités sont calculées sur ces codes. L'erreur est de 0,001 à 0,003 sur la similarité ; ce qu'elle fait perdre, ce sont des quasi-égalités. `kb.db` garde les vecteurs en pleine précision : l'analyse des sujets les utilise, et rien n'est perdu si l'on change d'avis. Relire les meilleurs candidats en pleine précision pour les noter exactement a été essayé et abandonné : à 50 000 fiches, 10 ms de plus par recherche pour départager ces seules quasi-égalités.

Jusqu'à 50 000 vecteurs, la requête est comparée à tous : recherche exacte. Au-delà, un graphe HNSW prend le relais, sans rien à configurer :

- il est construit en arrière-plan par `kb serve` et `kb mcp` (la recherche reste exacte pendant ce temps), ou tout de suite par `kb resync` ;
- il est enregistré dans `kb.db`, donc chiffré avec elle, et relu au lancement suivant au lieu d'être reconstruit ;
- les fiches ajoutées ou modifiées y entrent une à une ; quand les suppressions dépassent le quart des fiches, il est reconstruit en arrière-plan, et la routine de nuit le fait aussi ;
- les similarités renvoyées sont exactes, seul le rappel est approché ;
- avec un filtre (langue, produit, tag), la recherche est exacte sur les fiches retenues tant que c'est moins cher que de parcourir le graphe en contournant les autres.

Mesuré sur 2 cœurs, 50 000 vecteurs synthétiques en grappes de 1 536 dimensions (la taille d'`text-embedding-3-small`), rappel compté contre le vrai classement en pleine précision :

| | exacte (int8) | HNSW (int8) |
|---|---|---|
| recherche, 50 résultats | 46 ms | 2 ms |
| avec un filtre qui garde 10 % des fiches | 5 ms | 7 ms (passe en exacte) |
| rappel des 10 / 50 premiers | 99,5 % / 99,8 % | 99,0 % / 99,2 % |
| mémoire des vecteurs | 79 Mo | 79 Mo + 8 Mo de graphe |
| construction | — | 29 s (deux fois moins sur 4 cœurs) |

En float32, sans compression, les mêmes recherches prenaient 90 ms et 9 ms, pour 307 Mo : moins de mémoire lue, c'est aussi plus rapide.

Le graphe s'ajoute aux vecteurs compressés : comptez 1,5 Ko par fiche en 1 536 dimensions (0,25 Ko avec le modèle local), plus environ 170 octets de graphe. `KB_HNSW_MIN` change le seuil (0 : jamais de graphe). `KB_BENCH_N=50000 go test -run Scale -v -timeout 30m ./internal/kb` refait la mesure.

Si le service d'embeddings ne répond pas, la recherche continue en mots-clés seuls.

## Comment l'agent dédoublonne

C'est la recherche qui repère les doublons potentiels, pas le LLM : pour chaque fiche proposée, les 3 fiches les plus proches (mots-clés et sens) sont envoyées au modèle, qui tranche entre *nouvelle*, *doublon* (rien n'est écrit) et *fusion* (il rédige la version fusionnée). Un seul appel par fiche, et aucun appel quand rien ne ressemble.

## Poser une question

```sh
kb ask "Quel préavis pour résilier ?"
```

`kb ask` (et `POST /api/ask`, l'outil MCP `ask`, la touche Entrée dans l'interface) cherche les 8 fiches les plus pertinentes, par mots-clés et par le sens, et les donne au modèle avec une consigne stricte :

- répondre dans la langue de la question, uniquement avec ce que disent les fiches ;
- citer chaque source, par l'identifiant de la fiche entre crochets ;
- signaler une contradiction entre fiches, ou ce qui manque ;
- dire que la base ne contient pas la réponse plutôt que d'inventer.

Une question sans réponse compte comme une recherche sans bonne réponse : elle apparaît dans la carte des sujets et les trous, pour qu'on écrive la fiche qui manque.

Sans modèle configuré, ou s'il ne répond pas, `ask` renvoie la fiche la plus pertinente, avec un avertissement dans le second cas.

## Héberger plusieurs clients

Un seul serveur, une base par client :

```sh
kb host create -dir /srv/kblite -domain kblite.ai
# Base k7m2-9qdx-h4fn créée dans /srv/kblite/k7m2-9qdx-h4fn
# Adresse : https://k7m2-9qdx-h4fn.kblite.ai
# Token   : kbt_…

kb host serve -dir /srv/kblite -domain kblite.ai -listen 127.0.0.1:8080
```

Placez devant un proxy inverse avec un certificat générique `*.kblite.ai` (Caddy le fait seul). Chaque base a l'interface sur `/`, l'API sur `/api` et le MCP sur `/mcp`.

La séparation entre clients ne repose pas sur des filtres dans une base commune, mais sur des bases distinctes :

- chaque client a son dossier, ses fichiers et son propre `kb.db` : aucune table partagée ;
- une requête n'atteint que la base de son sous-domaine, et seulement avec le token de cette base. Un sous-domaine inconnu ou mal formé reçoit une 404 ;
- chaque base est chiffrée avec sa propre clé de données, enveloppée pour l'identité du serveur. Avec `-recipient kbpub1…`, elle l'est aussi pour le client, qui peut alors ouvrir et récupérer sa base lui-même, sans le serveur ;
- les réglages du modèle (`KB_LLM_*`, `KB_EMBED_*`) viennent de l'environnement du serveur et ne sont jamais recopiés dans les bases. `KB_TOKEN`, qui donnerait le même token à tous, est refusé.

Les bases s'ouvrent à la première requête et se referment après 10 minutes sans activité (au plus 200 ouvertes à la fois) : un serveur en héberge des milliers en n'en gardant que quelques-unes en mémoire.

Un sous-domaine par base les isole aussi dans le navigateur : le token de l'une n'est pas visible depuis l'autre.

L'identifiant fait 12 caractères en base32 de Crockford, en minuscules et sans i, l, o ni u, groupés par quatre : 60 bits aléatoires, contre 36 caractères pour un UUID4. Il se dicte : `ParseBaseID` accepte les majuscules, les espaces, l'absence de tirets, et lit o comme 0, i et l comme 1. L'identifiant n'est pas un secret : l'accès passe toujours par le token.

## Chiffrement

```sh
kb init -encrypt            # base neuve
kb encrypt                  # ou base existante : migration sur place, reprise si interrompue
```

Ce que ça protège : un disque, une sauvegarde ou un dépôt Git qui fuit. Sans identité, `docs/`, `inbox/` et `kb.db` sont illisibles, noms de fichiers compris. Ce que ça ne protège pas : une machine compromise pendant que `kb serve` tourne, puisque le serveur a les clés en mémoire pour répondre.

### Ce qui est chiffré

- `kb.db`, page par page (Adiantum, 4 Kio), avec une somme de contrôle par page : un octet modifié donne une erreur, pas une donnée fausse.
- Chaque fiche, mémoire et proposition en AES-256-GCM, sous un nom opaque (`docs/wwf9mnx8ktr6.md`). Les mémoires gardent leur date dans le nom, les propositions leur horodatage : l'ordre reste lisible, pas le contenu.
- Les clés de données dans `kb.keys`, enveloppées pour chaque destinataire en HPKE X-Wing (ML-KEM-768 + X25519, HKDF-SHA256, AES-256-GCM), le `crypto/hpke` de la bibliothèque standard Go. Aucun algorithme maison. Le post-quantique protège contre « on stocke aujourd'hui, on déchiffre dans dix ans » ; X25519 tient si ML-KEM tombe.

`kb.json` reste en clair : il ne contient que la configuration et, si vous les y mettez, les clés d'API (préférez les variables d'environnement).

### Identités

Une identité est une clé privée `kbsec1…` ; sa clé publique `kbpub1…` se partage librement. `kb init -encrypt` en crée une s'il n'en trouve pas, dans `~/.config/kb/identity.key` (un fichier par utilisateur, hors de toute base, en 0600). **Sans ce fichier, la base est perdue** : sauvegardez-le ailleurs, dans un gestionnaire de mots de passe par exemple.

Une base chiffrée s'ouvre avec la première identité qui convient parmi :

1. `KB_IDENTITY_KEY` : la clé `kbsec1…` elle-même, pour un conteneur ou un secret de CI ;
2. `KB_IDENTITY` : un ou plusieurs fichiers d'identité, séparés par `:` (`;` sous Windows) ;
3. `~/.config/kb/identity.key`.

### Partager, retirer, tourner

```sh
kb keys new -o alice.key          # chez Alice : affiche sa clé publique
kb keys add kbpub1… -label alice  # chez vous : Alice peut ouvrir la base
kb keys remove 5e2ee97b3c23527b   # Alice ne recevra plus les clés futures
kb keys rotate                    # nouvelle clé de données, tout est rechiffré
```

Retirer un destinataire ne suffit pas s'il a déjà ouvert la base : il a pu garder la clé de données. `kb keys rotate` en tire une nouvelle, rechiffre fichiers et index, et oublie l'ancienne. Une rotation interrompue reprend où elle s'était arrêtée.

### Ce qu'il faut savoir

- Le fournisseur du LLM et des embeddings voit le texte qu'on lui envoie. Pour que rien ne sorte, pointez `llm` et `embed` sur un serveur à vous.
- Un attaquant qui peut écrire sur le disque peut remettre une ancienne version d'un fichier ou d'une page de l'index : ce retour en arrière n'est pas détecté.
- `kb encrypt` supprime les fichiers en clair, mais un SSD ou un système de fichiers journalisé peut en garder des traces, et l'historique Git les contient : pour une base déjà versionnée, repartez d'un dépôt neuf.
- Git ne voit plus que des binaires : plus de diffs lisibles. `kb export` produit une copie en clair quand il en faut une.
- Coût : nul en pratique. Sur 3 000 fiches, indexation, ouverture et recherche prennent le même temps chiffré ou non.
- Le gestionnaire de fichiers de l'interface web et le MCP fonctionnent à l'identique ; un fichier déposé en clair dans `docs/` est chiffré au prochain resync.

## Organisation du code

```
cmd/kb/                 CLI (point d'entrée unique)
internal/kb/            cœur : fiches, index SQLite FTS5, inbox, dédoublonnage
internal/agent/         client LLM compatible OpenAI et prompts de l'agent
internal/server/        API REST, MCP (stdio et HTTP), interface web embarquée
internal/config/        kb.json et variables d'environnement
internal/vault/         identités, trousseau kb.keys, chiffrement des fichiers
internal/hnsw/          graphe HNSW : construction parallèle, recherche filtrée, sérialisation
internal/quant/         vecteurs compressés en int8
internal/embed/         embeddings locaux : modèles Model2Vec, tokenizer.json, téléchargement
internal/host/          hébergement de plusieurs bases, une par sous-domaine
```

Le driver SQLite (ncruces/go-sqlite3, Go pur, extension FTS5 activée) est isolé dans `internal/kb/driver.go`.

`go test ./...` couvre les embeddings locaux (tokens et vecteurs identiques à la bibliothèque de référence sur six tokenizers, dont deux de type SentencePiece produits par l'outil officiel ; téléchargement), la compression int8 (erreur et rappel mesurés contre la pleine précision), le format des fiches, la sécurité des chemins, la recherche sans accents, la recherche hybride (sens seul, mots et sens, filtres, mises à jour, panne du service d'embeddings) le parcours complet de l'agent (fusion, doublon, question, nouvelle fiche) contre un faux LLM, la réponse rédigée (citations, absence de réponse, panne du modèle), l'isolation entre clients hébergés (fiches, tokens, sous-domaines détournés, clés, accès concurrents), l'index HNSW (rappel mesuré sur données en grappes, y compris un cas dur et avec filtre ; bascule, mises à jour incrémentales, relecture, compaction, graphe corrompu, sous `-race`), et le chiffrement : rien de lisible sur le disque, base fermée sans la bonne identité, détection d'un fichier ou d'une page d'index modifiés, migration, partage, rotation (y compris interrompue) et export.

## Limites de cette version

- La recherche par le sens passe par un service d'embeddings (API ou serveur local). Des embeddings calculés dans le binaire lui-même, en Go pur sur CPU, restent à évaluer.
- Sans embeddings, pas de racinisation : « résilier » ne trouve pas « résiliation ». Les `aliases` écrits par l'agent compensent en partie.
- Une fiche est représentée par un seul vecteur : les fiches très longues sont tronquées à 6 000 caractères pour le calcul du sens (la recherche par mots-clés, elle, couvre tout le texte).
- Deux propositions de la même analyse ne sont pas comparées entre elles, seulement aux fiches publiées.
- Un seul token par base, pas de comptes utilisateurs ni de droits par personne.
- Le token est stocké en clair dans `kb.json` (fichier en 0600). Le remplacer par son empreinte est prévu.
- `ask` donne au modèle les 8 fiches les plus pertinentes, tronquées à 4 000 caractères chacune : une longue note n'est pas découpée en passages.
- L'interface rend un Markdown simple (titres, listes, gras, italique, code, liens) ; les tableaux et images ne sont pas rendus.
- Les agents ne peuvent ni modifier ni supprimer une mémoire : seul un humain le fait, depuis l'onglet Fichiers.
- Les mémoires ne sont pas dédoublonnées par le sens, seulement à texte identique.
- Le produit scalaire int8 est écrit en Go pur, sans instructions SIMD : il calcule moins vite que le float32 et ne gagne que sur la mémoire lue. Des noyaux SIMD (le paquet `simd/archsimd`, expérimental dans Go 1.26) le rendraient plusieurs fois plus rapide.
- Le modèle local est statique : il ne lit pas l'ordre des mots. Un modèle transformer en Go pur (meilleur, mais 100 fois plus lent par texte) reste à évaluer.
- Un graphe HNSW est construit par processus qui en a besoin : si `kb serve` et `kb mcp` démarrent ensemble sur une base qui vient de franchir le seuil, les deux le construisent. Le second enregistrement remplace le premier, sans autre conséquence.

## Licence

[PolyForm Noncommercial 1.0.0](LICENSE.md) : libre et gratuit pour tout usage non commercial (personnel, recherche, enseignement, associations, organismes publics). Tout usage commercial, dont l'usage en entreprise, l'hébergement pour des tiers ou l'intégration à un produit vendu, demande une licence commerciale : voir [COMMERCIAL.md](COMMERCIAL.md).
