#!/usr/bin/env bash
# ---------------------------------------------------------------------------
# Coinbosa — installe Caddy (TLS auto) et sert le tier public.
# À lancer en root SUR le VPS, avec les domaines en variables :
#
#   sudo SITE_DOMAIN=coinbosa.com EXPLORER_DOMAIN=explorer.coinbosa.com bash 10-web.sh
#
# Idempotent. Le DNS des domaines doit pointer vers ce VPS pour que Caddy
# puisse émettre les certificats.
# ---------------------------------------------------------------------------
set -euo pipefail

if [ "$(id -u)" -ne 0 ]; then
  echo "Ce script doit être lancé en root (sudo ... bash 10-web.sh)." >&2
  exit 1
fi

SITE_DOMAIN="${SITE_DOMAIN:-coinbosa.com}"
EXPLORER_DOMAIN="${EXPLORER_DOMAIN:-explorer.coinbosa.com}"
export DEBIAN_FRONTEND=noninteractive
export NEEDRESTART_MODE=a

echo "==> Dépendances (au cas où 10-web.sh est lancé seul)"
apt-get update -y
apt-get install -y curl gnupg ca-certificates apt-transport-https debian-keyring debian-archive-keyring

echo "==> Installation de Caddy (dépôt officiel)"
if ! command -v caddy >/dev/null 2>&1; then
  install -d -m 0755 /usr/share/keyrings
  curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' \
    | gpg --batch --yes --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
  curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' \
    | tee /etc/apt/sources.list.d/caddy-stable.list >/dev/null
  apt-get update -y
  apt-get install -y caddy
else
  echo "    Caddy déjà installé : $(caddy version)"
fi

echo "==> Arborescence web"
# Le site appartient à root : Caddy le LIT seulement (voir publish-static.sh).
install -d -o root -g root -m 0755 /var/www/coinbosa/site
install -d -o root -g root -m 0755 /var/www/coinbosa/explorer
install -d -o root -g root -m 0755 /var/www/coinbosa/whitepaper

# Journal d'accès : indispensable pour la forensique ET comme source de la prison
# fail2ban HTTP (21-fail2ban-web.sh). Sans journal, aucun bannissement possible.
install -d -o caddy -g caddy -m 0750 /var/log/caddy

# page d'attente tant que les vrais fichiers ne sont pas poussés
for d in site explorer whitepaper; do
  if [ ! -f "/var/www/coinbosa/$d/index.html" ]; then
    printf '<!doctype html><meta charset=utf-8><title>Coinbosa</title><p>Coinbosa — déploiement en cours.</p>\n' \
      > "/var/www/coinbosa/$d/index.html"
    chmod 0644 "/var/www/coinbosa/$d/index.html"
  fi
done

echo "==> Écriture de /etc/caddy/Caddyfile (domaines : $SITE_DOMAIN / $EXPLORER_DOMAIN)"
cat > /etc/caddy/Caddyfile <<EOF
# Généré par 10-web.sh — Coinbosa tier public. TLS automatique (Let's Encrypt).

# Options globales : délais serrés (anti-slowloris / pic de listing).
{
    servers {
        timeouts {
            read_body   10s
            read_header 5s
            idle        2m
        }
    }
}

# --- HTTP vers HTTPS en 301 ---
# La redirection automatique de Caddy repond en 308. Google la traite comme une
# 301, mais des outils d'audit et des robots plus anciens ne suivent pas le 308 :
# ils s'arretent sur une reponse vide et annoncent « titre absent, description
# absente ». Le 301 est compris partout. Les defis ACME HTTP-01 restent servis :
# Caddy les traite avant les routes du site, et TLS-ALPN-01 passe par le 443.
http://$SITE_DOMAIN, http://www.$SITE_DOMAIN {
    redir https://$SITE_DOMAIN{uri} permanent
}
http://$EXPLORER_DOMAIN {
    redir https://$EXPLORER_DOMAIN{uri} permanent
}

# --- www redirige vers l'apex ---
# www et l'apex servaient tous deux le site en 200. Deux URL canoniques pour un
# même contenu divisent le référencement et doublent ce qu'il faut invalider en
# cache. L'apex fait foi ; www redirige de façon permanente, chemin préservé.
www.$SITE_DOMAIN {
    redir https://$SITE_DOMAIN{uri} permanent
}

# --- Site vitrine + livre blanc ---
$SITE_DOMAIN {
    encode gzip zstd

    log {
        output file /var/log/caddy/site-access.log {
            roll_size 50MiB
            roll_keep 10
        }
        format json
    }

    # Les ressources partagées portent une empreinte de leur contenu dans l'URL
    # (?v=…), posée par coinbosa/site/coque.py. L'URL change dès que le contenu
    # change : un cache d'un an ne peut donc PAS servir une version périmée.
    # Sans cette empreinte, le même cache long serait un piège — c'est elle qui
    # le rend sûr, et la CI vérifie qu'elle suit bien le contenu.
    @versionnee query v=*
    @image      path *.jpg *.jpeg *.png *.ico *.svg *.webp
    @page       path / *.html
    @volatil    path /version.json /sitemap.xml /robots.txt

    # --- Une seule adresse par page, et les anciennes adresses ne meurent pas ---
    # Chaque 404 ci-dessous a ete relevee dans les journaux (six semaines), dont
    # /security arrive depuis un resultat Google. Un lien externe vers une page
    # disparue perd sa valeur ; une 301 la transmet. On ne redirige QUE vers un
    # contenu equivalent : /login ou /blog n'ont pas d'equivalent et restent en
    # 404 — les envoyer a l'accueil serait une « fausse 404 » que Google penalise.
    @index path_regexp index ^(.*/)index\.html$
    redir @index {re.index.1} permanent
    redir /whitepaper    /whitepaper/    permanent
    redir /whitepaper/en /whitepaper/en/ permanent
    @livreblanc path /white-paper /white-paper/ /livre-blanc /livre-blanc/
    redir @livreblanc /whitepaper/ permanent
    @securite path /security /security/ /security.txt /bug-bounty /bug-bounty/
    redir @securite /.well-known/security.txt permanent
    @apropos path /about /about/
    redir @apropos /a-propos.html permanent
    @contact path /contact /contact/
    redir @contact /#rejoindre permanent
    @fr path /fr /fr/
    redir @fr / permanent
    @sansext path_regexp sansext ^(/(?:en|es|pt|zh|ar))?/(ecosysteme|chaine|developpeurs|a-propos)/?$
    redir @sansext {re.sansext.1}/{re.sansext.2}.html permanent

    # Les dictionnaires de langue sont charges par i18n.js SANS empreinte : ils
    # repartaient du serveur a chaque visite. Une heure de cache, puis une
    # revalidation (ETag) : apres une publication, la nouvelle traduction arrive
    # au plus tard une heure apres.
    @dico path_regexp dico ^/assets/i18n-[a-z]{2}\.js$

    # Sonde de vivacité : savoir de l'extérieur que le serveur web répond, sans
    # dépendre du rendu d'une page ni d'un accès à la machine.
    handle /health {
        header Cache-Control "no-store"
        respond "ok" 200
    }

    # >>> RELAIS JSON-RPC SOUS LE DOMAINE PRINCIPAL <<<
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

    handle_path /whitepaper* {
        root * /var/www/coinbosa/whitepaper
        header @versionnee Cache-Control "public, max-age=31536000, immutable"
        header @image      Cache-Control "public, max-age=2592000"
        header @page       Cache-Control "public, max-age=0, must-revalidate"
        file_server
    }

    handle {
        root * /var/www/coinbosa/site
        header @versionnee Cache-Control "public, max-age=31536000, immutable"
        header @image      Cache-Control "public, max-age=2592000"
        header @page       Cache-Control "public, max-age=0, must-revalidate"
        header @volatil    Cache-Control "no-cache"
        header @dico       Cache-Control "public, max-age=3600"
        file_server
    }

    # Idem : une 404 doit porter les memes protections et ne rien divulguer.
    handle_errors {
        header {
            Strict-Transport-Security "max-age=31536000; includeSubDomains"
            X-Content-Type-Options    "nosniff"
            X-Frame-Options           "DENY"
            Referrer-Policy           "strict-origin-when-cross-origin"
            Content-Security-Policy   "default-src 'none'; frame-ancestors 'none'; base-uri 'none'"
            -Server
        }
        respond "{err.status_code}" {err.status_code}
    }

    header {
        Strict-Transport-Security "max-age=31536000; includeSubDomains"
        X-Content-Type-Options    "nosniff"
        X-Frame-Options           "DENY"
        Referrer-Policy           "strict-origin-when-cross-origin"
        # script-src SANS 'unsafe-inline' : tout le JavaScript est servi depuis des
        # fichiers .js de même origine, et les gestionnaires onclick ont été remplacés
        # par de la délégation d'événements. C'est ce qui empêche une injection HTML de
        # devenir une exécution de code.
        # style-src garde 'unsafe-inline' : les pages utilisent encore des attributs
        # style="…" (55 au total). Résiduel connu, à traiter en convertissant ces
        # attributs en classes — vecteur CSS uniquement, pas d'exécution de script.
        Content-Security-Policy   "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; connect-src 'self'; base-uri 'none'; object-src 'none'; form-action 'none'; frame-ancestors 'none'; upgrade-insecure-requests"
        Permissions-Policy        "accelerometer=(), autoplay=(), camera=(), display-capture=(), geolocation=(), gyroscope=(), magnetometer=(), microphone=(), midi=(), payment=(), usb=(), interest-cohort=()"
        -Server
    }
}

# --- Explorateur ---
$EXPLORER_DOMAIN {
    encode gzip zstd

    log {
        output file /var/log/caddy/explorer-access.log {
            roll_size 50MiB
            roll_keep 10
        }
        format json
    }

    # --- Relais JSON-RPC en MÊME ORIGINE ---
    # L'explorateur appelle https://$EXPLORER_DOMAIN/rpc : même schéma, même hôte, même
    # port (443). C'est ce qui permet de garder la CSP stricte (connect-src 'self') ET
    # le port 8545 du nœud FERMÉ au pare-feu — le nœud n'est jamais exposé directement.
    # Seul POST est relayé, avec un corps borné (une requête JSON-RPC légitime est petite).
    @rpc_post {
        path /rpc
        method POST
    }
    handle @rpc_post {
        # geth sert son API JSON-RPC à la RACINE (/), pas sur /rpc. Sans cette réécriture,
        # Caddy lui transmet le chemin /rpc tel quel et geth répond 404 : le relais semble
        # branché (il l'est) mais ne renvoie jamais de résultat.
        rewrite * /
        request_body {
            max_size 32KB
        }
        reverse_proxy 127.0.0.1:8545 {
            # PLAFOND DE TRAVAIL SIMULTANÉ AU NŒUD.
            # Compter les requêtes ne suffit pas : mesuré sur 11 536 requêtes /rpc
            # réelles, la médiane coûte 1,09 ms mais le p99,9 coûte 2,13 s — un
            # facteur 2000. Un plafond « en nombre de requêtes » laisse donc passer
            # une charge processeur qui varie de trois ordres de grandeur, alors que
            # le validateur partage les 4 cœurs de cette machine : c'est par là qu'un
            # abus arrête la production de blocs.
            # max_conns_per_host borne le nombre de requêtes SIMULTANÉES atteignant
            # geth. Au-delà, Caddy fait ATTENDRE — il ne refuse pas : une pointe
            # légitime est servie plus lentement, elle n'est pas perdue.
            # Dimensionnement (loi de Little) : à la pointe mesurée, 27,7 req/s pour
            # une durée moyenne de 7,03 ms, la simultanéité réelle valait 0,195.
            # 24 laisse donc deux ordres de grandeur de marge, tout en bornant le
            # pire cas — les appels à 2,13 s — à 24 en parallèle au lieu d'aucune limite.
            transport http {
                max_conns_per_host 24
                dial_timeout 2s
                # Le plus long appel observé dure 5,83 s (geth s'arrête de lui-même à
                # --rpc.evmtimeout, 5 s par défaut). 15 s = 2,5 fois ce maximum : la
                # marge est réelle, et une requête bloquée finit par rendre sa place.
                response_header_timeout 15s
            }
            # geth vérifie l'en-tête Host (--http.vhosts) pour se protéger du
            # « DNS rebinding ». On garde cette protection stricte côté nœud et c'est
            # Caddy qui pose le Host attendu ; sans cela geth répond « invalid host
            # specified ». Le nœud n'accepte donc toujours que des requêtes venant
            # de la boucle locale, quel que soit le domaine appelé de l'extérieur.
            header_up Host {upstream_hostport}
        }
    }
    # Toute autre méthode sur /rpc (GET, OPTIONS, HEAD…) est refusée.
    handle /rpc* {
        respond "method not allowed" 405
    }

    # Les portefeuilles pointent vers /tx/<hash>, /block/<n>, /address/<adr>.
    # L'explorateur est une page unique : ces chemins ne correspondent à aucun
    # fichier et renvoyaient donc 404 — y compris pour les liens « voir sur
    # l'explorateur » que MetaMask produira une fois la chaîne référencée.
    # On les réécrit vers index.html ; app.js relit le chemin et lance la
    # recherche. Le motif est BORNÉ aux trois préfixes attendus : tout autre
    # chemin inexistant continue de renvoyer une vraie 404, plutôt que de servir
    # la page d'accueil à des URL fantaisistes.
    @routes path_regexp routes ^/(tx|block|blocs?|address|adresse)/[^/]+/?$
    handle @routes {
        rewrite * /index.html
        root * /var/www/coinbosa/explorer
        file_server
    }

    handle {
        root * /var/www/coinbosa/explorer
        file_server
    }

    # Les reponses d'erreur sortaient SANS aucun en-tete de securite et en annoncant
    # « server: Caddy ». Une page 404 est une reponse comme une autre : elle doit porter
    # les memes protections et ne rien dire de l'infrastructure.
    handle_errors {
        header {
            Strict-Transport-Security "max-age=31536000; includeSubDomains"
            X-Content-Type-Options    "nosniff"
            X-Frame-Options           "DENY"
            Referrer-Policy           "strict-origin-when-cross-origin"
            Content-Security-Policy   "default-src 'none'; frame-ancestors 'none'; base-uri 'none'"
            -Server
        }
        respond "{err.status_code}" {err.status_code}
    }

    header {
        Strict-Transport-Security "max-age=31536000; includeSubDomains"
        X-Content-Type-Options    "nosniff"
        X-Frame-Options           "DENY"
        Referrer-Policy           "strict-origin-when-cross-origin"
        # script-src SANS 'unsafe-inline' : tout le JavaScript est servi depuis des
        # fichiers .js de même origine, et les gestionnaires onclick ont été remplacés
        # par de la délégation d'événements. C'est ce qui empêche une injection HTML de
        # devenir une exécution de code.
        # style-src garde 'unsafe-inline' : les pages utilisent encore des attributs
        # style="…" (55 au total). Résiduel connu, à traiter en convertissant ces
        # attributs en classes — vecteur CSS uniquement, pas d'exécution de script.
        Content-Security-Policy   "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; connect-src 'self'; base-uri 'none'; object-src 'none'; form-action 'none'; frame-ancestors 'none'; upgrade-insecure-requests"
        Permissions-Policy        "accelerometer=(), autoplay=(), camera=(), display-capture=(), geolocation=(), gyroscope=(), magnetometer=(), microphone=(), midi=(), payment=(), usb=(), interest-cohort=()"
        -Server
    }
}
EOF

echo "==> Validation de la configuration"
caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile

# IMPORTANT : `caddy validate` s'exécute ici en ROOT et crée les fichiers de journal
# au passage, donc en root:root. Caddy, lui, tourne sous l'utilisateur `caddy` : sans
# cette reprise de propriété, il échoue au démarrage sur « permission denied » et le
# site tombe. On la fait APRÈS la validation, juste avant le rechargement.
chown -R caddy:caddy /var/log/caddy
chmod 0750 /var/log/caddy
chmod 0640 /var/log/caddy/*.log 2>/dev/null || true

echo "==> Rechargement de Caddy"
systemctl enable caddy
systemctl reload caddy 2>/dev/null || systemctl restart caddy

# Garde : un rechargement « réussi » peut laisser le service mort (config acceptée par
# validate mais refusée au démarrage). On vérifie l'état réel plutôt que le code de retour.
sleep 2
if ! systemctl is-active --quiet caddy; then
  echo "ERREUR : Caddy n'est pas actif après rechargement. Détail :" >&2
  systemctl status caddy --no-pager 2>&1 | head -12 >&2
  exit 1
fi
echo "    Caddy actif."

echo ""
echo "==> Tier web prêt."
echo "    Pousse les fichiers depuis ton poste :  SERVER=<user>@<ip> bash publish-static.sh"
echo "    Suivre l'émission des certificats :      journalctl -u caddy -f"
