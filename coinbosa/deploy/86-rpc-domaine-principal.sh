#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# Coinbosa — le point d'accès public ne doit pas dépendre d'un seul nom.
#
#   sudo bash 86-rpc-domaine-principal.sh            # applique
#   sudo ANNULER=1 bash 86-rpc-domaine-principal.sh  # remet la version précédente
#   DEPOT=/chemin/vers/repo bash 86-rpc-domaine-principal.sh   # corrige les
#                                                              # scripts de base
#   ESSAI=1 CIBLE_CADDY=... CIBLE_WATCHDOG=... bash 86-...sh    # repete la
#          correction sur des COPIES, sans toucher a un seul service
#
# CE QUI S'EST PASSÉ — zone DNS modifiée le 15 octobre 2026
# --------------------------------------------------------
# Les serveurs de noms de coinbosa.com ont été déplacés vers le parking de
# l'hébergeur (aster/helios.dns-parking.com, enregistrement du registre mis à
# jour le 26 septembre 2026). La zone qui y est servie contient bien
#
#     coinbosa.com      A  168.231.113.53
#     www.coinbosa.com  A  168.231.113.53
#
# mais elle NE CONTIENT PLUS explorer.coinbosa.com. Mesuré le 18 octobre 2026
# sur 1.1.1.1, 8.8.8.8 et 9.9.9.9 : l'apex répond, « explorer » ne répond rien.
# Depuis la machine elle-même : « Could not resolve host: explorer.coinbosa.com ».
#
# Le serveur, lui, n'avait RIEN : certificats valides jusqu'au 23 décembre,
# Caddy actif, validateur et nœuds au même bloc, fail2ban vide. En forçant
# l'adresse IP, l'explorateur répond 200 et le RPC renvoie sa hauteur.
#
# TROIS DÉGÂTS, DONT DEUX INVISIBLES
# ----------------------------------
#   1. Le RPC public est injoignable : portefeuilles, bourses et Bite Fast
#      n'ont plus de porte d'entrée, alors que le nœud répond toujours.
#   2. La sonde n6 interroge « https://$DOMAINE/rpc » avec DOMAINE =
#      explorer.coinbosa.com. Elle a donc ouvert l'incident « RPC public muet »
#      le 16 octobre à 04:21 UTC, et le rappel de six heures le republie depuis
#      — dans le canal Telegram, qui est PUBLIC (@Coinbosaofficial).
#   3. Le contrôle du certificat TLS se connectait au même nom. Ne résolvant
#      plus, openssl ne renvoyait rien, « $fin » restait vide et le « if »
#      sautait le contrôle SANS RIEN DIRE : la surveillance du certificat était
#      aveugle depuis le 16 octobre. Un silence pris pour un feu vert — la même
#      famille de panne que le faux vert du 12 août 2026.
#
# CE QUE FAIT CE SCRIPT
# ---------------------
#   · Caddy : publie le MÊME relais JSON-RPC (/rpc en POST, /ws) sous
#     coinbosa.com, qui résout. Mêmes conditions qu'à l'explorateur : POST seul,
#     corps borné à 512 ko, Host posé pour geth, 24 requêtes simultanées au plus.
#     Ce point d'accès reste utile APRÈS la réparation du DNS : il ne dépend
#     d'aucun sous-domaine.
#   · fail2ban : la prison caddy-rpc surveille désormais AUSSI le journal du
#     site. Sans cela, le nouveau chemin /rpc serait le seul à n'être pas
#     protégé contre le flood.
#   · Sonde n6 : essaie les points d'accès l'un après l'autre et ne déclare
#     « RPC public muet » que si AUCUN tiers ne peut lire la chaîne par AUCUNE
#     porte. La hauteur qui sert ensuite à eth_getLogs vient de la porte qui a
#     effectivement répondu.
#   · Certificat : parcourt tous les noms publics, ignore ceux qui ne résolvent
#     pas, et NOMME le cas « aucun nom contrôlable » au lieu de se taire.
#   · Nouvelle sonde : un nom public qui ne résout plus est un incident à part
#     entière, et il est dit comme tel.
#   · Ces deux derniers défauts sont d'INFRASTRUCTURE : ils partent dans le
#     journal et dans Sentry, qui sont privés, et PAS dans le canal Telegram,
#     qui est public. La communauté n'a pas à lire nos pannes internes.
#   · Sentry : trois tentatives espacées au lieu d'une. Les 13, 14 et 16 octobre
#     l'ingestion a répondu 503 et la supervision a écrit « les alertes ne
#     partent PAS » — alors que Telegram et le journal, eux, avaient reçu
#     l'alerte. Le message dit maintenant la vérité.
#   · Le canal Telegram devient configurable par /etc/coinbosa-telegram-canal :
#     y écrire un identifiant de salon privé suffit à sortir les alertes
#     techniques du canal public, sans toucher au code.
#
# CE QUE CE SCRIPT NE FAIT PAS
# ----------------------------
# Il ne répare pas le DNS : l'enregistrement « A explorer → 168.231.113.53 »
# doit être recréé chez le registraire (hPanel Hostinger, zone DNS). Tant qu'il
# manque, l'explorateur reste injoignable par son nom et la nouvelle sonde le
# répète chaque jour dans Sentry.
# ---------------------------------------------------------------------------
set -euo pipefail

CADDY=${CIBLE_CADDY:-/etc/caddy/Caddyfile}
WATCHDOG=${CIBLE_WATCHDOG:-/usr/local/bin/coinbosa-watchdog}
TELEGRAM=${CIBLE_TELEGRAM:-/usr/local/bin/coinbosa-telegram-alerte}
JAIL=${CIBLE_JAIL:-/etc/fail2ban/jail.d/coinbosa-web.conf}
SUFFIXE=avant-rpc-principal
MODE_DEPOT=0

# En mode dépôt on corrige les scripts de base, pour qu'une machine installée
# de zéro parte déjà réparée. Aucun service n'est touché.
if [ -n "${DEPOT:-}" ]; then
  MODE_DEPOT=1
  CADDY="$DEPOT/deploy/10-web.sh"
  WATCHDOG="$DEPOT/deploy/50-monitoring.sh"
  TELEGRAM="$DEPOT/deploy/77-alerte-telegram.sh"
  JAIL="$DEPOT/deploy/21-fail2ban-web.sh"
fi

sauver()     { cp -a "$1" "$1.$SUFFIXE-$(date +%F-%H%M)"; }
restaurer()  {
  local f="$1" dernier
  dernier=$(ls -1t "$f".$SUFFIXE-* 2>/dev/null | head -1 || true)
  if [ -n "$dernier" ]; then cp -a "$dernier" "$f"; echo "  remis : $f  <-  $(basename "$dernier")"
  else echo "  AUCUNE sauvegarde pour $f — rien remis"; fi
}

if [ -n "${ANNULER:-}" ]; then
  echo "== annulation =="
  for f in "$CADDY" "$WATCHDOG" "$TELEGRAM" "$JAIL"; do [ -f "$f" ] && restaurer "$f"; done
  if [ "$MODE_DEPOT" = 0 ]; then
    caddy validate --config "$CADDY" >/dev/null 2>&1 && systemctl reload caddy && echo "  Caddy rechargé"
    systemctl restart fail2ban 2>/dev/null && echo "  fail2ban redémarré"
  fi
  exit 0
fi

for f in "$CADDY" "$WATCHDOG" "$TELEGRAM" "$JAIL"; do
  [ -f "$f" ] || { echo "ABSENT : $f" >&2; exit 1; }
done

# Une sauvegarde AVANT d'ecrire, sinon « ANNULER=1 » ne trouve rien a remettre
# et la marche arriere n'existe que sur le papier. En mode depot, c'est git qui
# tient ce role ; en mode essai, les fichiers sont des copies jetables.
if [ "$MODE_DEPOT" = 0 ] && [ -z "${ESSAI:-}" ]; then
  for f in "$CADDY" "$WATCHDOG" "$TELEGRAM" "$JAIL"; do sauver "$f"; done
  echo "  sauvegardes faites : *.$SUFFIXE-$(date +%F-%H%M)"
fi

# Tout le travail de réécriture est fait par python3 : il remplace des textes
# EXACTS, compte les occurrences, et n'écrit aucun fichier si le compte attendu
# n'est pas au rendez-vous. Un patch qui s'applique « à moitié » sur un fichier
# de supervision est pire que pas de patch du tout.
python3 - "$CADDY" "$WATCHDOG" "$TELEGRAM" "$JAIL" "$MODE_DEPOT" <<'FIN_PYTHON'
import sys, io

caddy, watchdog, telegram, jail, mode_depot = sys.argv[1:6]
mode_depot = mode_depot == "1"
MARQUE = "RELAIS JSON-RPC SOUS LE DOMAINE PRINCIPAL"
rapport = []

def lire(p):
    with io.open(p, encoding="utf-8") as f: return f.read()

def ecrire(p, t):
    # ECRITURE ATOMIQUE, et pas « ouvrir en ecriture ».
    # MESURE DU 18 OCTOBRE 2026 : la premiere version tronquait le fichier sur
    # place. La minuterie de la sonde a demarre une passe a 13:45:01, le fichier
    # a ete reecrit a 13:45:03, et bash — qui relit son script au fil de
    # l'execution — est mort en code 1 au milieu de la passe. On ecrit donc a
    # cote puis on renomme : le processus en cours garde l'ancien inode et
    # termine sa passe normalement, le suivant lit la nouvelle version.
    import os, stat
    etat = os.stat(p)
    tmp = p + ".ecriture-en-cours"
    with io.open(tmp, "w", encoding="utf-8") as f: f.write(t)
    os.chmod(tmp, stat.S_IMODE(etat.st_mode))
    try: os.chown(tmp, etat.st_uid, etat.st_gid)
    except (PermissionError, AttributeError): pass
    os.replace(tmp, p)

def remplacer(texte, avant, apres, attendu, ou):
    n = texte.count(avant)
    if n != attendu:
        raise SystemExit("ABANDON : %s — motif attendu %d fois, trouve %d fois :\n%s"
                         % (ou, attendu, n, avant[:160]))
    return texte.replace(avant, apres)

# ---------------------------------------------------------------- 1. Caddy
RELAIS = '''
    # >>> ''' + MARQUE + ''' <<<
    # Le 15 octobre 2026, explorer.coinbosa.com a disparu de la zone DNS : le
    # relais public est devenu injoignable alors que le nœud repondait toujours.
    # On publie donc le MEME relais sous le nom qui resout, aux MEMES conditions
    # qu'a l'explorateur — POST seul, corps borne, Host pose pour geth, plafond
    # de travail simultane. Un point d'acces qui ne depend d'aucun sous-domaine.
    @rpc_post {
        path /rpc
        method POST
    }
    handle @rpc_post {
        # geth sert son API JSON-RPC a la RACINE (/), pas sur /rpc : sans cette
        # reecriture il repond 404 et le relais semble branche sans rien rendre.
        rewrite * /
        request_body {
            max_size 512KB
        }
        reverse_proxy 127.0.0.1:8547 {
            transport http {
                # Memes bornes que le relais de l'explorateur : mesure sur 11 536
                # requetes reelles, mediane 1,09 ms mais p99,9 a 2,13 s. Borner la
                # SIMULTANEITE, pas le nombre, protege les 4 cœurs que le
                # validateur partage avec le RPC.
                max_conns_per_host 24
                dial_timeout 2s
                response_header_timeout 15s
            }
            # geth verifie l'en-tete Host (--http.vhosts) contre le « DNS
            # rebinding » : c'est Caddy qui pose le Host attendu.
            header_up Host {upstream_hostport}
        }
    }
    @ws {
        path /ws
        header Connection *Upgrade*
        header Upgrade    websocket
    }
    handle @ws {
        rewrite * /
        reverse_proxy 127.0.0.1:8548 {
            header_up Host {upstream_hostport}
        }
    }
    handle /ws* {
        respond "method not allowed" 405
    }
    handle /rpc* {
        respond "method not allowed" 405
    }

'''

t = lire(caddy)
if MARQUE in t:
    rapport.append("Caddy      : deja en place, rien a faire")
else:
    ancre = "    handle_path /whitepaper* {"
    t = remplacer(t, ancre, RELAIS.lstrip("\n") + ancre, 1, caddy)
    ecrire(caddy, t); rapport.append("Caddy      : relais /rpc et /ws ajoutes sous coinbosa.com")

# ------------------------------------------------------------- 2. fail2ban
t = lire(jail)
# Le test d'idempotence porte sur la prison caddy-rpc ELLE-MEME. Premiere version
# de ce script : il cherchait « deux journaux sur deux lignes » n'importe ou dans
# le fichier — or la prison caddy-status en avait deja, et le volet fail2ban se
# declarait « deja en place » sans avoir rien fait. Un patch qui annonce un
# travail qu'il n'a pas fait est un mensonge dans un journal de deploiement.
# La prison caddy-rpc ne surveillait que le journal de l'explorateur. Le nouveau
# chemin /rpc ecrit dans celui du site : sans cette ligne, il serait le seul
# point d'acces JSON-RPC non protege contre le flood.
avant = "filter   = caddy-rpc\nlogpath  = /var/log/caddy/explorer-access.log"
if avant not in t:
    rapport.append("fail2ban   : deja en place, rien a faire")
else:
    apres = ("filter   = caddy-rpc\n"
             "# Deux journaux : le relais de l'explorateur ET celui du domaine principal,\n"
             "# qui sert le meme /rpc depuis la disparition DNS du 15 octobre 2026. Un\n"
             "# chemin JSON-RPC non surveille est un trou dans la protection anti-flood.\n"
             "logpath  = /var/log/caddy/explorer-access.log\n"
             "           /var/log/caddy/site-access.log")
    t = remplacer(t, avant, apres, 1, jail)
    ecrire(jail, t); rapport.append("fail2ban   : prison caddy-rpc etendue au journal du site")

# ------------------------------------------------------------- 3. watchdog
t = lire(watchdog)
if "RPC_PUBLICS" in t:
    rapport.append("watchdog   : deja en place, rien a faire")
else:
    # 3a. les points d'acces et les noms publics
    t = remplacer(t, "DOMAINE=explorer.coinbosa.com\n",
'''DOMAINE=explorer.coinbosa.com
# Points d'acces publics au JSON-RPC, dans l'ordre d'essai. Une sonde qui
# n'interroge qu'UN SEUL nom confond « la chaine est illisible » et « ce nom-la
# n'existe plus » : le 16 octobre 2026 elle a ouvert « RPC public muet » parce
# que explorer.coinbosa.com avait disparu de la zone DNS, pendant que le nœud
# repondait normalement. On essaie donc chaque porte, et on ne declare le defaut
# que si AUCUNE ne repond.
RPC_PUBLICS="${COINBOSA_RPC_PUBLICS:-https://coinbosa.com/rpc https://explorer.coinbosa.com/rpc}"
# Noms publics a surveiller : resolution DNS et certificat TLS.
NOMS_PUBLICS="${COINBOSA_NOMS_PUBLICS:-coinbosa.com explorer.coinbosa.com}"
''', 1, watchdog)

    # 3b. alerte discrete : journal + Sentry, PAS le canal Telegram public
    t = remplacer(t, "\nhauteur() {",
'''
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

hauteur() {''', 1, watchdog)

    # 3c. certificat : tous les noms, et l'impossibilite de controler est nommee
    t = remplacer(t,
'''fin=$(echo | timeout 15 openssl s_client -connect "$DOMAINE:443" -servername "$DOMAINE" 2>/dev/null \\
      | openssl x509 -noout -enddate 2>/dev/null | cut -d= -f2)
if [ -n "${fin:-}" ]; then
  reste=$(( ( $(date -d "$fin" +%s 2>/dev/null || echo 0) - $(date +%s) ) / 86400 ))
  [ "$reste" -lt "$CERT_JOURS" ] 2>/dev/null && alerte error "certificat TLS expire bientot" "$reste jours restants ($DOMAINE)"
fi''',
'''# MESURE DU 18 OCTOBRE 2026 : ce controle ne regardait qu'explorer.coinbosa.com.
# Ce nom ayant disparu du DNS, openssl ne se connectait plus, $fin restait vide,
# et le « if » sautait tout le controle SANS RIEN DIRE — la surveillance du
# certificat etait aveugle depuis le 16 octobre. Un silence pris pour un feu
# vert : exactement la famille de panne du faux vert du 12 aout 2026. On
# parcourt donc tous les noms publics, et « aucun nom controlable » est un
# defaut qu'on NOMME au lieu de le taire.
cert_controles=0
for nom in $NOMS_PUBLICS; do
  getent hosts "$nom" >/dev/null 2>&1 || continue
  fin=$(echo | timeout 15 openssl s_client -connect "$nom:443" -servername "$nom" 2>/dev/null \\
        | openssl x509 -noout -enddate 2>/dev/null | cut -d= -f2)
  [ -n "${fin:-}" ] || continue
  cert_controles=$(( cert_controles + 1 ))
  reste=$(( ( $(date -d "$fin" +%s 2>/dev/null || echo 0) - $(date +%s) ) / 86400 ))
  if [ "$reste" -lt "$CERT_JOURS" ] 2>/dev/null; then
    alerte error "certificat TLS expire bientot" "$reste jours restants ($nom)"
  fi
done
if [ "$cert_controles" = 0 ]; then
  alerte_discrete error "surveillance TLS aveugle" \\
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
    alerte_discrete error "nom public absent du DNS" \\
      "$nom ne resout plus — recreer l'enregistrement A vers l'IP publique dans la zone DNS du registraire"
  fi
done''', 1, watchdog)

    # 3d. la sonde essaie chaque porte
    t = remplacer(t,
'''hex_h=$(curl -s -X POST "https://$DOMAINE/rpc" -H 'content-type: application/json' \\
  -d '{"jsonrpc":"2.0","id":1,"method":"eth_blockNumber","params":[]}' -m 20 \\
  | sed -n 's/.*"result"[[:space:]]*:[[:space:]]*"\\([^"]*\\)".*/\\1/p')''',
'''hex_h=""; RPC_UTILISE=""; RPC_ESSAYES=""
for porte in $RPC_PUBLICS; do
  RPC_ESSAYES="${RPC_ESSAYES:+$RPC_ESSAYES, }$porte"
  hex_h=$(curl -s -X POST "$porte" -H 'content-type: application/json' \\
    -d '{"jsonrpc":"2.0","id":1,"method":"eth_blockNumber","params":[]}' -m 20 \\
    | sed -n 's/.*"result"[[:space:]]*:[[:space:]]*"\\([^"]*\\)".*/\\1/p')
  # Une porte qui repond suffit : un tiers peut lire la chaine. On garde LAQUELLE,
  # car la suite de la sonde doit interroger la meme — melanger deux points
  # d'acces ferait porter la mesure sur deux chemins differents.
  if [ -n "${hex_h:-}" ]; then RPC_UTILISE="$porte"; break; fi
done''', 1, watchdog)

    t = remplacer(t,
'''  alerte_transitoire error "RPC public muet" "eth_blockNumber sans reponse sur https://$DOMAINE/rpc"''',
'''  alerte_transitoire error "RPC public muet" "eth_blockNumber sans reponse sur AUCUN point d'acces public : $RPC_ESSAYES"''', 1, watchdog)

    t = remplacer(t, '''  rep=$(curl -s -X POST "https://$DOMAINE/rpc" -H 'content-type: application/json' \\''',
                     '''  rep=$(curl -s -X POST "$RPC_UTILISE" -H 'content-type: application/json' \\''', 1, watchdog)

    # 3e. Sentry : trois tentatives, et un message qui dit la verite
    t = remplacer(t,
'''  case "$code" in
    200|201|202) ;;
    *) logger -t coinbosa-watchdog -p daemon.crit \\
         "CANAL D ALERTE HORS SERVICE — Sentry a repondu $code. Les alertes ne partent PAS." ;;
  esac''',
'''  # Les 13, 14 et 16 octobre 2026, l'ingestion Sentry a repondu 503 — une panne
  # passagere de leur cote — et la supervision a ecrit « les alertes ne partent
  # PAS ». C'etait FAUX : le journal et Telegram avaient recu l'alerte. Un
  # message d'alarme inexact use la confiance aussi surement qu'un silence.
  # Deux essais de plus, espaces, puis un constat exact.
  local essai=1
  while [ "$essai" -lt 3 ]; do
    case "$code" in 200|201|202) break ;; esac
    sleep $(( essai * 3 ))
    code=$(printf 'header = "X-Sentry-Auth: Sentry sentry_version=7, sentry_client=coinbosa-watchdog/1.0, sentry_key=%s"\\n' "$cle" \\
      | curl -sS --config - --max-time 10 -o /dev/null -w '%{http_code}' -X POST "$url" \\
      -H "Content-Type: application/json" \\
      --data "$charge" 2>/dev/null || echo 000)
    essai=$(( essai + 1 ))
  done
  case "$code" in
    200|201|202) ;;
    *) logger -t coinbosa-watchdog -p daemon.crit \\
         "SENTRY REFUSE (HTTP $code apres $essai essais) — l alerte « $titre » est bien partie dans le journal et dans Telegram, mais PAS dans Sentry." ;;
  esac''', 1, watchdog)

    ecrire(watchdog, t)
    rapport.append("watchdog   : sonde multi-portes, certificat sur tous les noms, sonde DNS, Sentry en 3 essais")

# ------------------------------------------------------------- 4. Telegram
t = lire(telegram)
if "TELEGRAM_MUET" in t:
    rapport.append("Telegram   : deja en place, rien a faire")
else:
    avant = 'CANAL="${TELEGRAM_CANAL:-@Coinbosaofficial}"'
    apres = '''# Le canal par defaut est PUBLIC. Les alertes techniques y sont lisibles par
# toute la communaute : ecrire un identifiant de salon prive dans
# /etc/coinbosa-telegram-canal suffit a les y envoyer a la place, sans toucher
# au code ni redeployer.
CANAL="${TELEGRAM_CANAL:-$(cat /etc/coinbosa-telegram-canal 2>/dev/null | tr -d '\\r\\n')}"
CANAL="${CANAL:-@Coinbosaofficial}"'''
    n = t.count(avant)
    if n == 0:
        rapport.append("Telegram   : ligne CANAL introuvable — NON MODIFIE (a verifier)")
    else:
        t = remplacer(t, avant, apres, n, telegram)
        avant2 = "envoyer() {  # $1 = texte\n  local t"
        apres2 = ("envoyer() {  # $1 = texte\n"
                  "  # TELEGRAM_MUET=1 : l'incident est suivi normalement (premiere\n"
                  "  # occurrence, rappels, resolution) mais RIEN n'est publie. C'est ce qui\n"
                  "  # permet de surveiller une panne d'infrastructure sans l'annoncer dans un\n"
                  "  # canal public.\n"
                  '  [ "${TELEGRAM_MUET:-0}" = 1 ] && return 0\n'
                  "  local t")
        t = remplacer(t, avant2, apres2, 1, telegram)

        # Un incident qu'on ne publie PAS ne doit pas voir sa RESOLUTION publiee :
        # sans cette memoire, le canal public recevrait un 🟢 « resolu : nom public
        # absent du DNS » pour un rouge que personne n'y a jamais lu. On inscrit donc
        # l'etat de publication dans le fichier d'incident, 4e ligne.
        avant3 = '''      printf '%s\\n%s\\n%s\\n' "$titre" "$maintenant" "$maintenant" > "$f"'''
        apres3 = '''      # 4e ligne : « muet » si cet incident ne doit pas etre publie (panne
      # d'infrastructure, canal public). Les incidents deja ouverts n'ont que
      # trois lignes : la 4e est alors vide, donc « publie » — c'est le bon
      # comportement pour une panne que le canal a reellement annoncee.
      printf '%s\\n%s\\n%s\\n%s\\n' "$titre" "$maintenant" "$maintenant" \\
        "$([ "${TELEGRAM_MUET:-0}" = 1 ] && echo muet || echo publie)" > "$f"'''
        t = remplacer(t, avant3, apres3, 1, telegram)

        avant4 = '''      titre=$(sed -n 1p "$f"); depuis=$(sed -n 2p "$f" 2>/dev/null || echo 0)
      duree=$(( ($(date +%s) - depuis) / 60 ))
      rm -f "$f"
      envoyer "'''
        apres4 = '''      titre=$(sed -n 1p "$f"); depuis=$(sed -n 2p "$f" 2>/dev/null || echo 0)
      publication=$(sed -n 4p "$f" 2>/dev/null)
      duree=$(( ($(date +%s) - depuis) / 60 ))
      rm -f "$f"
      # Jamais annonce, donc jamais « resolu » : on ferme l'incident dans le
      # journal, sans rien publier.
      if [ "${publication:-publie}" = muet ]; then
        logger -t coinbosa-telegram "resolu sans publication : $titre apres ${duree} min"
        continue
      fi
      envoyer "'''
        t = remplacer(t, avant4, apres4, 1, telegram)

        ecrire(telegram, t)
        rapport.append("Telegram   : canal configurable par fichier, et mode muet pour l'infrastructure")

print("\n".join("  " + l for l in rapport))
FIN_PYTHON

echo
# Essai sur des copies : on s'arrete avant de toucher a un service. C'est ainsi
# qu'on prouve que les motifs s'appliquent AVANT de corriger la machine reelle.
if [ -n "${ESSAI:-}" ]; then
  echo "== essai : copies corrigees, aucun service touche =="
  exit 0
fi

if [ "$MODE_DEPOT" = 1 ]; then
  echo "== mode depot : scripts de base corriges, aucun service touche =="
  exit 0
fi

echo "== verification et rechargement =="
caddy validate --config "$CADDY" >/dev/null 2>&1 || { echo "Caddyfile INVALIDE — on remet la version precedente" >&2; restaurer "$CADDY"; exit 1; }
echo "  Caddyfile valide"
systemctl reload caddy && echo "  Caddy recharge"
bash -n "$WATCHDOG"  && echo "  watchdog : syntaxe correcte"
bash -n "$TELEGRAM"  && echo "  script d'alerte : syntaxe correcte"
fail2ban-client --test >/dev/null 2>&1 || true
systemctl restart fail2ban && echo "  fail2ban redemarre"

echo
echo "== preuve =="
for porte in https://coinbosa.com/rpc https://explorer.coinbosa.com/rpc; do
  rep=$(curl -s -X POST "$porte" -H 'content-type: application/json' \
    -d '{"jsonrpc":"2.0","id":1,"method":"eth_blockNumber","params":[]}' -m 15 || true)
  printf "  %-36s %s\n" "$porte" "${rep:-<aucune reponse>}"
done
printf "  %-36s %s\n" "GET /rpc (doit etre refuse)" "$(curl -s -o /dev/null -w '%{http_code}' https://coinbosa.com/rpc -m 10 || true)"
echo "  prisons : $(fail2ban-client status 2>/dev/null | tail -1)"
