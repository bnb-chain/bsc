#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# Coinbosa — surveiller ce qui peut ARRETER la chaine.
#
#   sudo bash 88-surveillance-validateurs.sh            # applique
#   sudo ANNULER=1 bash 88-surveillance-validateurs.sh  # remet la version precedente
#   ESSAI=1 CIBLE=/chemin/copie bash 88-...sh           # repete sur une copie
#
# CE QUI MANQUAIT — constat du 29 octobre 2026
# --------------------------------------------
# La sonde ne regardait JAMAIS qui produit les blocs. Mesure faite sur le script
# installe : zero occurrence de « miner », « ValidatorSetUpdated », « finalized »
# ou « extraData ». Elle surveillait la hauteur, les services, le disque, le
# certificat et le RPC public — tout sauf le seul evenement qui arrete cette
# chaine definitivement.
#
# POURQUOI C'EST LE RISQUE DOMINANT
# ---------------------------------
# Parlia exige ⌊N/2⌋+1 scelleurs DISTINCTS et EN LIGNE :
#   consensus/parlia/snapshot.go:243  minerHistoryCheckLen() = (len(Validators)/2+1)*TurnLength-1
# avec TurnLength=1 fige (parlia.go:65 ; le fork Bohr n'est pas active dans le
# genesis, donc parseTurnLength ne rend jamais de valeur). Donc :
#   N=1 -> 1 scelleur     N=2 -> 2     N=3 -> 2     N=4 -> 3     N=6 -> 4
# Passer de 1 a 2 alors qu'un seul noeud scelle arrete la chaine au bloc qui SUIT
# le bloc d'epoch : le scelleur unique a « signe recemment », et la fenetre qui
# l'autoriserait a nouveau n'avance qu'en produisant des blocs. C'est un point
# fixe. Et comme plus aucun bloc n'est produit, AUCUNE transaction corrective
# n'est minable : l'operation ne se defait pas on-chain.
#
# OU REGARDER, ET POURQUOI PAS AILLEURS
# -------------------------------------
# L'extraData du bloc d'epoch ne montre le changement qu'au moment ou il prend
# effet — 5 secondes avant l'arret. Le CONTRAT, lui, change des que la
# transaction du gouverneur est minee, soit jusqu'a 199 blocs plus tot : 16 min
# 35 s pour reagir. C'est donc le contrat 0x…1000 qu'on interroge, par
# numOfValidators() (selecteur 0x1e526e45, verifie : repond 1 aujourd'hui).
#
# CE QU'ON NE SURVEILLE PAS, ET POURQUOI
# --------------------------------------
# La finalite rapide n'est PAS active sur cette chaine : mesure du 29 octobre,
# eth.getBlock("finalized").number = 0 et "safe" = 0. Alerter sur son absence
# produirait une fausse alarme permanente. On n'alerte donc que sur une
# REGRESSION de ce numero — le seul cas qui serait anormal.
#
# LES VALEURS ATTENDUES SONT DANS UN FICHIER, PAS DANS LE CODE
# ------------------------------------------------------------
# /etc/coinbosa-validateurs-attendus. Le jour ou tu ajoutes legitimement un
# validateur, tu mets ce fichier a jour et l'alerte se resout d'elle-meme. Sans
# ce fichier, une extension voulue hurlerait toutes les six heures.
# ---------------------------------------------------------------------------
set -euo pipefail

CIBLE=${CIBLE:-/usr/local/bin/coinbosa-watchdog}
ATTENDUS=${ATTENDUS:-/etc/coinbosa-validateurs-attendus}
SUFFIXE=avant-surveillance-validateurs

if [ -n "${ANNULER:-}" ]; then
  d=$(ls -1t "$CIBLE".$SUFFIXE-* 2>/dev/null | head -1 || true)
  [ -n "$d" ] || { echo "aucune sauvegarde a remettre" >&2; exit 1; }
  cp -a "$d" "$CIBLE"; bash -n "$CIBLE"
  echo "remis : $CIBLE <- $(basename "$d")"; exit 0
fi

[ -f "$CIBLE" ] || { echo "ABSENT : $CIBLE" >&2; exit 1; }

if [ -z "${ESSAI:-}" ]; then
  cp -a "$CIBLE" "$CIBLE.$SUFFIXE-$(date +%F-%H%M)"
  echo "  sauvegarde : $CIBLE.$SUFFIXE-$(date +%F-%H%M)"
  if [ ! -f "$ATTENDUS" ]; then
    cat > "$ATTENDUS" <<'ATT'
# Valeurs attendues du jeu de validateurs Coinbosa.
# Mets ce fichier a jour quand tu ajoutes un validateur VOLONTAIREMENT : sinon
# la sonde alertera toutes les six heures, et elle aura raison de le faire.
NB_ATTENDU=1
# Liste separee par des espaces, en minuscules.
SCELLEURS_ATTENDUS="0x3986d6b31ec55043ceaaf25f5ddea53517cbba50"
ATT
    chmod 644 "$ATTENDUS"
    echo "  cree : $ATTENDUS (NB_ATTENDU=1)"
  else echo "  $ATTENDUS existe deja, conserve"; fi
fi

python3 - "$CIBLE" <<'FIN_PYTHON'
import io, os, stat, sys
p = sys.argv[1]
t = io.open(p, encoding="utf-8").read()

if "sonde n7" in t:
    print("  sonde n7 deja presente, rien a faire")
    raise SystemExit(0)

SONDE = r'''# --- 7. le jeu de validateurs, et qui scelle REELLEMENT (sonde n7) -----------
# Jusqu'au 29 octobre 2026, ce script ne regardait jamais qui produit les blocs.
# Or le seul evenement qui arrete definitivement cette chaine est un changement
# du jeu de validateurs : Parlia exige ⌊N/2⌋+1 scelleurs DISTINCTS et EN LIGNE
# (consensus/parlia/snapshot.go:243, TurnLength=1 fige). Passer de 1 a 2 avec un
# seul noeud qui scelle arrete la chaine au bloc suivant le bloc d'epoch, et
# AUCUNE transaction corrective n'est alors minable.
#
# On interroge le CONTRAT et non l'entete du bloc : le contrat change des que la
# transaction du gouverneur est minee — jusqu'a 199 blocs avant que le changement
# ne prenne effet, soit 16 min 35 s pour reagir. L'extraData, elle, ne le montre
# que 5 secondes avant l'arret.
VALSET=0x0000000000000000000000000000000000001000
SEL_NB=0x1e526e45    # numOfValidators()
ATTENDUS=/etc/coinbosa-validateurs-attendus
NB_ATTENDU=1
SCELLEURS_ATTENDUS="0x3986d6b31ec55043ceaaf25f5ddea53517cbba50"
[ -r "$ATTENDUS" ] && . "$ATTENDUS"

nb_brut=$(sudo -u "$NODE_USER" "$GETH" attach --exec \
  "eth.call({to:\"$VALSET\",data:\"$SEL_NB\"})" "$NODE_IPC" 2>/dev/null | tr -d '"')
nb=""
case "${nb_brut:-}" in
  0x*[!0-9a-fA-F]*) ;;
  0x*) nb=$(( nb_brut )) 2>/dev/null || nb="" ;;
esac

if [ -z "${nb:-}" ]; then
  # Ne pas confondre « je n'ai pas pu lire » et « le jeu a change ».
  alerte_transitoire error "jeu de validateurs illisible" \
    "eth_call numOfValidators() sur $VALSET n'a pas rendu de quantite exploitable (<${nb_brut:0:24}>)"
elif [ "$nb" != "$NB_ATTENDU" ]; then
  prochain_epoch=$(( ( ${hn:-0} / 200 + 1 ) * 200 ))
  requis=$(( nb / 2 + 1 ))
  alerte fatal "JEU DE VALIDATEURS MODIFIE" \
    "le contrat declare $nb validateur(s) la ou $NB_ATTENDU est attendu. Parlia exigera $requis scelleur(s) DISTINCTS et EN LIGNE a partir du bloc d'epoch $prochain_epoch. Si tous ne scellent pas, la chaine S'ARRETE au bloc suivant et c'est IRREVERSIBLE on-chain. Si ce changement est VOULU, mets $ATTENDUS a jour ; sinon il reste environ $(( (prochain_epoch - ${hn:-0}) * 5 / 60 )) min pour agir."
fi

# Qui a scelle le dernier bloc. Un scelleur inconnu signifie soit un validateur
# ajoute sans que ce fichier le sache, soit quelque chose de plus grave.
scelleur=$(sudo -u "$NODE_USER" "$GETH" attach --exec \
  'eth.getBlock("latest").miner' "$NODE_IPC" 2>/dev/null | tr -d '"' | tr 'A-Z' 'a-z')
if [ -n "${scelleur:-}" ]; then
  connu=0
  for a in $SCELLEURS_ATTENDUS; do
    [ "$(echo "$a" | tr 'A-Z' 'a-z')" = "$scelleur" ] && connu=1
  done
  if [ "$connu" = 0 ]; then
    alerte error "SCELLEUR INCONNU" \
      "le bloc ${hn:-?} a ete scelle par $scelleur, qui n'est pas dans $ATTENDUS"
  fi
fi

# Finalite rapide : elle N'EST PAS active sur cette chaine (mesure du 29 octobre :
# finalized = 0, safe = 0). On n'alerte donc PAS sur son absence, ce qui serait
# une fausse alarme permanente — seulement sur un RECUL, qui serait anormal.
FINAL=/var/lib/coinbosa-monitoring/dernier-finalized
fin_num=$(sudo -u "$NODE_USER" "$GETH" attach --exec \
  'var b=eth.getBlock("finalized"); b === null ? 0 : b.number' "$NODE_IPC" 2>/dev/null | tr -cd '0-9')
if [ -n "${fin_num:-}" ]; then
  precedent_fin=$(cat "$FINAL" 2>/dev/null | tr -cd '0-9')
  if [ -n "${precedent_fin:-}" ] && [ "$fin_num" -lt "$precedent_fin" ] 2>/dev/null; then
    alerte fatal "FINALITE EN RECUL" \
      "le bloc finalise est passe de $precedent_fin a $fin_num — un recul de la finalite n'a aucune explication benigne" ponctuel
  fi
  echo "$fin_num" > "$FINAL" 2>/dev/null || true
fi

'''

ancre = "# Battement de coeur quotidien."
assert t.count(ancre) == 1, "ancre du battement quotidien absente ou multiple"
t = t.replace(ancre, SONDE + ancre, 1)

etat = os.stat(p); tmp = p + ".ecriture-en-cours"
with io.open(tmp, "w", encoding="utf-8") as f: f.write(t)
os.chmod(tmp, stat.S_IMODE(etat.st_mode))
try: os.chown(tmp, etat.st_uid, etat.st_gid)
except (PermissionError, AttributeError): pass
os.replace(tmp, p)
print("  sonde n7 ajoutee : jeu de validateurs, scelleur, recul de finalite")
FIN_PYTHON

bash -n "$CIBLE" && echo "  syntaxe du watchdog : correcte"
[ -n "${ESSAI:-}" ] && { echo "== essai : copie corrigee, aucun service touche =="; exit 0; }

echo
echo "== preuve : une passe complete, en direct =="
systemctl start coinbosa-watchdog.service 2>/dev/null || true
sleep 6
echo "  resultat de l unite : $(systemctl show coinbosa-watchdog.service -p Result --value)"
journalctl -u coinbosa-watchdog --since '1 min ago' --no-pager -o cat 2>/dev/null \
  | grep -viE 'pam_unix|sudo\[|session (opened|closed)|Starting|Finished|Deactivated|Consumed' | tail -6 | sed 's/^/    /'
echo "  (aucune ligne d'alerte = la sonde voit un jeu conforme)"
echo "  valeurs attendues : $(grep -E '^NB_ATTENDU|^SCELLEURS' "$ATTENDUS" | tr '\n' ' ')"
