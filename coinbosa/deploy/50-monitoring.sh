#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# Coinbosa — surveillance de la chaîne et alertes.
#
#   sudo SENTRY_DSN='https://…@…ingest.sentry.io/…' bash 50-monitoring.sh
#   sudo bash 50-monitoring.sh          (sans DSN : alertes en journal seulement)
#
# ---------------------------------------------------------------------------
# Pourquoi
# --------
# Une chaîne qui s'arrête ne le dit à personne. Les services restent « actifs », le RPC
# répond, l'explorateur affiche une hauteur — simplement figée. C'est exactement ce qui
# s'est produit après le premier redémarrage : le nœud servait une chaîne arrêtée sans
# qu'aucune alerte ne parte.
#
# Ce dispositif vérifie ce qui compte VRAIMENT et alerte quand ça casse :
#   · la hauteur AVANCE (le seul test qui prouve que la chaîne est vivante)
#   · les deux nœuds sont synchronisés entre eux
#   · les services tournent
#   · le disque ne sature pas (5 s/bloc, ça grossit tous les jours)
#   · le certificat TLS n'expire pas
#
# Les alertes partent vers Sentry par simple requête HTTP (aucun SDK, donc rien à
# installer et aucune dépendance à maintenir), et sont toujours écrites dans le journal
# système même sans DSN.
# ---------------------------------------------------------------------------
set -euo pipefail

[ "$(id -u)" -eq 0 ] || { echo "à lancer en root (sudo bash 50-monitoring.sh)" >&2; exit 1; }

REPO="${REPO:-/opt/coinbosa-chain}"
GETH="$REPO/build/bin/geth"
NODE_IPC="${NODE_IPC:-/var/lib/coinbosa/node/geth.ipc}"
VAL_IPC="${VAL_IPC:-/var/lib/coinbosa/validator/geth.ipc}"
NODE_USER="${NODE_USER:-coinbosa}"
VAL_USER="${VAL_USER:-coinbosa-val}"
DOMAINE="${DOMAINE:-explorer.coinbosa.com}"
DISQUE_SEUIL="${DISQUE_SEUIL:-85}"     # % d'occupation avant alerte
CERT_JOURS="${CERT_JOURS:-21}"          # alerte si le certificat expire dans moins de N jours
DSN="${SENTRY_DSN:-}"

install -d -m 0750 /var/lib/coinbosa-monitoring
[ -n "$DSN" ] && { printf '%s' "$DSN" > /etc/coinbosa-sentry-dsn; chmod 0600 /etc/coinbosa-sentry-dsn; }

echo "==> Écriture de la sonde"
cat > /usr/local/bin/coinbosa-watchdog <<'WATCH'
#!/usr/bin/env bash
# Sonde Coinbosa. Alerte si la chaîne n'avance plus, si un nœud décroche, si le disque
# sature ou si le certificat expire. Conçue pour ne JAMAIS échouer bruyamment elle-même :
# une sonde qui plante est une sonde qui ne prévient plus.
set -uo pipefail

GETH=/opt/coinbosa-chain/build/bin/geth
NODE_IPC=/var/lib/coinbosa/node/geth.ipc
VAL_IPC=/var/lib/coinbosa/validator/geth.ipc
NODE_USER=coinbosa
VAL_USER=coinbosa-val
ETAT=/var/lib/coinbosa-monitoring/derniere-hauteur
DOMAINE=explorer.coinbosa.com
# Points d'acces publics au JSON-RPC, dans l'ordre d'essai. Une sonde qui
# n'interroge qu'UN SEUL nom confond « la chaine est illisible » et « ce nom-la
# n'existe plus » : le 16 octobre 2026 elle a ouvert « RPC public muet » parce
# que explorer.coinbosa.com avait disparu de la zone DNS, pendant que le nœud
# repondait normalement. On essaie donc chaque porte, et on ne declare le defaut
# que si AUCUNE ne repond.
RPC_PUBLICS="${COINBOSA_RPC_PUBLICS:-https://coinbosa.com/rpc https://explorer.coinbosa.com/rpc}"
# Noms publics a surveiller : resolution DNS et certificat TLS.
NOMS_PUBLICS="${COINBOSA_NOMS_PUBLICS:-coinbosa.com explorer.coinbosa.com}"
DISQUE_SEUIL=85
CERT_JOURS=21
STAGNATION_MAX=60   # 12 blocs manques a 5 s : au-dela, la chaine est reellement arretee
DSN=$(cat /etc/coinbosa-sentry-dsn 2>/dev/null || true)

# $4 vaut « ponctuel » pour un EVENEMENT — deja passe au moment ou on l apprend :
# battement quotidien, rembobinage, fenetre de maintenance depassee — et reste vide
# pour un ETAT que la passe suivante retestera. La distinction n est pas cosmetique :
# c est elle qui decide si l alerte pourra etre annoncee « resolue » plus tard. Un
# etat se resout ; un evenement, lui, a simplement eu lieu.
alerte() {  # $1=niveau  $2=titre  $3=détail  [$4=ponctuel]
  local niveau="$1" titre="$2" detail="${3:-}" nature="${4:-etat}"
  # Un « info » n est pas une erreur. Le journaliser en daemon.err faisait
  # apparaitre le battement quotidien — la preuve que tout va bien — au milieu des
  # erreurs de la machine.
  local prio=daemon.err; [ "$niveau" = info ] && prio=daemon.info
  logger -t coinbosa-watchdog -p "$prio" "[$niveau] $titre — $detail"
  [ -n "$DSN" ] || return 0
  # Envoi direct à Sentry (protocole "store"), sans SDK.
  local proto reste cle hote projet url
  proto="${DSN%%://*}"; reste="${DSN#*://}"
  cle="${reste%%@*}"; reste="${reste#*@}"
  hote="${reste%%/*}"; projet="${reste##*/}"
  url="$proto://$hote/api/$projet/store/"
  local charge
  charge=$(printf '{"level":"%s","logger":"coinbosa-watchdog","platform":"other","server_name":"%s","message":{"formatted":"%s — %s"},"tags":{"composant":"chaine","reseau":"coinbosa"}}' \
    "$niveau" "$(hostname)" "$titre" "$detail")
  # On VÉRIFIE que Sentry a accepté. Un canal d'alerte dont personne n'a prouvé qu'il
  # fonctionne est un placebo : le jour de la panne, le silence serait pris pour « tout va
  # bien ». Un envoi refusé est donc journalisé comme une panne à part entière.
  local code
  # La cle Sentry ne doit pas passer par la ligne de commande : /proc/<pid>/cmdline
  # est lisible par tout compte de la machine. Meme parade que pour le jeton
  # Telegram — l'en-tete qui la porte arrive par l'entree standard.
  code=$(printf 'header = "X-Sentry-Auth: Sentry sentry_version=7, sentry_client=coinbosa-watchdog/1.0, sentry_key=%s"\n' "$cle" \
    | curl -sS --config - --max-time 10 -o /dev/null -w '%{http_code}' -X POST "$url" \
    -H "Content-Type: application/json" \
    --data "$charge" 2>/dev/null || echo 000)
  # Les 13, 14 et 16 octobre 2026, l'ingestion Sentry a repondu 503 — une panne
  # passagere de leur cote — et la supervision a ecrit « les alertes ne partent
  # PAS ». C'etait FAUX : le journal et Telegram avaient recu l'alerte. Un
  # message d'alarme inexact use la confiance aussi surement qu'un silence.
  # Deux essais de plus, espaces, puis un constat exact.
  local essai=1
  while [ "$essai" -lt 3 ]; do
    case "$code" in 200|201|202) break ;; esac
    sleep $(( essai * 3 ))
    code=$(printf 'header = "X-Sentry-Auth: Sentry sentry_version=7, sentry_client=coinbosa-watchdog/1.0, sentry_key=%s"\n' "$cle" \
      | curl -sS --config - --max-time 10 -o /dev/null -w '%{http_code}' -X POST "$url" \
      -H "Content-Type: application/json" \
      --data "$charge" 2>/dev/null || echo 000)
    essai=$(( essai + 1 ))
  done
  case "$code" in
    200|201|202) ;;
    *) logger -t coinbosa-watchdog -p daemon.crit \
         "SENTRY REFUSE (HTTP $code apres $essai essais) — l alerte « $titre » est bien partie dans le journal et dans Telegram, mais PAS dans Sentry." ;;
  esac
}

# Un defaut d'INFRASTRUCTURE n'a rien a faire dans le canal Telegram : celui-ci
# est public (@Coinbosaofficial). Un enregistrement DNS manquant, une
# surveillance devenue aveugle — cela se dit dans le journal et dans Sentry, qui
# sont prives. La communaute n'a pas a lire nos pannes internes, et noyer un
# canal public de messages rouges finit par rendre le canal inutile.
# L'etat de l'incident reste suivi normalement : seule la publication est muette.
alerte_discrete() {  # $1=niveau  $2=titre  $3=detail
  TELEGRAM_MUET=1; export TELEGRAM_MUET
  alerte "$1" "$2" "$3"
  unset TELEGRAM_MUET
}

hauteur() { sudo -u "$2" "$GETH" attach --exec 'eth.blockNumber' "$1" 2>/dev/null | tr -cd '0-9'; }

# ---------------------------------------------------------------------------
# Fenetre de maintenance.
#
# L'arret propre planifie (60-journal.sh) redemarre les noeuds vers 04:20 UTC.
# Cette sonde passe toutes les deux minutes. Les 24 et 28 aout 2026 elles se sont
# croisees et deux incidents Sentry ont ete ouverts pour une chaine saine.
#
# Pendant la fenetre, SEULES les pannes transitoires par nature — un noeud qui ne
# repond pas parce qu'il redemarre — cessent de partir vers Sentry ; elles restent
# ecrites dans le journal. Tout le reste garde sa voix : rembobinage, fork,
# stagnation, disque, certificat. Ce sont des defauts qu'un redemarrage
# n'explique pas, et les taire serait rendre la sonde aveugle.
#
# Le temoin porte une echeance. Depassee, on realerte — et sur un motif plus
# grave, car une maintenance qui deborde est un vrai incident.
# ---------------------------------------------------------------------------
TEMOIN=/run/coinbosa-maintenance
MAINTENANCE=0
if [ -r "$TEMOIN" ]; then
  fin=$(tr -cd '0-9' < "$TEMOIN")
  maintenant=$(date +%s)
  if [ -n "$fin" ] && [ "$maintenant" -lt "$fin" ] 2>/dev/null; then
    MAINTENANCE=1
    logger -t coinbosa-watchdog "fenetre de maintenance active, encore $((fin - maintenant))s"
  else
    # Le temoin traine alors que la fenetre est close : le script d'arret propre
    # n'est pas alle au bout. C'est precisement ce qu'il faut savoir.
    alerte error "fenetre de maintenance depassee" \
      "le temoin $TEMOIN a expire depuis $((maintenant - ${fin:-$maintenant}))s — l arret propre n a pas termine" ponctuel
    rm -f "$TEMOIN"
  fi
fi

# Alerte pour les pannes qu'un redemarrage explique. Hors fenetre, elle se
# comporte exactement comme alerte().
alerte_transitoire() {
  if [ "$MAINTENANCE" = "1" ]; then
    logger -t coinbosa-watchdog "pendant maintenance, non remonte : $2 — $3"
  else
    alerte "$1" "$2" "$3"
  fi
}

# --- 1. la chaîne avance-t-elle ? C'est LE test de vie. -----------------------
hv=$(hauteur "$VAL_IPC" "$VAL_USER")
hn=$(hauteur "$NODE_IPC" "$NODE_USER")

if [ -z "${hv:-}" ]; then
  alerte_transitoire error "validateur injoignable" "aucune reponse sur $VAL_IPC"
else
  # On memorise la hauteur ET l'instant. Comparer deux mesures sans regarder le temps
  # ecoule produit un faux positif des qu'on releve deux fois en moins de 5 s : aucun bloc
  # n'a pu naitre entre les deux. Une sonde qui crie au loup finit par etre ignoree, donc
  # elle ne doit alerter que sur une stagnation REELLE.
  precedent=$(cut -d' ' -f1 "$ETAT" 2>/dev/null || echo "")
  quand=$(cut -d' ' -f2 "$ETAT" 2>/dev/null || echo "")
  maintenant=$(date +%s)

  if [ -n "$precedent" ] && [ "$hv" -lt "$precedent" ] 2>/dev/null; then
    # Un recul est anormal a tout instant : on alerte sans attendre.
    alerte fatal "REMBOBINAGE DETECTE" "hauteur passee de $precedent a $hv — fork probable" ponctuel
    echo "$hv $maintenant" > "$ETAT"
  elif [ -n "$precedent" ] && [ "$hv" -eq "$precedent" ] 2>/dev/null; then
    # Stagnation : on ne crie qu'au-dela de STAGNATION_MAX (12 blocs manques).
    ecoule=$(( maintenant - ${quand:-$maintenant} ))
    if [ "$ecoule" -ge "$STAGNATION_MAX" ]; then
      alerte fatal "LA CHAINE N AVANCE PLUS" "hauteur bloquee a $hv depuis ${ecoule}s"
    fi
    # On NE met PAS a jour l'horodatage : sinon le compteur repartirait de zero a chaque
    # passage et la stagnation ne serait jamais detectee.
  else
    echo "$hv $maintenant" > "$ETAT"
  fi
fi

# --- 2. les nœuds racontent-ils la même chaîne que le validateur ? -----------
#
# LE NŒUD D'ARCHIVE N'ÉTAIT PAS SURVEILLÉ, ET C'EST LUI QUI SERT LE PUBLIC.
#
# Ce contrôle ne comparait que `coinbosa-node`. Or depuis 75-bascule-archive.sh,
# c'est `coinbosa-node-archive` (port 8547) qui est derrière /rpc — donc celui
# qu'interrogent les portefeuilles et la place de cotation. Il pouvait servir des
# données périmées, ou diverger, sans que rien ne crie : exactement la panne du
# 3 septembre, mais sur le nœud dont personne ne regardait la hauteur.
#
# Les deux nœuds sont donc traités par la même fonction. Celui qui sert le public
# alerte sous un titre distinct : ce n'est pas la même urgence qu'un nœud interne
# qui décroche, et les deux ne doivent pas se confondre dans le canal d'alerte.
comparer_noeud() {   # $1=nom du datadir  $2=titre de l'alerte  $3=hauteur relevée
  local d="$1" titre="$2" h="$3"
  local ipc="/var/lib/coinbosa/$d/geth.ipc"
  [ -S "$ipc" ] || return 0

  if [ -z "${h:-}" ]; then
    alerte_transitoire error "$titre injoignable" "aucune reponse sur $ipc"
    return 0
  fi

  local ecart=$((hv - h)); [ "$ecart" -lt 0 ] && ecart=$((-ecart))
  [ "$ecart" -gt 20 ] && alerte_transitoire error "$titre decroche" \
    "validateur=$hv $d=$h ecart=$ecart blocs"

  # Un désaccord de hash à hauteur égale = fork silencieux, le pire des cas.
  if [ "$ecart" -eq 0 ] && [ "$hv" -gt 0 ]; then
    local a b
    a=$(sudo -u "$VAL_USER" "$GETH" attach --exec "eth.getBlock($hv).hash" "$VAL_IPC" 2>/dev/null | tr -d '"')
    b=$(sudo -u "$NODE_USER" "$GETH" attach --exec "eth.getBlock($hv).hash" "$ipc" 2>/dev/null | tr -d '"')
    [ -n "$a" ] && [ -n "$b" ] && [ "$a" != "$b" ] \
      && alerte fatal "FORK : hash divergents ($d)" "bloc $hv : $a vs $b"
  fi
}

if [ -n "${hv:-}" ]; then
  comparer_noeud node         "noeud RPC"      "${hn:-}"
  comparer_noeud node-archive "noeud ARCHIVE"  "$(hauteur "/var/lib/coinbosa/node-archive/geth.ipc" "$NODE_USER")"
fi

# --- 3. services ------------------------------------------------------------
for s in coinbosa-validator coinbosa-node caddy; do
  systemctl is-active --quiet "$s" || alerte_transitoire fatal "service arrete" "$s"
done

# --- 4. disque : la chaine grossit tous les jours ----------------------------
pct=$(df --output=pcent / 2>/dev/null | tail -1 | tr -cd '0-9')
[ -n "${pct:-}" ] && [ "$pct" -ge "$DISQUE_SEUIL" ] && alerte error "disque presque plein" "${pct}% utilises sur /"

# --- 5. certificat TLS ------------------------------------------------------
# MESURE DU 18 OCTOBRE 2026 : ce controle ne regardait qu'explorer.coinbosa.com.
# Ce nom ayant disparu du DNS, openssl ne se connectait plus, $fin restait vide,
# et le « if » sautait tout le controle SANS RIEN DIRE — la surveillance du
# certificat etait aveugle depuis le 16 octobre. Un silence pris pour un feu
# vert : exactement la famille de panne du faux vert du 12 aout 2026. On
# parcourt donc tous les noms publics, et « aucun nom controlable » est un
# defaut qu'on NOMME au lieu de le taire.
cert_controles=0
for nom in $NOMS_PUBLICS; do
  getent hosts "$nom" >/dev/null 2>&1 || continue
  fin=$(echo | timeout 15 openssl s_client -connect "$nom:443" -servername "$nom" 2>/dev/null \
        | openssl x509 -noout -enddate 2>/dev/null | cut -d= -f2)
  [ -n "${fin:-}" ] || continue
  cert_controles=$(( cert_controles + 1 ))
  reste=$(( ( $(date -d "$fin" +%s 2>/dev/null || echo 0) - $(date +%s) ) / 86400 ))
  if [ "$reste" -lt "$CERT_JOURS" ] 2>/dev/null; then
    alerte error "certificat TLS expire bientot" "$reste jours restants ($nom)"
  fi
done
if [ "$cert_controles" = 0 ]; then
  alerte_discrete error "surveillance TLS aveugle" \
    "aucun nom parmi [$NOMS_PUBLICS] n'a pu etre controle — resolution DNS, ou port 443 ferme"
fi

# --- 5 bis. les noms publics resolvent-ils encore ? --------------------------
# Rien ne regardait le DNS. Le 15 octobre 2026 la zone a ete reecrite par le
# parking de l'hebergeur et l'enregistrement A d'explorer.coinbosa.com a
# disparu ; cote machine tout etait vert, et la seule trace etait un « RPC
# public muet » qu'on pouvait croire interne. Un nom public qui ne resout plus
# est un incident a part entiere : on le dit avec ses mots.
for nom in $NOMS_PUBLICS; do
  if ! getent hosts "$nom" >/dev/null 2>&1; then
    alerte_discrete error "nom public absent du DNS" \
      "$nom ne resout plus — recreer l'enregistrement A vers l'IP publique dans la zone DNS du registraire"
  fi
done

# --- 6. le RPC public est-il UTILISABLE par un tiers ? (sonde n6) -------------
# Le 12 aout 2026, FilterMaps — l'index des journaux de geth — a echoue a demarrer
# et n'est jamais reparti. Pendant SIX JOURS eth_getLogs a expire au bout de 30 s :
# la chaine etait illisible pour toute bourse, tout portefeuille, tout indexeur.
# Aucune alerte n'est partie. Le chien de garde regardait la hauteur, les services
# et le disque — tous verts — et la chaine produisait bien ses blocs.
#
# Une chaine qui avance mais que personne ne peut lire est en panne. Cette sonde
# mesure ce qu'un TIERS ferait vraiment, et par la meme porte que lui : une requete
# HTTPS sur le relais public, pas un appel local qui contournerait Caddy et le
# nœud RPC.
LOGS_SEUIL=8   # secondes ; un index sain repond en 1 s

hex_h=""; RPC_UTILISE=""; RPC_ESSAYES=""
for porte in $RPC_PUBLICS; do
  RPC_ESSAYES="${RPC_ESSAYES:+$RPC_ESSAYES, }$porte"
  hex_h=$(curl -s -X POST "$porte" -H 'content-type: application/json' \
    -d '{"jsonrpc":"2.0","id":1,"method":"eth_blockNumber","params":[]}' -m 20 \
    | sed -n 's/.*"result"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p')
  # Une porte qui repond suffit : un tiers peut lire la chaine. On garde LAQUELLE,
  # car la suite de la sonde doit interroger la meme — melanger deux points
  # d'acces ferait porter la mesure sur deux chemins differents.
  if [ -n "${hex_h:-}" ]; then RPC_UTILISE="$porte"; break; fi
done

# --- filtre de confiance sur ce que le RPC vient de repondre -----------------
# ACCIDENT EVITE. La valeur ci-dessus ne vient pas de nous : elle vient du
# reseau, et elle repart aussitot dans le CORPS JSON de la requete suivante
# (eth_getLogs, plus bas), entre guillemets doubles. Un relais casse, un nœud
# compromis ou un intermediaire qui repondrait
#     {"result":"0x1\",\"toBlock\":\"0x0"}
# ne casse pas la requete : il la REECRIT. La plage interrogee devient vide,
# eth_getLogs repond en quelques millisecondes, et la sonde conclut « index des
# journaux en bonne sante » alors que l'index est mort. C'est exactement le
# faux vert du 12 aout 2026 — six jours de chaine illisible sans une alerte —
# mais fabrique a la demande et invisible dans le journal.
#
# Une quantite JSON-RPC, c'est « 0x » suivi d'AU MOINS un chiffre hexadecimal.
# Tout le reste n'est pas une hauteur de bloc : c'est une panne du RPC. On la
# dit, et surtout on ne s'en sert pas.
hex_ok=0
case "${hex_h:-}" in
  0x|0x*[!0-9a-fA-F]*) ;;   # « 0x » tout seul, ou un caractere hors hexadecimal
  0x*)                 hex_ok=1 ;;
esac

if [ -z "${hex_h:-}" ]; then
  alerte_transitoire error "RPC public muet" "eth_blockNumber sans reponse sur AUCUN point d'acces public : $RPC_ESSAYES"
elif [ "$hex_ok" = 0 ]; then
  # Voix pleine, pas alerte_transitoire : un redemarrage produit du SILENCE,
  # jamais une quantite malformee. Ce defaut-la n'a aucune excuse transitoire,
  # le taire pendant la fenetre de maintenance rendrait la sonde aveugle.
  alerte error "RPC public INCOHERENT" \
    "eth_blockNumber a repondu <${hex_h:0:40}> la ou une quantite 0x... est attendue — valeur REFUSEE sans etre utilisee ; verifier le relais Caddy et le nœud RPC"
else
  t0=$(date +%s)
  # $hex_h est ici PROUVE « 0x »+hexadecimal par le filtre ci-dessus : il ne peut
  # plus contenir de guillemet, donc plus reecrire le JSON qui l'entoure.
  rep=$(curl -s -X POST "$RPC_UTILISE" -H 'content-type: application/json' \
    -d "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"eth_getLogs\",\"params\":[{\"fromBlock\":\"$hex_h\",\"toBlock\":\"$hex_h\"}]}" \
    -m $(( LOGS_SEUIL + 4 )))
  duree=$(( $(date +%s) - t0 ))

  # Trois pannes distinctes, trois messages distincts : « ca ne marche pas » ne dit
  # pas par ou commencer un dimanche a 3 h du matin.
  if [ -z "${rep:-}" ]; then
    alerte_transitoire error "index des journaux MORT" "eth_getLogs sans reponse en ${duree}s — aucun tiers ne peut lire la chaine"
  elif echo "$rep" | grep -qE '"error"[[:space:]]*:'; then
    msg=$(echo "$rep" | sed -n 's/.*"message"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p')
    alerte_transitoire error "index des journaux en erreur" "eth_getLogs repond: ${msg:-erreur} — chercher FilterMaps dans journalctl -u coinbosa-node"
  elif [ "$duree" -ge "$LOGS_SEUIL" ]; then
    alerte_transitoire error "index des journaux LENT" "eth_getLogs a mis ${duree}s (seuil ${LOGS_SEUIL}s) — index en reconstruction, ou qui derive"
  fi
fi

# Battement de coeur quotidien. Sans lui, l'absence d'alerte est ambigue : canal muet
# parce que tout va bien, ou parce qu'il est casse ? Un evenement de niveau info par jour
# permet de distinguer les deux — s'il manque, c'est la supervision elle-meme qui est morte.
BATTEMENT=/var/lib/coinbosa-monitoring/dernier-battement
hier=$(date -d 'yesterday' +%Y-%m-%d 2>/dev/null || echo "")
aujourdhui=$(date +%Y-%m-%d)
if [ "$(cat "$BATTEMENT" 2>/dev/null)" != "$aujourdhui" ]; then
  echo "$aujourdhui" > "$BATTEMENT"
  alerte info "battement quotidien" "chaine a $(hauteur "$VAL_IPC" "$VAL_USER") — supervision operationnelle" ponctuel
fi

exit 0
WATCH
chmod 0755 /usr/local/bin/coinbosa-watchdog

echo "==> Service et minuteur"
cat > /etc/systemd/system/coinbosa-watchdog.service <<'UNIT'
[Unit]
Description=Coinbosa — sonde de surveillance de la chaîne
After=coinbosa-node.service coinbosa-validator.service

[Service]
Type=oneshot
ExecStart=/usr/local/bin/coinbosa-watchdog
UNIT

cat > /etc/systemd/system/coinbosa-watchdog.timer <<'UNIT'
[Unit]
Description=Coinbosa — surveillance toutes les 2 minutes

[Timer]
OnBootSec=90s
OnUnitActiveSec=120s
AccuracySec=10s

[Install]
WantedBy=timers.target
UNIT

systemctl daemon-reload
systemctl enable --now coinbosa-watchdog.timer >/dev/null 2>&1

echo "==> Premier passage"
/usr/local/bin/coinbosa-watchdog && echo "    sonde exécutée sans erreur"

echo ""
echo "==> Surveillance active (toutes les 2 minutes)."
if [ -n "$DSN" ]; then
  echo "==> Épreuve du canal d'alerte (on ne se contente pas d'écrire le DSN)"
  proto="${DSN%%://*}"; reste="${DSN#*://}"; cle="${reste%%@*}"; reste="${reste#*@}"
  hote="${reste%%/*}"; projet="${reste##*/}"
  code=$(curl -sS --max-time 15 -o /dev/null -w '%{http_code}' -X POST "$proto://$hote/api/$projet/store/" \
    -H "Content-Type: application/json" \
    -H "X-Sentry-Auth: Sentry sentry_version=7, sentry_client=coinbosa-watchdog/1.0, sentry_key=$cle" \
    --data '{"level":"info","logger":"coinbosa-watchdog","platform":"other","message":{"formatted":"epreuve d installation — si tu lis ceci, le canal d alerte fonctionne"}}' 2>/dev/null || echo 000)
  case "$code" in
    200|201|202) echo "    ✓ Sentry a répondu $code — le canal FONCTIONNE, va voir l'événement d'épreuve" ;;
    401|403)     echo "    ✗ Sentry a répondu $code — DSN refusé (clé invalide ou révoquée). Alertes en journal seulement." >&2 ;;
    000)         echo "    ✗ Sentry injoignable — réseau bloqué ou hôte erroné. Alertes en journal seulement." >&2 ;;
    *)           echo "    ✗ Sentry a répondu $code — canal NON fonctionnel. Alertes en journal seulement." >&2 ;;
  esac
else
  echo "    ⚠ aucun DSN Sentry : alertes en JOURNAL uniquement (journalctl -t coinbosa-watchdog)"
fi
echo "    voir les alertes : journalctl -t coinbosa-watchdog -f"
echo "    état du minuteur : systemctl list-timers coinbosa-watchdog.timer"
