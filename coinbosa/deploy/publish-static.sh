#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# Coinbosa — pousse les fichiers du tier public vers le VPS.
# À lancer DEPUIS TON POSTE (là où se trouve le dépôt), pas sur le VPS :
#
#   SERVER=root@203.0.113.10 bash publish-static.sh
#
# Relance-le à chaque mise à jour du site / explorateur / livre blanc.
#
# Le site fait cinq pages qui partagent une coque, une feuille de style et deux
# scripts. Publier page par page a déjà failli casser la production : une page
# neuve réclamait un app.js resté ancien. Ce script MIROITE donc les dossiers
# entiers, il ne choisit pas les fichiers un par un.
# ---------------------------------------------------------------------------
set -euo pipefail

: "${SERVER:?Définis SERVER, ex: export SERVER=root@<ip>}"

# Si tu te connectes en utilisateur sudo (non root), lance avec SUDO=sudo :
#   SERVER=deploy@<ip> SUDO=sudo bash publish-static.sh
SUDO="${SUDO:-}"
RSYNC_PATH="${SUDO:+sudo }rsync"

# racine du dossier coinbosa/ (parent de deploy/)
BASE="$(cd "$(dirname "$0")/.." && pwd)"

# ---------------------------------------------------------------------------
# Contrôle avant envoi. Le JavaScript vit dans des fichiers .js séparés (la CSP
# interdit le script en ligne) : un .js manquant charge la page SANS son script.
# ---------------------------------------------------------------------------
for f in site/index.html site/ecosysteme.html site/chaine.html \
         site/developpeurs.html site/a-propos.html \
         site/app.js site/assets/style.css site/assets/scene.js \
         site/assets/i18n.js site/assets/i18n-en.js site/assets/i18n-es.js \
         site/assets/i18n-pt.js site/assets/i18n-ar.js site/assets/i18n-zh.js \
         site/robots.txt site/sitemap.xml site/version.json site/llms.txt \
         explorer/index.html explorer/app.js \
         whitepaper/index.html whitepaper/app.js \
         whitepaper/en/index.html; do
  [ -f "$BASE/$f" ] || { echo "Introuvable : $BASE/$f" >&2; exit 1; }
done

# Les empreintes de cache inscrites dans les pages doivent correspondre aux
# fichiers réellement envoyés, sinon le visiteur reçoit une page neuve avec un
# style ancien. coque.py le vérifie ; on refuse de publier s'il proteste.
if command -v python3 >/dev/null 2>&1; then
  echo "==> Contrôle de la coque et des empreintes"
  ( cd "$BASE/site" && python3 coque.py --verifier ) || {
    echo "Le site est incohérent — publication refusée. Lance : python3 coque.py" >&2
    exit 1
  }
fi

# ---------------------------------------------------------------------------
# Envoi. --delete pour que la suppression d'une page ici la supprime là-bas.
# Les exclusions protègent ce qui vit sur le serveur sans venir de ce dossier :
#   .well-known/  security.txt, installé plus bas
#   og-image.jpg  copié depuis assets/coinbosa-logo.jpg, plus bas
#   favicon/apple copiés depuis deploy/static/, plus bas
#   coque.py      outil de construction : n'a rien à faire en ligne
# ---------------------------------------------------------------------------
COMMUN=(-avz --delete --rsync-path="$RSYNC_PATH"
        --exclude '.well-known/' --exclude 'og-image.jpg'
        --exclude 'favicon-32.png' --exclude 'apple-touch-icon.png' --exclude 'favicon.ico'
        # Les outils de construction n'ont rien a faire en ligne : ils
        # revelent la structure du chantier sans rien apporter au visiteur.
        # i18n-fr.json est la reference de coque.py, pas une ressource du
        # site : le francais est deja dans le HTML, le moteur le photographie.
        # i18n-source.json fige le francais que les traductions traduisent.
        # C'est une barriere de chantier, comme coque.py : la publier n'apporte
        # rien au visiteur et expose l'etat interne du site.
        --exclude '*.py' --exclude 'i18n-fr.json' --exclude 'i18n-source.json'
        --exclude '.DS_Store'
        # _langues/ est la SORTIE du generateur, pas une ressource : les cinq
        # langues partent plus bas, chacune a sa place (/en/, /es/, ...). Sans
        # cette exclusion le dossier entier se retrouvait publie en double, sous
        # /_langues/ — constate le 2026-09-10.
        --exclude '_langues/'
        # api/ est ECRIT PAR LE SERVEUR, pas par ce depot : coinbosa-offre y
        # recalcule l'offre en circulation toutes les dix minutes. Sans cette
        # exclusion, --delete l'effacait a chaque publication, et l'URL que
        # CoinGecko et CoinMarketCap interrogent rendait 404. Constate le
        # 2026-09-10, quelques minutes apres l'avoir installee.
        --exclude 'api/')

echo "==> Envoi des fichiers vers $SERVER"
rsync "${COMMUN[@]}" "$BASE/site/"       "$SERVER:/var/www/coinbosa/site/"
rsync "${COMMUN[@]}" "$BASE/explorer/"   "$SERVER:/var/www/coinbosa/explorer/"
rsync "${COMMUN[@]}" "$BASE/whitepaper/" "$SERVER:/var/www/coinbosa/whitepaper/"

# Favicons — générés depuis le LOGO OFFICIEL (assets/coinbosa-logo.jpg), jamais un dessin.
# Régénération si besoin (favicon.ico : 16, 32 et 48 px, par Pillow) :
#   python3 -c "from PIL import Image; i=Image.open('assets/coinbosa-logo.jpg').convert('RGBA'); c=min(i.size); w,h=i.size; i.crop(((w-c)//2,(h-c)//2,(w-c)//2+c,(h-c)//2+c)).save('deploy/static/favicon.ico', sizes=[(16,16),(32,32),(48,48)])"
#   sips -s format png -z 32 32   assets/coinbosa-logo.jpg --out deploy/static/favicon-32.png
#   sips -s format png -z 180 180 assets/coinbosa-logo.jpg --out deploy/static/apple-touch-icon.png
for d in site explorer whitepaper; do
  # favicon.ico : les navigateurs et les robots le demandent a la racine sans
  # qu'aucune page ne le declare. Absent, il rendait 404 (25 fois en six
  # semaines dans les journaux, dont Googlebot). Genere depuis le logo officiel.
  rsync -avz --rsync-path="$RSYNC_PATH" "$BASE/deploy/static/favicon.ico"          "$SERVER:/var/www/coinbosa/$d/favicon.ico"
  rsync -avz --rsync-path="$RSYNC_PATH" "$BASE/deploy/static/favicon-32.png"       "$SERVER:/var/www/coinbosa/$d/favicon-32.png"
  rsync -avz --rsync-path="$RSYNC_PATH" "$BASE/deploy/static/apple-touch-icon.png" "$SERVER:/var/www/coinbosa/$d/apple-touch-icon.png"
done

# Image de partage servie à la racine du site
rsync -avz --rsync-path="$RSYNC_PATH" "$BASE/assets/coinbosa-logo.jpg" "$SERVER:/var/www/coinbosa/site/og-image.jpg"

# security.txt (RFC 9116) — il déclare le canal de signalement de faille. Il doit être
# servi à l'emplacement normalisé /.well-known/, sinon personne ne le trouve.
ssh "$SERVER" "${SUDO} install -d -o root -g root /var/www/coinbosa/site/.well-known /var/www/coinbosa/explorer/.well-known"
rsync -avz --rsync-path="$RSYNC_PATH" "$BASE/deploy/static/security.txt" "$SERVER:/var/www/coinbosa/site/.well-known/security.txt"
rsync -avz --rsync-path="$RSYNC_PATH" "$BASE/deploy/static/security.txt" "$SERVER:/var/www/coinbosa/explorer/.well-known/security.txt"

# --- Les cinq versions de langue -------------------------------------------
# Le site est traduit par un script qui s'exécute DANS LE NAVIGATEUR : le HTML
# servi est en français, toujours. Un moteur de recherche n'indexe donc que le
# français, et cinq des six publics du site ne peuvent pas le trouver dans leur
# langue. On produit ici une page réelle par langue, à son URL propre.
#
# La génération est refaite À CHAQUE PUBLICATION, jamais versionnée : une page
# dérivée qu'on garderait finirait par diverger de sa source.
echo "==> Versions de langue"
python3 "$BASE/site/generer-langues.py" || { echo "ARRÊT — génération des langues en échec" >&2; exit 1; }
for lg in en es pt zh ar; do
  [ -d "$BASE/site/_langues/$lg" ] || { echo "ARRÊT — site/_langues/$lg absent" >&2; exit 1; }
  ssh "$SERVER" "${SUDO} install -d -o root -g root /var/www/coinbosa/site/$lg"
  rsync -avz --delete --rsync-path="$RSYNC_PATH" \
    "$BASE/site/_langues/$lg/" "$SERVER:/var/www/coinbosa/site/$lg/"
  # Chaque langue reçoit les mêmes favicons que la racine.
  rsync -avz --rsync-path="$RSYNC_PATH" "$BASE/deploy/static/favicon-32.png"       "$SERVER:/var/www/coinbosa/site/$lg/favicon-32.png"
  rsync -avz --rsync-path="$RSYNC_PATH" "$BASE/deploy/static/apple-touch-icon.png" "$SERVER:/var/www/coinbosa/site/$lg/apple-touch-icon.png"
done

# Le site appartient à root et Caddy ne fait que le LIRE (droits « autres » : r-x / r--).
# Avant le 15/12/2026 il appartenait à caddy : un Caddy compromis pouvait réécrire les
# pages et les chiffres d'offre lus par les agrégateurs (site/api/), que coinbosa-offre
# réécrit en root toutes les 10 min. Ne pas revenir à caddy:caddy.
echo "==> Droits + rechargement de Caddy"
ssh "$SERVER" "${SUDO} chown -R root:root /var/www/coinbosa && ${SUDO} chmod -R u=rwX,go=rX /var/www/coinbosa && ${SUDO} systemctl reload caddy"

echo "==> Publié."
echo "    Site       : https://coinbosa.com"
echo "    Livre blanc: https://coinbosa.com/whitepaper/"
echo "    Explorateur: https://explorer.coinbosa.com"
