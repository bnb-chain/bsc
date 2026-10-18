#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# Coinbosa — l'aide Telegram avait perdu deux de ses quatre modes.
#
#   sudo bash 87-aide-modes-manquants.sh            # applique
#   sudo ANNULER=1 bash 87-aide-modes-manquants.sh  # remet la version precedente
#   ESSAI=1 CIBLE_AIDE=/chemin/copie bash 87-...sh  # repete sur une copie
#
# MESURE DU 18 OCTOBRE 2026
# -------------------------
# /usr/local/bin/coinbosa-telegram-alerte n'acceptait plus que « signaler » et
# « passe-finie ». Sa ligne d'usage le disait :
#
#     usage: ... signaler <niveau> <titre> <detail> | passe-finie
#
# Or la sonde l'appelle AUSSI avec « noter » (ligne 42 : mode=noter quand la
# nature est « ponctuel ») et avec « maintenir » (ligne 141, fenetre de
# maintenance). Les deux appels finissent par « 2>/dev/null || true » : ils
# echouaient en code 1 et le silence etait avale.
#
# CE QUI ETAIT PERDU
# ------------------
#   · « REMBOBINAGE DETECTE », niveau fatal — sur une chaine a un seul
#     producteur, c'est l'incident le plus grave qui existe. Il n'arrivait PAS
#     dans Telegram.
#   · le battement quotidien, niveau info — la preuve que le canal fonctionne.
#     Sans lui, le silence est ambigu : tout va bien, ou le canal est mort ?
#   · « maintenir » : pendant la fenetre de maintenance, un incident tu n'etait
#     plus marque « vu pendant cette passe ». A la fin de la passe il etait donc
#     declare RESOLU — un 🟢 sur une panne toujours en cours. C'est le faux vert
#     exact que ce depot traque partout ailleurs.
#
# Les deux branches sont reprises telles quelles de deploy/77-alerte-telegram.sh,
# qui reste la source de verite. deploy/81-alerte-ponctuelle.sh refuse d'ailleurs
# de s'appliquer si l'aide ne les connait pas : c'est cette garde qui a permis de
# comprendre que l'aide installee avait regresse par rapport au depot.
# ---------------------------------------------------------------------------
set -euo pipefail

AIDE=${CIBLE_AIDE:-/usr/local/bin/coinbosa-telegram-alerte}
SUFFIXE=avant-modes-manquants

if [ -n "${ANNULER:-}" ]; then
  dernier=$(ls -1t "$AIDE".$SUFFIXE-* 2>/dev/null | head -1 || true)
  [ -n "$dernier" ] || { echo "aucune sauvegarde a remettre" >&2; exit 1; }
  cp -a "$dernier" "$AIDE"; bash -n "$AIDE"
  echo "remis : $AIDE <- $(basename "$dernier")"; exit 0
fi

[ -f "$AIDE" ] || { echo "ABSENT : $AIDE" >&2; exit 1; }
if [ -z "${ESSAI:-}" ]; then
  cp -a "$AIDE" "$AIDE.$SUFFIXE-$(date +%F-%H%M)"
  echo "  sauvegarde : $AIDE.$SUFFIXE-$(date +%F-%H%M)"
fi

python3 - "$AIDE" <<'FIN_PYTHON'
import io, os, stat, sys
p = sys.argv[1]
t = io.open(p, encoding="utf-8").read()

if "\n  noter)" in t and "\n  maintenir)" in t:
    print("  aide : les quatre modes sont deja presents, rien a faire")
    raise SystemExit(0)

BRANCHES = '''  noter)
    # Un evenement : un seul message, aucun etat cree, aucune resolution a venir.
    niveau="${2:-info}"; titre="${3:-sans titre}"; detail="${4:-}"
    case "$niveau" in info) icone='ℹ️' ;; *) icone='\U0001f7e0' ;; esac
    envoyer "$icone Coinbosa — $titre
$detail"
    ;;

  maintenir)
    # « Cet etat est toujours la, mais je ne notifie pas maintenant. »
    # Sans cette branche, taire un incident pendant la fenetre de maintenance
    # reviendrait a le declarer resolu a la fin de la passe : le faux vert exact
    # que ce depot traque partout ailleurs.
    k=$(cle "${2:-sans titre}")
    if [ -f "$ETAT/actives/$k" ]; then : > "$ETAT/passe/$k"; fi
    ;;

'''

ancre = "  passe-finie)"
assert t.count(ancre) == 1, "ancre « passe-finie) » absente ou multiple"
t = t.replace(ancre, BRANCHES + ancre, 1)

vieil_usage = '''  *) echo "usage: $0 signaler <niveau> <titre> <detail> | passe-finie" >&2; exit 1 ;;'''
neuf_usage  = '''  *) echo "usage: $0 {signaler|noter} <niveau> <titre> <detail> | maintenir <titre> | passe-finie" >&2; exit 1 ;;'''
if t.count(vieil_usage) == 1:
    t = t.replace(vieil_usage, neuf_usage, 1)
    print("  aide : ligne d'usage remise a jour")
else:
    print("  aide : ligne d'usage deja correcte ou differente — laissee telle quelle")

# Ecriture atomique : le script peut etre appele par une passe en cours.
etat = os.stat(p); tmp = p + ".ecriture-en-cours"
with io.open(tmp, "w", encoding="utf-8") as f: f.write(t)
os.chmod(tmp, stat.S_IMODE(etat.st_mode))
try: os.chown(tmp, etat.st_uid, etat.st_gid)
except (PermissionError, AttributeError): pass
os.replace(tmp, p)
print("  aide : modes « noter » et « maintenir » restaures")
FIN_PYTHON

bash -n "$AIDE" && echo "  aide : syntaxe correcte"
echo "  modes acceptes : $(grep -cE '^  (signaler|noter|maintenir|passe-finie)\)' "$AIDE") / 4"

[ -n "${ESSAI:-}" ] && { echo "== essai : copie corrigee, rien d'autre =="; exit 0; }

echo
echo "== preuves =="
# 1. « maintenir » sur un incident inexistant ne doit rien creer ni rien publier.
"$AIDE" maintenir "incident qui n existe pas" && echo "  maintenir : accepte, code 0"
# 2. « noter » publie UN message et ne cree AUCUN etat.
avant=$(ls -1 /var/lib/coinbosa-alertes/actives/ 2>/dev/null | wc -l | tr -d ' ')
"$AIDE" noter info "canal d alerte deplace" \
"Les alertes techniques de Coinbosa arrivent desormais ici, et plus dans le groupe public.

La panne est reglee : explorer.coinbosa.com avait disparu de la zone DNS ; l enregistrement A est revenu, l explorateur et le RPC public repondent. Le JSON-RPC est desormais servi AUSSI par https://coinbosa.com/rpc, qui ne depend d aucun sous-domaine.

Deux trous de surveillance corriges au passage : le controle du certificat TLS etait aveugle depuis le 16 octobre, et l alerte de rembobinage de chaine n arrivait jamais dans Telegram." \
  && echo "  noter : message publie, code 0"
apres=$(ls -1 /var/lib/coinbosa-alertes/actives/ 2>/dev/null | wc -l | tr -d ' ')
echo "  incidents actifs avant/apres « noter » : $avant/$apres (doit etre identique)"
echo "  canal utilise : $(cat /etc/coinbosa-telegram-canal 2>/dev/null || echo '@Coinbosaofficial (defaut)')"
