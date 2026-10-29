#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# Coinbosa — l'arret propre nocturne ne doit jamais casser le quorum.
#
#   sudo bash 89-journal-quorum.sh            # applique
#   sudo ANNULER=1 bash 89-journal-quorum.sh  # remet la version precedente
#   ESSAI=1 CIBLE=/chemin/copie bash 89-...sh # repete sur une copie
#
# LE PROBLEME — latent aujourd'hui, mortel des le 2e validateur
# -------------------------------------------------------------
# /usr/local/bin/coinbosa-journal redemarre le nœud PUIS le validateur chaque
# nuit vers 04:20. Sa raison d'etre est bonne : sous le schema d'etat « path »,
# l'etat n'atteint le disque qu'a l'arret propre, et sans arret propre planifie
# la perte apres une coupure brutale derive sans limite (neuf jours constates le
# 19 aout 2026). On ne supprime donc PAS ce redemarrage.
#
# Mais a plusieurs validateurs, Parlia exige ⌊N/2⌋+1 scelleurs DISTINCTS et EN
# LIGNE (consensus/parlia/snapshot.go:243, TurnLength=1 fige). Couper un
# validateur retire un scelleur :
#     N=2 -> 2 exiges : la chaine CESSE de produire pendant tout le redemarrage,
#            et si le validateur ne revient pas, l'arret devient definitif ;
#     N=4 -> 3 exiges : couper un seul laisse 3, la chaine continue.
# Le redemarrage nocturne tel quel tuerait donc une chaine a 2 validateurs des
# la premiere nuit.
#
# SECOND DEFAUT, PLUS SOURNOIS : UN FAUX VERT
# -------------------------------------------
# Le critere de succes actuel est « la hauteur a STRICTEMENT augmente ». A un
# seul validateur c'est une preuve : lui seul peut produire. A plusieurs, la
# hauteur monte grace aux AUTRES — meme si celui qu'on vient de redemarrer est
# mort et ne scellera plus jamais. Le controle passerait au vert sur un
# validateur eteint. C'est exactement le faux vert que ce script avait ete ecrit
# pour attraper, retourne contre lui.
#
# CE QUE FAIT CE CORRECTIF
# ------------------------
#   1. Avant de redemarrer LE VALIDATEUR, il compte les scelleurs vivants AUTRES
#      que lui. Si leur nombre est inferieur a ⌊N/2⌋+1, il REPORTE le
#      redemarrage et alerte. Une borne de perte qui derive vaut mieux qu'une
#      chaine arretee.
#   2. A N>1, le succes n'est plus « la hauteur monte » mais « un bloc a ete
#      scelle PAR CE VALIDATEUR ». C'est la seule preuve qu'il est revenu.
#   3. A N=1, rien ne change : le comportement actuel est correct, le validateur
#      unique etant le seul a pouvoir faire monter la hauteur.
# ---------------------------------------------------------------------------
set -euo pipefail

CIBLE=${CIBLE:-/usr/local/bin/coinbosa-journal}
SUFFIXE=avant-quorum

if [ -n "${ANNULER:-}" ]; then
  d=$(ls -1t "$CIBLE".$SUFFIXE-* 2>/dev/null | head -1 || true)
  [ -n "$d" ] || { echo "aucune sauvegarde a remettre" >&2; exit 1; }
  cp -a "$d" "$CIBLE"; bash -n "$CIBLE"; echo "remis : $CIBLE <- $(basename "$d")"; exit 0
fi

[ -f "$CIBLE" ] || { echo "ABSENT : $CIBLE" >&2; exit 1; }
[ -z "${ESSAI:-}" ] && { cp -a "$CIBLE" "$CIBLE.$SUFFIXE-$(date +%F-%H%M)"; echo "  sauvegarde : $CIBLE.$SUFFIXE-$(date +%F-%H%M)"; }

python3 - "$CIBLE" <<'FIN_PYTHON'
import io, os, stat, sys
p = sys.argv[1]
t = io.open(p, encoding="utf-8").read()

if "garde de quorum" in t:
    print("  garde de quorum deja presente, rien a faire")
    raise SystemExit(0)

AIDES = r'''# --- garde de quorum : ne jamais retirer un scelleur de trop -----------------
# Parlia exige ⌊N/2⌋+1 scelleurs DISTINCTS et EN LIGNE. Couper un validateur en
# retire un. On lit donc N dans le CONTRAT (et non dans l'entete du bloc, qui ne
# refletera le changement qu'au prochain bloc d'epoch), et on compte qui scelle
# reellement avant de toucher a quoi que ce soit.
VALSET=0x0000000000000000000000000000000000001000
SEL_NB=0x1e526e45   # numOfValidators()

rpc_de() {  # $1 = role (node|validator), $2 = expression javascript
  local u=coinbosa; [ "$1" = validator ] && u=coinbosa-val
  sudo -u "$u" env HOME=/tmp /opt/coinbosa-chain/build/bin/geth attach \
    --exec "$2" "/var/lib/coinbosa/$1/geth.ipc" 2>/dev/null
}

# Nombre de validateurs inscrits au contrat. En cas de lecture impossible on
# rend 1 : le comportement reste celui d'aujourd'hui, jamais plus permissif.
# Le « case » vit dans une FONCTION et non dans une substitution $( ) :
# l'analyseur de bash 3.2, encore livre par macOS, bute sur un case place dans
# $( ) multiligne. Dans une fonction il passe partout.
nb_validateurs() {
  local brut sans
  brut=$(rpc_de node "eth.call({to:\"$VALSET\",data:\"$SEL_NB\"})" | tr -d '"')
  case "${brut:-}" in
    0x*[!0-9a-fA-F]*) echo 1; return ;;
    0x*) sans=${brut#0x}; sans=$(echo "$sans" | sed 's/^0*//'); echo $(( 0x${sans:-0} )) 2>/dev/null || echo 1; return ;;
    *) echo 1; return ;;
  esac
}
NB_VAL=$(nb_validateurs)
[ "${NB_VAL:-1}" -ge 1 ] 2>/dev/null || NB_VAL=1
REQUIS=$(( NB_VAL / 2 + 1 ))

# L'adresse du validateur de CETTE machine, telle que geth la connait.
MOI=$(rpc_de validator 'eth.coinbase' | tr -d '"' | tr 'A-Z' 'a-z')

# Combien de scelleurs DISTINCTS, autres que moi, ont produit un bloc dans la
# fenetre recente ? C'est la mesure de ce qui resterait si je me coupe.
vivants_hors_moi() {
  local fenetre=$(( NB_VAL * 4 + 10 ))
  rpc_de node "var h=eth.blockNumber,s={},n=0; for(var i=0;i<$fenetre;i++){var b=eth.getBlock(h-i); if(!b)continue; var m=b.miner.toLowerCase(); if(m!=='$MOI' && !s[m]){s[m]=1;n++;}} n" | tr -cd '0-9'
}

# Un bloc a-t-il ete scelle PAR MOI dans les $1 derniers blocs ? C'est la seule
# preuve qu'un validateur est revenu en service.
scelle_par_moi() {
  rpc_de node "var h=eth.blockNumber; var r='non'; for(var i=0;i<$1;i++){var b=eth.getBlock(h-i); if(b && b.miner.toLowerCase()==='$MOI'){r='oui';break;}} r" | tr -d '"'
}

'''

ancre1 = "for R in node validator; do"
assert t.count(ancre1) == 1, "ancre de la boucle absente ou multiple"
t = t.replace(ancre1, AIDES + ancre1, 1)

GARDE = r'''  # Garde de quorum, appliquee au VALIDATEUR seulement : le nœud de lecture ne
  # scelle rien, le couper n'enleve aucun scelleur.
  if [ "$R" = validator ] && [ "${NB_VAL:-1}" -gt 1 ] 2>/dev/null; then
    autres=$(vivants_hors_moi)
    if [ "${autres:-0}" -lt "$REQUIS" ] 2>/dev/null; then
      alerte error "redemarrage nocturne REPORTE" \
        "couper $SVC laisserait ${autres:-0} scelleur(s) vivant(s) la ou Parlia en exige $REQUIS sur $NB_VAL validateurs : la chaine cesserait de produire. L arret propre est reporte — la borne de perte d etat derive, ce qui est moins grave qu une chaine arretee. A traiter en remettant les autres validateurs en service."
      continue
    fi
  fi

'''

ancre2 = '  systemctl restart "$SVC"'
assert t.count(ancre2) == 1, "ancre du redemarrage absente ou multiple"
t = t.replace(ancre2, GARDE + ancre2, 1)

# Le script INSTALLE indente cette ligne de 4 espaces, le generateur de 6 : on
# ancre sur celui qui tourne, pas sur celui qu'on a lu.
ancre3 = '    [ -n "${H:-}" ] && [ "${H:-0}" -gt "${AVANT_H:-0}" ] && { OK=1; break; }'
assert t.count(ancre3) == 1, "ancre du critere de succes absente ou multiple"
NOUVEAU = r'''    # A UN SEUL validateur, « la hauteur monte » PROUVE que ce nœud scelle a
    # nouveau : il est le seul a pouvoir la faire monter. A plusieurs, elle
    # monte grace aux AUTRES, meme si celui-ci est mort — le critere devient un
    # faux vert sur un validateur eteint. On exige donc, a N>1, un bloc scelle
    # PAR LUI.
    if [ "$R" = validator ] && [ "${NB_VAL:-1}" -gt 1 ] 2>/dev/null && [ -n "${MOI:-}" ]; then
      [ "$(scelle_par_moi $(( NB_VAL * 3 + 5 )) )" = oui ] && { OK=1; break; }
    else
      [ -n "${H:-}" ] && [ "${H:-0}" -gt "${AVANT_H:-0}" ] && { OK=1; break; }
    fi'''
t = t.replace(ancre3, NOUVEAU, 1)

etat = os.stat(p); tmp = p + ".ecriture-en-cours"
with io.open(tmp, "w", encoding="utf-8") as f: f.write(t)
os.chmod(tmp, stat.S_IMODE(etat.st_mode))
try: os.chown(tmp, etat.st_uid, etat.st_gid)
except (PermissionError, AttributeError): pass
os.replace(tmp, p)
print("  garde de quorum + critere de succes par scellement : ajoutes")
FIN_PYTHON

bash -n "$CIBLE" && echo "  syntaxe : correcte"
[ -n "${ESSAI:-}" ] && { echo "== essai : copie corrigee, aucun service touche =="; exit 0; }

echo
echo "== preuve a blanc : ce que la garde calcule aujourd'hui (N=1) =="
bash -c 'set -a; . /dev/null; set +a; true'
VALSET=0x0000000000000000000000000000000000001000; SEL_NB=0x1e526e45
brut=$(sudo -u coinbosa env HOME=/tmp /opt/coinbosa-chain/build/bin/geth attach --exec "eth.call({to:\"$VALSET\",data:\"$SEL_NB\"})" /var/lib/coinbosa/node/geth.ipc 2>/dev/null | tr -d '"')
sans=${brut#0x}; sans=$(echo "$sans" | sed 's/^0*//'); nb=$(( 0x${sans:-0} ))
echo "  validateurs au contrat : $nb"
echo "  scelleurs exiges       : $(( nb / 2 + 1 ))"
echo "  validateur local       : $(sudo -u coinbosa-val env HOME=/tmp /opt/coinbosa-chain/build/bin/geth attach --exec 'eth.coinbase' /var/lib/coinbosa/validator/geth.ipc 2>/dev/null)"
echo "  -> a N=1 la garde ne s'active pas : comportement inchange, comme voulu."
