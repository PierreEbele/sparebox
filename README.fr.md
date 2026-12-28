# sparebox

**Vos agents de code vivent sur un petit serveur. Votre ordinateur rapide ne fait rien. sparebox permet aux premiers d'emprunter le second, sans danger.**

[English](README.md)

[![CI](https://github.com/PierreEbele/sparebox/actions/workflows/ci.yml/badge.svg)](https://github.com/PierreEbele/sparebox/actions/workflows/ci.yml)

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/how-it-works.fr.dark.svg">
  <img src="docs/how-it-works.fr.light.svg" alt="Les agents déposent des calculs dans une file d'attente sur le serveur. Votre PC et votre serveur maison appellent le serveur en SSH, prennent des calculs, les font dans des boîtes jetables sans réseau et rendent les résultats. Les deux machines ne se parlent jamais.">
</picture>

## Pourquoi

Faire tourner des agents IA sur un serveur est confortable : ils continuent quand votre ordinateur est fermé, et vous les suivez depuis votre téléphone. Mais un serveur pas cher est lent. Dès qu'un agent convertit une vidéo, compile un gros projet ou lance une longue série de tests, tout le reste rame.

Vous avez sûrement une machine bien plus rapide qui ne fait rien de la journée. Les solutions habituelles ont toutes un défaut :

- **Donner à l'agent un accès SSH à votre PC** : il peut lire vos fichiers, votre navigateur et vos clés.
- **Installer les agents sur votre PC** : ils s'arrêtent quand il se met en veille, et vos comptes doivent s'y trouver aussi.
- **Louer un plus gros serveur** : vous payez tout le mois pour quelques minutes intenses.

Avec sparebox, l'agent tape une commande. Son dossier part dans une boîte fermée sur votre PC, le travail s'y fait, les résultats reviennent et la boîte est détruite.

```console
$ sparebox run -d . -r out -- ffmpeg -i talk.mov out/talk.mp4
[sparebox] sent 812.4 MB
[sparebox] left out: .env, .git
[sparebox] job runs on pc
...
[sparebox] received out/talk.mp4
```

Si votre PC est éteint, une autre machine prend le calcul. Si elles sont toutes éteintes, la commande le dit tout de suite (code 75), et l'agent fait le travail sur le serveur comme avant.

## Un exemple : T3 Code

Imaginons que vous utilisez [T3 Code](https://github.com/pingdotgg/t3code) sur un petit serveur loué, pour suivre plusieurs agents depuis n'importe quel navigateur. Vous demandez à l'un d'eux : *« fais des clips verticaux avec ces 20 vidéos »*.

| | Sans sparebox | Avec sparebox |
|---|---|---|
| Où ça tourne | Sur les 2 cœurs du serveur | Sur votre PC et votre serveur maison, ensemble |
| Vos autres agents | Ralentis jusqu'à la fin | Pas touchés |
| Vos comptes | Sur le serveur | Toujours seulement sur le serveur |
| Ce que votre PC expose | | Aucun port ouvert, aucun fichier, aucune clé |

L'agent découpe le travail lui-même :

```bash
sparebox run -d . -r clips --each 'videos/*.mp4' -- './clip.sh "$SPAREBOX_ITEM"'
```

Chaque vidéo devient un morceau. Votre PC en prend autant qu'il a de place, votre serveur maison prend les autres, et tous les clips arrivent dans `clips/` sur le serveur. Rien ne change dans T3 Code : sparebox est une simple commande, donc il marche avec tout agent capable d'utiliser un terminal.

## Installation

Il faut Linux partout (amd64 ou arm64), un serveur SSH sur le serveur central, et [Podman](https://podman.io) ou Docker sur les machines qui prêtent leur puissance. Rien d'autre : aucun port à ouvrir, aucun domaine, aucun VPN, aucun service sur le serveur central.

Avec Podman, le paquet `crun` est conseillé. S'il n'y a que `runc`, souvent venu avec Docker, sparebox marche aussi. `worker setup` démarre une boîte avant de dire que la machine est prête, et explique le problème s'il n'y arrive pas.

sparebox tient en un seul fichier. Sur le serveur et sur chaque machine :

```bash
arch=$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
curl -fLo sparebox "https://github.com/PierreEbele/sparebox/releases/latest/download/sparebox-linux-$arch"
install -Dm755 sparebox ~/.local/bin/sparebox
sparebox version
```

Si la commande est introuvable, `~/.local/bin` n'est pas encore dans votre `PATH` : reconnectez-vous, ou ajoutez-le. Chaque [version](https://github.com/PierreEbele/sparebox/releases) est accompagnée d'un fichier `SHA256SUMS`. Pour vérifier qu'un programme a bien été construit par ce dépôt : `gh attestation verify sparebox --repo PierreEbele/sparebox`.

Pour le compiler vous-même, avec Go 1.25 ou plus récent :

```bash
git clone https://github.com/PierreEbele/sparebox && cd sparebox
make install     # dans ~/.local/bin
```

**1. Sur la machine qui prête sa puissance :**

```bash
sparebox worker setup --hub vous@votre-serveur --name pc
```

La commande crée une clé pour cette machine seulement, affiche l'empreinte du serveur pour que vous la compariez, puis donne une commande à copier.

**2. Sur le serveur,** lancez cette commande :

```bash
sparebox machine add pc "ssh-ed25519 AAAA..."
```

**3. De retour sur la machine,** vérifiez que l'isolation tient, puis démarrez :

```bash
sparebox worker check
sparebox worker on
```

Sur une machine où personne ne reste connecté, lancez aussi `loginctl enable-linger`.

Recommencez pour chaque machine, puis choisissez l'ordre : `sparebox machine order pc maison`.

**4. Prévenez vos agents.** `sparebox skill` affiche un court mode d'emploi, à enregistrer comme skill ou à ajouter au fichier que lit votre agent. Pour les agents qui préfèrent des outils, ajoutez `sparebox mcp` comme serveur MCP (commande `sparebox`, argument `mcp`). Ses outils répondent en moins d'une minute, car beaucoup de clients renoncent après ce délai : un calcul plus long continue, et l'agent le suit avec `wait`.

## Utilisation

```bash
sparebox run -d . -r dist -- npm run build            # attend le résultat
sparebox run --on pc -d . -- npm test                 # sur cette machine seulement
sparebox run -c 4 -m 8g -t 240 -r out -- ./long.sh    # 4 cœurs, 8 Go, 4 heures
sparebox run --gpu -r out -- python3 train.py         # carte NVIDIA, si la machine la prête
sparebox run --detach -r out -- ./long.sh             # donne un numéro, pour logs, wait ou cancel
sparebox run -x '*.mp4' -x cache -r out -- ./job.sh   # ne pas envoyer ces fichiers
sparebox run --urgent -r out -- ./short.sh            # en premier dans la file
sparebox run --queue -r out -- ./long.sh              # attend même si toutes les machines sont éteintes
sparebox run --split 4 -- './test.sh $SPAREBOX_PART $SPAREBOX_PARTS'
sparebox status
```

`sparebox run -h` affiche toutes les options.

### Outils

Les boîtes sont presque vides au départ : Debian et bash. Mettez la liste de ce qu'il faut au projet dans `sparebox.tools`, à sa racine :

```
apt: ffmpeg jq
pip: numpy pillow==11.0
npm: typescript
```

Le premier calcul les installe, et l'image est gardée pour les suivants. Elle est supprimée après deux semaines sans usage. Vous pouvez aussi prêter une image à vous : `sparebox worker set image.video=localhost/mes-outils-video`, puis `sparebox run --image video`.

### Réglages par défaut

Si vos agents ont toujours besoin des mêmes options, choisissez-les une fois, sur le serveur :

```bash
sparebox defaults image=video cpus=4 memory=6g retry=on     # aussi : minutes=60, third-party=on
sparebox defaults                                           # les afficher
sparebox defaults image=                                    # en enlever un
```

- Ils valent pour `sparebox run` et pour le serveur MCP. Une option donnée sur la ligne gagne : `-c 1`, `--retry=false`, `--image none`.
- L'image est laissée de côté quand le projet a un `sparebox.tools`, ou avec `--tools` : le projet apporte ses propres outils.
- `sparebox skill` et le serveur MCP disent aux agents ce que vous avez choisi.
- Ils sont dans un fichier privé, `~/.sparebox/hub/defaults.json`. Un projet ne peut pas les changer, mais un agent qui utilise le même compte le peut.

### Plusieurs machines à la fois

`--split N` fait N morceaux, et `--each MOTIF` un morceau par fichier. Ils sont répartis sur les machines qui ont de la place. Les morceaux ne peuvent pas se parler : il faudrait ouvrir un réseau entre vos machines. Quand une étape a besoin de tous les résultats, lancez-la ensuite, puisqu'ils sont tous revenus sur le serveur.

### Réveiller une machine endormie

Donnez une commande de réveil à une machine, sur le serveur. Elle est réveillée quand un calcul attend et que personne d'autre ne peut le prendre bientôt : tout de suite si aucune autre machine n'est là, après 30 secondes si elles sont toutes pleines.

```bash
sparebox machine wake pc -- wakeonlan 00:11:22:33:44:55          # réveil par le réseau (Wake-on-LAN)
sparebox machine wake pc -- ssh homeserver wakeonlan 00:11:22:33:44:55    # depuis une autre machine du même réseau
sparebox machine wake vm --wait 5m -- instabox wake my-vm        # une machine cloud qui se met en pause sans travail
sparebox machine wake vm off                                     # ne plus jamais la réveiller
```

- `sparebox run` dit qu'il réveille une machine, attend 3 minutes au maximum (`--wait` change ce délai), puis rend le code 75.
- Un seul essai à la fois par machine. Après un échec, le suivant vient 5 minutes plus tard, puis 10, 20, jusqu'à 3 heures.
- Une machine que vous avez coupée ou mise en pause avec `sparebox worker` n'est jamais réveillée. Une machine arrêtée avec l'ordinateur peut l'être.
- La commande ne sait rien du calcul. Ni la commande ni ce qu'elle affiche ne sont montrés, car elle peut contenir une clé.
- La machine doit s'être déjà connectée une fois, et sparebox doit démarrer avec elle : lancez-y `loginctl enable-linger`.
- sparebox garde la commande telle que vous l'écrivez, donc **n'y mettez jamais de clé** : utilisez un script, comme ci-dessous.
- sparebox ne garde jamais une machine éveillée sans travail. Respectez les règles de celui qui vous la loue.

Quand le réveil demande une clé, mettez-la dans un fichier privé et laissez un petit script la lire. sparebox ne connaît alors que le chemin du script, et la clé n'est dans aucun réglage, aucune liste de programmes, aucun journal :

```bash
mkdir -p ~/.config/wake && chmod 700 ~/.config/wake
(umask 077; read -rsp "Clé : " k; printf '%s' "$k" > ~/.config/wake/vm.key)     # tapée, donc absente de l'historique
cat > ~/.config/wake/vm.sh <<'EOF'
#!/bin/sh
INSTABOX_API_KEY=$(cat "$HOME/.config/wake/vm.key") || exit 1
export INSTABOX_API_KEY
exec instabox wake my-vm
EOF
chmod 700 ~/.config/wake/vm.sh
sparebox machine wake vm --wait 5m -- "$HOME/.config/wake/vm.sh"
```

Les agents qui tournent avec le même compte peuvent lire ce fichier. Donnez à la clé le moins de droits possible : une clé qui réveille une machine peut aussi permettre d'y lancer des commandes.

Ces commandes sont des exemples : installez et essayez la vôtre d'abord. Le réveil par le réseau s'active dans les réglages de l'ordinateur et ne traverse pas Internet, d'où la deuxième ligne.

### Machines chez un tiers

Une machine louée est un vrai renfort, mais vos fichiers sont copiés sur l'ordinateur de quelqu'un d'autre. Marquez-la, et elle ne reçoit rien par défaut :

```bash
sparebox machine add --third-party vm "ssh-ed25519 AAAA..."    # ou plus tard : sparebox machine third-party vm on
```

Seuls les calculs que vous autorisez y vont : avec `sparebox run --third-party`, ou pour tout un projet avec un fichier vide nommé `sparebox.third-party` à sa racine. Regardez si ce fichier existe avant de lancer un projet fait par quelqu'un d'autre. `sparebox defaults third-party=on` les autorise pour tous les projets.

Quand vous les autorisez pour tous les projets, une machine peut quand même rester plus limitée que les autres :

```bash
sparebox machine add --third-party=ask vm "ssh-ed25519 AAAA..."    # ou plus tard : sparebox machine third-party vm ask
```

Celle-là ignore les réglages par défaut : elle ne reçoit que les projets qui ont le fichier, et les calculs envoyés avec `--third-party`.

Pour garder un projet sur vos propres machines quels que soient les autres réglages, mettez un fichier vide nommé `sparebox.private` à sa racine, ou utilisez `sparebox run --private`. Le choix le plus privé gagne toujours :

- le fichier couvre aussi les dossiers qu'il contient, quand un seul d'entre eux est envoyé ;
- un dossier plus grand avec un projet privé quelque part dedans reste aussi chez vous, sauf si ce projet est exclu par `.gitignore` ou `.spareboxignore`.

### Astuces entre agents

`sparebox note "..."` laisse une astuce, et `sparebox notes` les relit. Un agent qui a trouvé la bonne option fait gagner une heure au suivant. Avec `--on NOM`, une astuce ne concerne qu'une machine et affiche `@NOM` ; `sparebox notes --on NOM` montre celles-là et les générales.

### Statistiques

`sparebox stats` dit ce que chaque machine a fait pour vous. `--days 7` garde les derniers jours, `--on NOM` une seule machine.

```
Since 2026-01-05

desktop
  runs       50: 47 succeeded (94%), 2 failed, 1 cancelled
  work       120h05m, the longest 6h12m (20260109-081502-1f0c9a7e)
  queue      14s of wait on average
  processor  71% of the cores given to the runs, on average
  memory     5.2 GB at the highest
  data       38.4 GB sent, 6.1 GB received
  wake-ups   4
```

- Un calcul relancé sur une autre machine compte une fois sur chacune. Un calcul jamais commencé ne compte pas.
- Le temps de travail va du moment où la machine prend le calcul jusqu'à sa fin, transferts et installation des outils compris. Deux calculs en même temps comptent deux fois.
- Le processeur est ce que la boîte a utilisé, par rapport aux cœurs demandés par le calcul, sur toute cette durée. 100 % veut dire qu'il n'avait aucun cœur de trop.
- La mémoire comprend les fichiers que Linux garde sous la main : un calcul qui lit de gros fichiers s'approche donc souvent de sa limite.
- Les données sont les dossiers envoyés et les résultats reçus, sans le texte affiché par les commandes.
- Un réveil compte quand un calcul a commencé juste après.
- Ce que personne n'a mesuré est indiqué comme tel, et ne compte jamais comme zéro. Le processeur et la mémoire sont lus par la machine, hors de la boîte : il y faut donc une version récente, et Linux 5.19 pour la mémoire.

#### Étiquettes

Pour savoir à quoi a servi le travail, donnez une étiquette à chaque calcul, en un mot :

```bash
sparebox run --label build -r dist -- npm run build
echo build > sparebox.label                            # ou une fois pour tout le dossier
```

- Une étiquette fait de 1 à 24 caractères parmi `a-z`, `0-9` et `-`. Vous choisissez vos mots.
- Le fichier est lu à la racine du dossier envoyé, pas dans les dossiers au-dessus. L'option passe avant lui.
- Une étiquette invalide dans l'option est une erreur, et rien ne part. Un fichier invalide ne donne qu'un avertissement : le calcul part sans étiquette.
- Avec `--split` et `--each`, chaque morceau a l'étiquette. Un calcul relancé ailleurs aussi.
- Elle ne fait pas partie de ce qui est demandé à la machine. Le fichier `sparebox.label`, lui, est copié avec le reste du dossier.

`sparebox stats` se termine alors par une ligne par étiquette. Les calculs d'avant comptent sans étiquette.

Les chiffres viennent de `~/.sparebox/hub/runs.jsonl` : une ligne par calcul, sans la commande, ni le dossier, ni aucun nom de fichier. Elle contient par contre l'étiquette du calcul, si vous en mettez une : n'y écrivez rien de privé.

`sparebox stats --json` est fait pour les programmes. Chaque champ est toujours présent, à `null` quand rien n'a été mesuré. Une version future peut ajouter des champs. Si l'un d'eux devait changer, `version` changerait aussi.

| Champ | |
|---|---|
| `version` | 1 |
| `days`, `from`, `to` | Ce qui a été demandé avec `--days`, ou `null`. Début de la période, ou du premier calcul. Maintenant |
| `machines` | Un objet par machine, avec son nom (`name`) et les champs ci-dessous. Les machines retirées restent |
| `total` | Les mêmes champs pour toutes, sans `name` |
| `labels` | Un objet par étiquette qui a au moins un calcul : son nom (`name`), ou `null` pour les calculs sans étiquette, les champs ci-dessous, et ses propres `machines`. Le plus de travail d'abord, et `null` en dernier. Vide s'il n'y a aucun calcul |
| `runs`, `succeeded`, `failed`, `cancelled` | Nombres de calculs : tous, réussis, ratés, annulés. Les trois derniers font le premier |
| `gpu_runs` | Calculs qui ont demandé la carte graphique |
| `seconds` | Temps de travail |
| `wait_seconds_average` | Attente moyenne dans la file |
| `cpu_seconds`, `cpu_percent` | Temps de processeur, et part des cœurs donnés aux calculs, de 0 à 100 |
| `memory_peak_mb` | Plus haute mémoire d'un seul calcul |
| `sent_bytes`, `received_bytes` | Données |
| `wakes` | Réveils |
| `longest` | `job`, `machine`, `started` et `seconds` du plus long calcul, ou `null` |
| `measured` | `wait`, `cpu`, `memory`, `data`, `wakes` : sur combien de calculs repose chaque chiffre |

```json
"labels": [
  { "name": "montage", "runs": 12, "...": "...", "machines": [ { "name": "desktop", "runs": 12, "...": "..." } ] },
  { "name": null, "runs": 3, "...": "...", "machines": [ { "name": "desktop", "runs": 3, "...": "..." } ] }
]
```

## Sécurité

Les agents lancent du code que personne n'a lu. sparebox part du principe que ce code peut être hostile.

**Ce qui est protégé**

- **Vos fichiers.** Un calcul voit le dossier envoyé, et rien de la machine.
- **Votre réseau.** Une boîte n'a aucun réseau : ni Internet, ni réseau local, ni moyen d'envoyer des données dehors.
- **Votre machine.** Aucun droit d'administrateur, aucun moyen d'en obtenir, un système en lecture seule, un filtre sur les appels système, et des limites strictes de processeur, de mémoire et de nombre de processus. Un calcul qui remplit le disque est arrêté.
- **Vos secrets.** Les fichiers `.env`, les clés privées, les identifiants et `.git` ne partent jamais, et la commande affiche ce qu'elle a retiré. Ajoutez vos motifs dans `.spareboxignore`.
- **Votre serveur.** Les machines l'appellent, jamais l'inverse. Chacune a sa propre clé, qui permet seulement de prendre un calcul et de rendre le résultat : ni terminal, ni redirection de port. Ce qui revient ne peut être écrit que là où vous l'avez demandé.
- **Les autres machines.** Elles ne se connaissent pas, et l'une ne voit pas les calculs de l'autre.

Installer des outils demande Internet. Cela se passe dans une boîte à part qui ne voit jamais votre projet, à travers un filtre qui n'autorise que les adresses publiques.

**Ce qui n'est pas protégé**

- Une faille du noyau Linux, de Podman ou de Docker pourrait laisser sortir un calcul. Tenez-les à jour. Pour du code que vous pensez hostile, utilisez une machine virtuelle.
- Quelqu'un qui contrôle une machine peut lire les calculs qu'elle reçoit et rendre de faux résultats. N'ajoutez que des machines de confiance, et vérifiez ce qui revient avant de l'exécuter.
- Un secret rangé dans un fichier au nom banal part comme les autres fichiers.
- Docker travaille en général comme administrateur : une évasion y serait plus grave qu'avec Podman, que sparebox préfère pour cette raison.
- Avec `--gpu`, le calcul peut parler au pilote NVIDIA. La carte est coupée par défaut : la machine doit l'autoriser, puis le calcul la demander.
- L'espace disque est vérifié toutes les 2 secondes, donc un calcul peut dépasser un peu sa limite.

## Pause, arrêt, suppression

Sur la machine :

| Commande | Effet |
|---|---|
| `sparebox worker pause` | Finit les calculs en cours, n'en prend plus. `resume` pour reprendre |
| `sparebox worker off` | Arrête tout de suite, et reste arrêté après un redémarrage. `on` pour relancer |
| `sparebox worker remove` | Supprime le service, les boîtes, les images, les réglages et la clé, et retire la clé du serveur |

Sur le serveur, `sparebox machine remove NOM` coupe l'accès d'une machine immédiatement, même perdue ou volée.

### Icône et fenêtre

`sparebox tray on` affiche une icône sur les bureaux qui les gèrent, comme KDE, tout de suite puis à chaque ouverture de session. `sparebox tray off` la retire, et `worker remove` aussi. Rien n'est ajouté à une machine sans votre demande.

L'icône est un petit écran d'ordinateur : gris quand votre PC est libre, orange quand un agent l'utilise et rempli selon le processeur utilisé, barré quand sparebox est coupé. Un message vous prévient quand un agent commence, puis quand vous pouvez de nouveau éteindre le PC.

Cliquez sur l'icône pour ouvrir une petite fenêtre, recliquez pour la fermer. `sparebox window` l'ouvre aussi. Elle dit si vous pouvez éteindre le PC, ce qui tourne, et ce que cela a utilisé de processeur et de mémoire depuis cinq minutes. Vous pouvez y mettre en pause, couper, arrêter un calcul, revoir les derniers et changer ce qui est prêté. Elle est en français ou en anglais, selon votre système.

La fenêtre a besoin de Python 3 et de PySide6 (`python3-pyside6.qtwidgets` sur Debian). Elle reste prête à côté de l'icône, cachée, pour s'ouvrir tout de suite : environ 75 Mo pour les deux, et presque pas de processeur. Certains bureaux Wayland choisissent eux-mêmes où la placer.

Sans PySide6, ou avec `sparebox window --browser`, c'est une page locale dans votre navigateur. Cette page n'est servie que pendant qu'elle est ouverte, sur `127.0.0.1` et un port au hasard, avec un lien qui marche une seule fois, et elle refuse les demandes venues d'autres sites. Elle ne charge rien depuis Internet. Sur un ordinateur partagé avec des gens en qui vous n'avez pas confiance, sachez qu'un autre compte pourrait voir ce lien dans la liste des programmes au moment de l'ouverture.

## Réglages

`sparebox worker set cpus=2 memory=4g` change ce que prête une machine. C'est pris en compte en quelques secondes, pour les calculs suivants. Ceux qui tournent déjà gardent ce qu'ils ont reçu.

| Réglage | Par défaut | |
|---|---|---|
| `cpus`, `memory` | la moitié, un tiers | Maximum pour tous les calculs réunis |
| `disk` | 40g* | Maximum qu'un calcul peut écrire |
| `min-free` | 20g* | Les calculs s'arrêtent s'il reste moins de place |
| `max-minutes` | 720 | Durée maximale |
| `busy` | 70 | Aucun nouveau calcul tant que vous utilisez plus que cette part du processeur |
| `gpu` | off | Prêter la carte NVIDIA |
| `tools` | on | Autoriser les projets à installer des outils |
| `cache` | 20g* | Place pour les images avec outils |
| `image.NOM` | | Prêter une image à vous |

\* Moins sur un petit disque : 40 %, 15 % et 20 % de sa taille. Un disque de 20 Go reçoit 8g, 3g et 4g. Quand la place manque pour un calcul, `worker check` et `worker status` le disent.

Les calculs tournent toujours en priorité basse : vos programmes passent d'abord.

## Fonctionnement

La file d'attente est un dossier sur le serveur, `~/.sparebox`. Chaque machine garde une connexion SSH ouverte et attend. Sa clé est liée à une seule commande, `sparebox gate`, qui distribue les calculs dans l'ordre : les urgents d'abord, puis les plus anciens. La première machine de votre ordre de préférence qui a assez de cœurs et de mémoire libres prend le calcul. Un gros calcul qui attend depuis 10 minutes n'est plus doublé par les petits.

Quand la connexion coupe, le calcul continue et l'affichage rattrape son retard. Quand une machine disparaît pendant 90 secondes, l'agent est prévenu, ou le calcul repart ailleurs s'il a été envoyé avec `--retry`. Quand une machine vient de s'arrêter, `sparebox run` l'attend 30 secondes avant de renoncer, car elle redémarre peut-être.

## Limites

Linux seulement. Cartes NVIDIA seulement. Aucun réseau pendant un calcul. Un travail impossible à découper tourne sur une seule machine.

## Tests

```bash
make test    # rapide
make e2e     # vrai serveur SSH, vraies boîtes, tentatives d'évasion
```

## Licence

[MIT](LICENSE)
