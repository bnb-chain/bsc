<div align="center">
  <img src="assets/coinbosa-logo.jpg" alt="Coinbosa" width="120" />

  # Économie du jeton BOSA
</div>

---

## Un seul actif, trois réseaux

BOSA est un seul actif, sur **trois réseaux** : il est le **coin natif** de la **Coinbosa Chain**,
chaîne de référence du projet, et il sera aussi disponible sur **Solana**, sous la forme d'un
nouveau jeton SPL, et sur **BNB Smart Chain**, sous la forme d'un jeton BEP-20. L'utilisateur
choisit le réseau sur lequel il dépose et retire ses BOSA. L'offre est publiée **réseau par
réseau**, et l'offre totale
de BOSA est la **somme** des offres des trois réseaux (voir « L'offre, réseau par réseau »).

| | |
|---|---|
| Nom | Coinbosa |
| Symbole | BOSA |
| Décimales | **18** sur Coinbosa Chain ; nouveau jeton SPL sur Solana et jeton BEP-20 : à publier au déploiement |
| Offre native (Coinbosa Chain) | **700 000 000** BOSA, fixée au bloc de genèse |
| Offre totale | somme des offres publiées sur chaque réseau |
| Émission | aucune sur Coinbosa Chain — l'offre y est fixée au bloc de genèse |

**Sur les 18 décimales.** Ce n'est pas un choix, c'est une contrainte de l'EVM : l'unité de base
est le wei, et cette valeur est câblée dans le calcul du gas comme dans tous les portefeuilles.
Un coin natif ne peut pas en avoir un autre nombre. Une version antérieure de ce projet prévoyait
10 décimales sur un jeton applicatif distinct ; ce jeton a été retiré au profit d'un actif unique,
et la question ne se pose plus.
Sur les autres réseaux, l'unité de base diffère d'une chaîne à l'autre ; le compte se fait en BOSA.
Le jeton SPL de 2022, à remplacer, a 10 décimales.

**Sur l'absence d'émission.** Le moteur de consensus ne crée aucune monnaie — le code amont est
explicite, `consensus/parlia/parlia.go` : `// No block rewards in PoA`. L'offre de 700 000 000
BOSA est donc définitive sur Coinbosa Chain. Aucun mécanisme du protocole ne peut l'augmenter.

---

## L'offre, réseau par réseau

*Modèle retenu par l'éditeur le 13 décembre 2026 ; sur Solana, décision du 14 décembre 2026 : un
nouveau jeton SPL, à créer.*

Coin natif de Coinbosa Chain, BOSA sera aussi disponible sur Solana et sur BNB Smart Chain, et
l'utilisateur choisit le réseau sur lequel il dépose et retire. Les plateformes d'échange qui
listent BOSA proposeront les trois réseaux, à commencer par Bite Fast. L'offre est publiée
**pour chaque réseau** ; l'**offre totale** de BOSA est la **somme** des trois. Le chiffre de
700 000 000 BOSA désigne l'offre native de Coinbosa Chain, pas l'offre totale.

| Réseau | Forme | Identifiant | Offre publiée | Plafond garanti par le projet | Répartition |
|---|---|---|---|---|---|
| Coinbosa Chain | coin natif, chaîne de référence du projet | chain ID 26262 | **700 000 000** BOSA — offre native, fixée au bloc de genèse | **oui** — aucune émission possible | 13 postes, voir « Répartition de l'offre native » |
| Solana | nouveau jeton SPL, à créer | `a-completer` — *adresse du jeton à publier* | **700 000 000** BOSA prévus, à la création du jeton | à préciser au déploiement | publiée au déploiement |
| BNB Smart Chain | jeton BEP-20 | `a-completer` — *adresse du contrat à publier* | **700 000 000** BOSA prévus, au déploiement du contrat | à préciser au déploiement | publiée au déploiement |
| **Offre totale** | | | **somme des trois réseaux** | | |

**Coinbosa Chain est la chaîne de référence du projet.** Son offre native de 700 000 000 BOSA est
fixée au bloc de genèse. N'importe qui peut le vérifier sur la chaîne : l'empreinte du bloc 0 est
identique à la référence publiée, le moteur de consensus ne crée pas de monnaie, la base de frais
vaut zéro, et la somme des comptes retombe sur l'offre déclarée au wei près
(`scripts/audit-argent.js`, relancé chaque jour par la CI).

Historique : **200 000 000** BOSA avaient été émis sur BNB Chain, à une adresse qui n'existe
plus.

Aucun pont ni aucune conversion automatique ne relie les réseaux à ce jour. Un portail de
migration est spécifié ([docs/MIGRATION.md](docs/MIGRATION.md)) ; il n'est pas ouvert.

### Jeton SPL de 2022, à remplacer — relevés on-chain conservés

*Décision de l'éditeur du 14 décembre 2026.* Le jeton SPL créé en 2022, mint
`8UyvxCoVXoVaftWzp7j9yo2sGL2HnHTFDV4capenyFaf`, n'est plus le jeton de référence de BOSA sur
Solana : il sera remplacé par le nouveau jeton SPL, dont l'adresse sera publiée à sa création.
Ses relevés on-chain restent publiés ci-dessous, avec leur date.

**Relevé du 13 décembre 2026** : offre de **499 999 940,39** unités (environ 500 000 000
émis, une petite part brûlée).

**Mesure du 7 septembre 2026** :

| | mesure |
|---|---|
| offre du jeton | **499 999 940,39** unités (décimales : 10) |
| détenues par le portefeuille projet `5pdFbZ…edQf` | **479 990 400**, soit **96,00 %** |
| **hors de ce portefeuille** | **20 009 540,39 unités — 4,00 %** |
| autorité de frappe (`mintAuthority`) | **active**, sur `3zADMByrBhWTnQETN2gv5Gt7jhQKyyprjLCLVVnv2Pkq` |
| autorité de gel (`freezeAuthority`) | **active**, sur la même adresse |

*Reproductible : `getTokenSupply`, `getAccountInfo` et `getTokenAccountsByOwner` sur
`https://api.mainnet-beta.solana.com`.*

**Nous ignorons si les 4,00 % restants appartiennent à d'autres portefeuilles du projet ou
à des tiers.** Tant que ce n'est pas établi, il ne faut pas écrire qu'il n'y a pas de
détenteur tiers.

### Transparence : l'autorité d'émission du jeton SPL de 2022 n'est pas détenue par le projet

L'autorité d'émission du jeton SPL de 2022 — frappe (`mintAuthority`) et gel (`freezeAuthority`) —
est détenue par `3zADMByrBhWTnQETN2gv5Gt7jhQKyyprjLCLVVnv2Pkq`. **Cette adresse n'appartient pas
à l'éditeur** : il l'a confirmé le 10 septembre 2026, puis de nouveau le 13 décembre 2026.

Deux conséquences :

1. **Le projet ne peut pas garantir de plafond pour ce jeton.** Le détenteur de l'autorité peut
   en créer de nouvelles unités quand il veut, et geler n'importe quel compte. Ce document ne
   présente donc pas l'offre de ce jeton comme fixe. Le plafond de 700 000 000 BOSA n'est
   garanti que sur Coinbosa Chain.
2. **Le projet ne peut pas révoquer ces autorités** : on ne révoque pas une autorité qu'on ne
   détient pas.

Si le contrôle de cette adresse était un jour acquis, la conduite à tenir serait de révoquer les
deux autorités (`SetAuthority` vers `null`) et de publier ici la signature de la transaction.

### L'offre en circulation — méthode de calcul

L'offre en circulation se calcule réseau par réseau, à partir de données publiques, puis
s'additionne :

```
offre en circulation = somme, sur chaque réseau, de
                       (offre du réseau − avoirs des portefeuilles du projet − allocations bloquées)
```

- **Coinbosa Chain** : offre du réseau = 700 000 000 ; portefeuilles du projet = les adresses de
  répartition publiées et le gouverneur ;
- **Solana** : offre du réseau = `getTokenSupply` sur le mint du nouveau jeton SPL, une fois son
  adresse publiée ; portefeuilles du projet : à publier au déploiement ;
- **BNB Smart Chain** : offre du réseau = `totalSupply()` du contrat BEP-20, une fois son adresse
  publiée ; portefeuilles du projet : à publier au déploiement ;
- **allocations bloquées** : sur chaque réseau, les BOSA soumis à un blocage vérifiable (les
  calendriers de blocage restent à fixer, voir « Ce qui reste à trancher »). Un BOSA bloqué
  détenu par un portefeuille du projet n'est retranché qu'une fois.

Ce document ne publie **aucun chiffre** d'offre en circulation pour l'ensemble des réseaux : le
calcul suppose que les portefeuilles du projet et les allocations bloquées soient publiés pour
chaque réseau, ainsi que l'adresse du nouveau jeton SPL et celle du contrat BEP-20.

---

## Répartition de l'offre native (Coinbosa Chain)

*Pourcentages appliqués à l'offre native de 700 000 000 BOSA, sur Coinbosa Chain.*

| Poste | Part | BOSA | Objet |
|---|---|---|---|
| **Développement** | 20 % | 140 000 000 | construction du réseau, des contrats et des applications |
| **Technique** | 10 % | 70 000 000 | infrastructure, nœuds, exploitation, outillage |
| **Recherche** | 10 % | 70 000 000 | travaux de recherche du protocole |
| **Équipe** | 10 % | 70 000 000 | rémunération des contributeurs |
| **Fonds financier** | 10 % | 70 000 000 | fonds de dépôt adossé à Coinbosa Card |
| **Fonds de liquidité** | 10 % | 70 000 000 | tenue de marché et profondeur de carnet |
| **Recherche IA** | 10 % | 70 000 000 | travaux d'intelligence artificielle |
| **Recherche finance et fintech** | 5 % | 35 000 000 | travaux sur les usages financiers |
| **Sécurité** | 3 % | 21 000 000 | sécurisation du réseau et réponse aux incidents |
| **Audit** | 2 % | 14 000 000 | audits externes du code et des contrats |
| **Événements et formation** | 2 % | 14 000 000 | formation et rencontres de l'écosystème |
| **Distribution publique et communauté** | 5 % | 35 000 000 | mise en circulation initiale |
| **Réserve stratégique** | 3 % | 21 000 000 | imprévus, partenariats, opportunités |
| **Total** | **100 %** | **700 000 000** | |

> Les treize postes bouclent à 100 % de l'offre native. Les deux derniers — distribution
> publique et communauté (5 %) et réserve stratégique (3 %) — complètent les onze premiers ; le
> premier parce qu'une part mise en circulation est nécessaire à l'existence d'un marché, le
> second parce qu'une trésorerie sans marge oblige à puiser dans un poste déjà affecté.

> **Les autres réseaux.** Ce tableau est la répartition de l'offre native de Coinbosa Chain.
> Sur Solana et sur BNB Smart Chain, la répartition sera publiée au déploiement.

---

## Rémunération des validateurs

**Les validateurs sont rémunérés par les frais de transaction du réseau. Il n'existe aucune autre
source.**

Aucune part de l'offre n'est réservée aux récompenses de validation, et aucune émission ne peut
être créée. Le revenu d'un validateur est exactement la somme des frais des transactions qu'il
inclut, redistribuée depuis le solde système à chaque bloc.

**Conséquence à connaître avant d'engager un validateur externe :** sans trafic, il n'y a pas de
frais, donc pas de revenu. Le rendement n'est pas faible au lancement, il est **nul**. Il croît
avec l'usage réel du réseau, et avec rien d'autre.

Ce document ne publie donc **aucun taux de rendement**, ni actuel ni projeté. Le revenu d'un
validateur se calcule à partir de données publiques :

```
revenu = Σ (frais des transactions incluses)
```

Chacun peut le vérifier bloc par bloc sur le réseau.

---

## Ce que ce document ne promet pas

Aucun rendement, aucune appréciation de valeur, aucun engagement de cotation.

BOSA sert à payer les frais de transaction du réseau et à participer au consensus. Toute autre
utilité — paiement dans les produits de l'écosystème, adossement de la carte, règlement chez des
commerçants — dépend de raccordements qui **ne sont pas réalisés** à la date de ce document.
Chacun sera annoncé lorsqu'il fonctionnera, et pas avant.

---

## Ce qui reste à trancher

**L'adresse du nouveau jeton SPL sur Solana.** `a-completer` — *adresse du jeton à publier*, à
sa création, avec la répartition des 700 000 000 BOSA prévus sur ce réseau. Sans elle, l'offre
de ce réseau ne peut être vérifiée par personne.

**L'adresse du contrat BEP-20 sur BNB Smart Chain.** `a-completer` — *adresse du contrat à
publier*, au déploiement, avec la répartition des 700 000 000 BOSA prévus sur ce réseau. Sans
elle, l'offre de ce réseau ne peut être vérifiée par personne.

**Les portefeuilles du projet, réseau par réseau.** L'offre en circulation ne peut être calculée
que si la liste des portefeuilles du projet est publiée pour chaque réseau.

**Les calendriers de blocage.** Chaque poste doit recevoir une date de mise à disposition et une
durée d'acquisition. Un poste « Équipe » disponible immédiatement est un signal d'alarme pour
toute place de cotation ; l'usage est un blocage initial d'au moins douze mois, suivi d'une
libération progressive.

**Les adresses de détention.** Chaque poste doit avoir son adresse, publiée, vérifiable sur
l'explorateur. Aujourd'hui l'offre n'est pas répartie : elle est concentrée, ce qui est
l'obstacle numéro un du dossier devant tout le reste.

**Le passage en multi-signatures.** Les postes significatifs ne doivent pas dépendre d'une clé
unique. Tant que la même clé contrôle l'offre et la liste des validateurs, une seule personne
contrôle simultanément la monnaie et le consensus.

---

## Journal des corrections

Ce projet a communiqué antérieurement sur un jeton BOSA de **700 000 000 unités à 10 décimales**,
déployé comme contrat applicatif sur la chaîne. Cette structure est **abandonnée** au profit d'un
actif unique : le coin natif, à 18 décimales, pour la même offre de 700 000 000.

Aucune unité n'ayant été distribuée à un tiers, ce changement n'affecte aucun détenteur. Il est
consigné ici plutôt que substitué en silence.

**2026-12-13 — BOSA sur trois réseaux.** Ce document présentait le jeton SPL sur Solana comme
un artefact historique, indépendant de BOSA, hors du contrôle du projet, non migré et sans lien
avec les 700 000 000 BOSA, et donnait 700 000 000 BOSA comme offre totale. L'éditeur a retenu un
autre modèle : un seul actif, disponible sur trois réseaux (Coinbosa Chain, Solana, BNB Smart
Chain), au choix de l'utilisateur pour ses dépôts et ses retraits ; une offre publiée réseau par
réseau, dont la somme fait l'offre totale ; 700 000 000 BOSA comme offre native de Coinbosa
Chain. Les mesures datées du jeton Solana sont conservées ; le fait que son autorité d'émission
n'appartient pas au projet reste écrit.

**2026-12-14 — Un nouveau jeton SPL sur Solana.** Le tableau « L'offre, réseau par réseau »
présentait sur Solana le jeton SPL créé en 2022, avec son offre relevée on-chain. L'éditeur a
décidé qu'un nouveau jeton SPL sera créé : Solana est désormais présenté comme BNB Smart Chain
— 700 000 000 BOSA prévus, adresse à publier, répartition publiée au déploiement. Le jeton de
2022 sera remplacé par ce nouveau jeton ; ses relevés on-chain et le fait que son autorité
d'émission n'appartient pas au projet restent écrits, sous le titre « Jeton SPL de 2022, à
remplacer ». Les jetons SPL et BEP-20 n'existant pas encore, ce document dit désormais
que BOSA *sera* disponible sur Solana et sur BNB Smart Chain.
