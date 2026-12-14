#!/usr/bin/env python3
"""
Aligne les dictionnaires traduits sur le dictionnaire français de référence.

POURQUOI
Le dictionnaire source a bougé pendant que les traductions se faisaient : des
clés de coque ont fusionné, et six libellés de navigation plus un aria-label ont
été ajoutés après coup. Retraduire entièrement pour onze fragments serait absurde,
et inventer ces onze traductions à la main introduirait un vocabulaire différent
de celui employé partout ailleurs dans la même page.

CE QU'IL FAIT
  1. Supprime les clés qui n'existent plus dans le français.
  2. Pour chaque clé manquante, cherche dans le MÊME fichier une clé dont le
     texte français est identique, et reprend la traduction déjà faite. C'est ce
     qui garantit que « Écosystème » dans le menu et « Écosystème » dans le pied
     de page se disent pareil.
  3. Signale nommément tout ce qu'il n'a pas su résoudre. Rien n'est inventé.

USAGE
    python3 i18n-reconcilier.py            rapport seulement
    python3 i18n-reconcilier.py --ecrire   applique
"""

import json
import re
import sys
from pathlib import Path

RACINE = Path(__file__).resolve().parent
ASSETS = RACINE / "assets"

# Étiquettes de navigation ajoutées APRÈS le passage des traducteurs, et qui
# n'ont donc aucun jumeau à réutiliser. Elles sont posées ici, à la main, en
# reprenant le vocabulaire que CHAQUE traducteur a lui-même employé ailleurs
# dans son fichier — relevé avant de les écrire :
#   en « Chain » / « Developers »        es « Cadena » / « Desarrolladores »
#   pt « Blockchain » / « Desenvolvedores »   zh « 链 » / « 开发者 »
# Ce sont les seules valeurs de tout le dictionnaire qui ne viennent pas d'un
# traducteur. Ce sont aussi les plus courtes et les plus standard du site.
SECOURS = {
    # >>> v2.1 (2026-12-13) : offre publiee reseau par reseau (BOSA sur trois reseaux), statut de BOSA Omni AI
    # (en production, phase de tests internes), bouton Rejoindre vers Telegram.
    # Genere par un script ; valeurs deja echappees pour le .js.
    "Coinbosa réunit une blockchain souveraine, une IA d'orchestration, des solutions FinTech sans frontières et la formation. Chain ID 26262, blocs de 5 s, offre fixe de 700 000 000 BOSA sur la Coinbosa Chain.": {
        'en': 'Coinbosa brings together a sovereign blockchain, an orchestration AI, borderless FinTech solutions and training. Chain ID 26262, 5-second blocks, fixed supply of 700,000,000 BOSA on Coinbosa Chain.',
        'es': 'Coinbosa reúne una blockchain soberana, una IA de orquestación, soluciones FinTech sin fronteras y la formación. Chain ID 26262, bloques de 5 s, oferta fija de 700 000 000 BOSA en la Coinbosa Chain.',
        'pt': 'A Coinbosa reúne uma blockchain soberana, uma IA de orquestração, soluções FinTech sem fronteiras e a formação. Chain ID 26262, blocos de 5 s, oferta fixa de 700.000.000 BOSA na Coinbosa Chain.',
        'zh': 'Coinbosa 汇聚自主区块链、编排型人工智能、无国界金融科技方案与培训。Chain ID 26262，5 秒出块，BOSA 在 Coinbosa Chain 上的供应量固定为 700,000,000。',
        'ar': 'تجمع Coinbosa سلسلة كتل سيادية، وذكاءً اصطناعياً للتنسيق، وحلول تقنية مالية بلا حدود، والتدريب. Chain ID 26262، وكتل كل 5 ثوانٍ، وعرض ثابت قدره 700,000,000 BOSA على Coinbosa Chain.',
    },
    'Chain ID 26262, consensus Parlia, blocs de 5 s, offre fixe de 700 000 000 BOSA sur la Coinbosa Chain, standard BRC20. Les paramètres du réseau et sa tokenomique officielle.': {
        'en': 'Chain ID 26262, Parlia consensus, 5-second blocks, fixed supply of 700,000,000 BOSA on Coinbosa Chain, BRC20 standard. The network settings and its official tokenomics.',
        'es': 'Chain ID 26262, consenso Parlia, bloques de 5 s, oferta fija de 700 000 000 BOSA en la Coinbosa Chain, estándar BRC20. Los parámetros de la red y su tokenómica oficial.',
        'pt': 'Chain ID 26262, consenso Parlia, blocos de 5 s, oferta fixa de 700.000.000 BOSA na Coinbosa Chain, padrão BRC20. Os parâmetros da rede e sua tokenômica oficial.',
        'zh': 'Chain ID 26262，Parlia 共识，5 秒出块，BOSA 在 Coinbosa Chain 上的供应量固定为 700,000,000，BRC20 标准。网络参数及其官方代币经济。',
        'ar': 'Chain ID 26262، وتوافق Parlia، وكتل كل 5 ثوانٍ، وعرض ثابت قدره 700,000,000 BOSA على Coinbosa Chain، ومعيار BRC20. إعدادات الشبكة واقتصاد رمزها الرسمي.',
    },
    "Omni Studio\xa0: une seule demande, un résultat terminé. Conversation, code, création d'images et de vidéos, agents. Site en ligne\u202f; la plateforme est en production, en phase de tests internes.": {
        'en': 'Omni Studio: one prompt, one finished result. Chat, code, image and video generation, agents. The site is live; the platform is in production, in its internal testing phase.',
        'es': 'Omni Studio: una sola petición, un resultado terminado. Conversación, código, generación de imágenes y videos, agentes. El sitio ya está en línea; la plataforma está en producción, en fase de pruebas internas.',
        'pt': 'Omni Studio: um pedido, um resultado terminado. Conversação, código, geração de imagens e vídeos, agentes. O site já está no ar; a plataforma está em produção, em fase de testes internos.',
        'zh': 'Omni Studio：一次提问，一个完成的结果。对话、代码、图像与视频生成、智能体。网站已上线，平台已投入生产，正处于内部测试阶段。',
        'ar': 'Omni Studio: طلب واحد ونتيجة مكتملة. محادثة، وبرمجة، وتوليد الصور والفيديو، ووكلاء. الموقع متاح، والمنصّة قيد التشغيل في مرحلة الاختبارات الداخلية.',
    },
    "BOSA Omni AI développe Omni Studio, un système d'IA public destiné à tous. Vous écrivez\xa0; des agents reformulent votre demande, la répartissent entre des spécialistes, réunissent les ressources nécessaires, et vous rendent un travail terminé.": {
        'en': 'BOSA Omni AI is building Omni Studio, a public AI system intended for everyone. You write; agents rephrase your request, share it out among specialists, gather the resources it needs, and hand back finished work.',
        'es': 'BOSA Omni AI desarrolla Omni Studio, un sistema de IA público destinado a todos. Usted escribe; unos agentes reformulan su petición, la reparten entre especialistas, reúnen los recursos necesarios y le devuelven un trabajo terminado.',
        'pt': 'O BOSA Omni AI desenvolve o Omni Studio, um sistema de IA público destinado a todos. Escreve-se o pedido; agentes reformulam-no, repartem-no entre especialistas, reúnem os recursos necessários e devolvem um trabalho terminado.',
        'zh': 'BOSA Omni AI 正在开发 Omni Studio 平台，这是一套面向公众、服务所有人的人工智能系统。您写下需求，智能体把它重述一遍，分派给各有专长的同伴，调齐所需的资源，然后把做完的工作交还给您。',
        'ar': 'تطوّر BOSA Omni AI منصّة Omni Studio، وهي نظام ذكاء اصطناعي عام موجَّه للجميع. أنت تكتب؛ ووكلاء يعيدون صياغة طلبك، ويوزّعونه بين متخصّصين، ويجمعون الموارد اللازمة، ثم يسلّمونك عملًا منجزًا.',
    },
    "Blockchain souveraine, IA d'orchestration, FinTech sans frontières et formation, autour du coin natif BOSA, à offre fixe sur la Coinbosa Chain.": {
        'en': 'Sovereign blockchain, orchestration AI, borderless FinTech and training, around the native coin BOSA, with a fixed supply on Coinbosa Chain.',
        'es': 'Blockchain soberana, IA de orquestación, FinTech sin fronteras y formación, en torno al coin nativo BOSA, de oferta fija en la Coinbosa Chain.',
        'pt': 'Blockchain soberana, IA de orquestração, FinTech sem fronteiras e formação, em torno do coin nativo BOSA, com oferta fixa na Coinbosa Chain.',
        'zh': '自主区块链、编排型人工智能、无国界金融科技与培训，围绕在 Coinbosa Chain 上供应量固定的原生币 BOSA。',
        'ar': 'سلسلة كتل سيادية، وذكاء اصطناعي للتنسيق، وتقنية مالية بلا حدود، وتدريب، حول العملة الأصلية BOSA ذات العرض الثابت على Coinbosa Chain.',
    },
    "Coinbosa réunit une infrastructure blockchain souveraine, une intelligence artificielle d'orchestration, des solutions FinTech sans limitation géographique et la formation. Le coin natif BOSA, dont l'offre est fixée à 700\xa0000\xa0000 d'unités sur la Coinbosa Chain, en est la monnaie.": {
        'en': 'Coinbosa brings together a sovereign blockchain infrastructure, an orchestration artificial intelligence, FinTech solutions with no geographic restriction and training. The native BOSA coin, whose supply is fixed at 700,000,000 units on Coinbosa Chain, is its currency.',
        'es': 'Coinbosa reúne una infraestructura blockchain soberana, una inteligencia artificial de orquestación, soluciones FinTech sin limitación geográfica y la formación. El coin nativo BOSA, cuya oferta está fijada en 700\xa0000\xa0000 de unidades en la Coinbosa Chain, es su moneda.',
        'pt': 'A Coinbosa reúne uma infraestrutura blockchain soberana, uma inteligência artificial de orquestração, soluções FinTech sem limitação geográfica e a formação. O coin nativo BOSA, cuja oferta está fixada em 700.000.000 de unidades na Coinbosa Chain, é a moeda do conjunto.',
        'zh': 'Coinbosa 汇聚自主区块链基础设施、编排型人工智能、不受地域限制的金融科技方案与培训。原生币 BOSA 是它的货币，其供应量在 Coinbosa Chain 上固定为 700,000,000 个单位。',
        'ar': 'تجمع Coinbosa بنية تحتية لسلسلة كتل سيادية، وذكاءً اصطناعياً للتنسيق، وحلول تقنية مالية دون قيد جغرافي، والتدريب. والعملة الأصلية BOSA، التي ثُبِّت عرضها عند 700,000,000 وحدة على Coinbosa Chain، هي نقدها.',
    },
    'Une offre fixe sur la Coinbosa Chain, scellée au bloc 0.': {
        'en': 'A fixed supply on Coinbosa Chain, sealed in block 0.',
        'es': 'Una oferta fija en la Coinbosa Chain, sellada en el bloque 0.',
        'pt': 'Uma oferta fixa na Coinbosa Chain, selada no bloco 0.',
        'zh': '在 Coinbosa Chain 上固定的供应量，封存于区块 0。',
        'ar': 'عرض ثابت على Coinbosa Chain، مختوم في الكتلة 0.',
    },
    'Une offre fixe sur la Coinbosa Chain, scellée au bloc de genèse.': {
        'en': 'A fixed supply on Coinbosa Chain, sealed in the genesis block.',
        'es': 'Una oferta fija en la Coinbosa Chain, sellada en el bloque génesis.',
        'pt': 'Uma oferta fixa na Coinbosa Chain, selada no bloco genesis.',
        'zh': '在 Coinbosa Chain 上固定的供应量，封存于创世区块。',
        'ar': 'عرض ثابت على Coinbosa Chain، مختوم في كتلة genesis.',
    },
    "Total de l'offre fixe sur la Coinbosa Chain": {
        'en': 'Total fixed supply on Coinbosa Chain',
        'es': 'Total de la oferta fija en la Coinbosa Chain',
        'pt': 'Total da oferta fixa na Coinbosa Chain',
        'zh': 'Coinbosa Chain 上的固定供应量合计',
        'ar': 'إجمالي العرض الثابت على Coinbosa Chain',
    },
    'offre fixe, scellée au bloc genesis de la Coinbosa Chain': {
        'en': 'fixed supply, sealed in the Coinbosa Chain genesis block',
        'es': 'oferta fija, sellada en el bloque génesis de la Coinbosa Chain',
        'pt': 'oferta fixa, selada no bloco genesis da Coinbosa Chain',
        'zh': '供应量固定，封存于 Coinbosa Chain 创世区块',
        'ar': 'عرض ثابت، مختوم في كتلة genesis لـ Coinbosa Chain',
    },
    'Une offre fixe sur la Coinbosa Chain, répartie poste par poste.': {
        'en': 'A fixed supply on Coinbosa Chain, split allocation by allocation.',
        'es': 'Una oferta fija en la Coinbosa Chain, repartida partida por partida.',
        'pt': 'Uma oferta fixa na Coinbosa Chain, distribuída rubrica por rubrica.',
        'zh': '在 Coinbosa Chain 上固定的供应量，逐项分配。',
        'ar': 'عرض ثابت على Coinbosa Chain، موزَّع بنداً بنداً.',
    },
    "Un système d'IA public, destiné à qui s'intéresse au code, au raisonnement et à la réflexion.": {
        'en': 'A public AI system, intended for anyone interested in code, reasoning and thinking.',
        'es': 'Un sistema de IA público, destinado a quien le interese el código, el razonamiento y la reflexión.',
        'pt': 'Um sistema de IA público, destinado a quem se interessa por código, por raciocínio e por reflexão.',
        'zh': '一套面向公众的人工智能系统，为所有关心代码、推理与思考的人而设计。',
        'ar': 'نظام ذكاء اصطناعي عام، موجَّه لكل مهتمّ بالبرمجة والاستدلال والتفكير.',
    },
    "La plateforme Omni Studio n'est pas encore ouverte au public\xa0: elle est en production, en phase de tests internes.": {
        'en': 'The Omni Studio platform is not yet open to the public: it is in production, in its internal testing phase.',
        'es': 'La plataforma Omni Studio aún no está abierta al público: está en producción, en fase de pruebas internas.',
        'pt': 'A plataforma Omni Studio ainda não está aberta ao público: está em produção, em fase de testes internos.',
        'zh': 'Omni Studio 平台尚未向公众开放：它已投入生产，正处于内部测试阶段。',
        'ar': 'منصّة Omni Studio ليست مفتوحة للعموم بعد: فهي قيد التشغيل، في مرحلة الاختبارات الداخلية.',
    },
    'En production — phase de tests internes': {
        'en': 'In production — internal testing phase',
        'es': 'En producción — fase de pruebas internas',
        'pt': 'Em produção — fase de testes internos',
        'zh': '已投入生产 — 内部测试阶段',
        'ar': 'قيد التشغيل — مرحلة الاختبارات الداخلية',
    },
    'offre fixe sur la Coinbosa Chain, aucune émission': {
        'en': 'fixed supply on Coinbosa Chain, no issuance',
        'es': 'oferta fija en la Coinbosa Chain, sin emisión',
        'pt': 'oferta fixa na Coinbosa Chain, sem emissão',
        'zh': 'Coinbosa Chain 上供应量固定，无增发',
        'ar': 'عرض ثابت على Coinbosa Chain، دون إصدار',
    },
    "Omni Studio<small>système d'IA public, destiné à tous</small>": {
        'en': 'Omni Studio<small>public AI system, intended for everyone</small>',
        'es': 'Omni Studio<small>sistema de IA público, destinado a todos</small>',
        'pt': 'Omni Studio<small>sistema de IA público, destinado a todos</small>',
        'zh': 'Omni Studio<small>面向公众、服务所有人的人工智能系统</small>',
        'ar': 'Omni Studio<small>نظام ذكاء اصطناعي عام، موجَّه للجميع</small>',
    },
    'En production<small>phase de tests internes</small>': {
        'en': 'In production<small>internal testing phase</small>',
        'es': 'En producción<small>fase de pruebas internas</small>',
        'pt': 'Em produção<small>fase de testes internos</small>',
        'zh': '已投入生产<small>内部测试阶段</small>',
        'ar': 'قيد التشغيل<small>مرحلة الاختبارات الداخلية</small>',
    },
    "Un système public, destiné à tous\xa0: l'accès ne sera pas réservé à un cercle fermé.": {
        'en': 'A public system, intended for everyone: access will not be limited to a closed circle.',
        'es': 'Un sistema público, destinado a todos: el acceso no estará reservado a un círculo cerrado.',
        'pt': 'Um sistema público, destinado a todos: o acesso não ficará reservado a um círculo fechado.',
        'zh': '一套面向公众、服务所有人的系统：访问不会只限于特定的圈子。',
        'ar': 'نظام عام موجَّه للجميع: لن يقتصر الوصول إليه على دائرة مغلقة.',
    },
    "Le site public d'Omni Studio existe aujourd'hui, sur son domaine officiel bosa-omni.com. La plateforme est en production, en phase de tests internes\xa0: elle n'est pas encore ouverte au public.": {
        'en': 'The public Omni Studio site exists today, on its official domain bosa-omni.com. The platform is in production, in its internal testing phase: it is not yet open to the public.',
        'es': 'El sitio público de Omni Studio existe hoy, en su dominio oficial bosa-omni.com. La plataforma está en producción, en fase de pruebas internas: aún no está abierta al público.',
        'pt': 'O site público do Omni Studio já existe, no seu domínio oficial bosa-omni.com. A plataforma está em produção, em fase de testes internos: ainda não está aberta ao público.',
        'zh': 'Omni Studio 的公开网站今天已经存在，运行在它的官方域名 bosa-omni.com 之上。平台已投入生产，正处于内部测试阶段：尚未向公众开放。',
        'ar': 'موقع Omni Studio العام موجود اليوم على نطاقه الرسمي bosa-omni.com. والمنصّة قيد التشغيل، في مرحلة الاختبارات الداخلية: وليست مفتوحة للعموم بعد.',
    },
    'La plateforme Omni Studio est en production, en phase de tests internes.': {
        'en': 'The Omni Studio platform is in production, in its internal testing phase.',
        'es': 'La plataforma Omni Studio está en producción, en fase de pruebas internas.',
        'pt': 'A plataforma Omni Studio está em produção, em fase de testes internos.',
        'zh': 'Omni Studio 平台已投入生产，正处于内部测试阶段。',
        'ar': 'منصّة Omni Studio قيد التشغيل، في مرحلة الاختبارات الداخلية.',
    },
    "L'accès public\xa0: la plateforme n'est pas encore ouverte au public, et aucune adresse d'application ni d'inscription n'est publiée.": {
        'en': 'Public access: the platform is not yet open to the public, and no application or sign-up address is published.',
        'es': 'El acceso público: la plataforma aún no está abierta al público, y no se publica ninguna dirección de aplicación ni de registro.',
        'pt': 'O acesso público: a plataforma ainda não está aberta ao público, e nenhum endereço de aplicação ou de registo é publicado.',
        'zh': '公开访问：平台尚未向公众开放，也没有公布任何应用或注册地址。',
        'ar': 'الوصول العام: المنصّة ليست مفتوحة للعموم بعد، ولا عنوان للتطبيق ولا للاشتراك منشور.',
    },
    'Site public': {
        'en': 'Public site',
        'es': 'Sitio público',
        'pt': 'Site público',
        'zh': '公开网站',
        'ar': 'الموقع العام',
    },
    'Rejoindre le groupe Telegram officiel (nouvel onglet)': {
        'en': 'Join the official Telegram group (opens in a new tab)',
        'es': 'Unirse al grupo oficial de Telegram (se abre en una pestaña nueva)',
        'pt': 'Participar do grupo oficial do Telegram (abre em uma nova aba)',
        'zh': '加入官方 Telegram 群组（在新标签页中打开）',
        'ar': 'انضم إلى مجموعة Telegram الرسمية (تُفتح في علامة تبويب جديدة)',
    },
    "Rejoindre l'écosystème sur le groupe Telegram officiel (nouvel onglet)": {
        'en': 'Join the ecosystem on the official Telegram group (opens in a new tab)',
        'es': 'Unirse al ecosistema en el grupo oficial de Telegram (se abre en una pestaña nueva)',
        'pt': 'Junte-se ao ecossistema no grupo oficial do Telegram (abre em uma nova aba)',
        'zh': '加入生态系统：前往官方 Telegram 群组（在新标签页中打开）',
        'ar': 'الانضمام إلى المنظومة عبر مجموعة Telegram الرسمية (تُفتح في علامة تبويب جديدة)',
    },
    "Coinbosa Chain relie les produits de l'écosystème\xa0: paiements, intelligence artificielle, formation et confidentialité. Le coin BOSA en est l'unité commune, à offre fixe sur la Coinbosa Chain et scellée au bloc 0.": {
        'en': 'Coinbosa Chain connects the products of the ecosystem: payments, artificial intelligence, training and privacy. The BOSA coin is their common unit, with a fixed supply on Coinbosa Chain, sealed in block 0.',
        'es': 'Coinbosa Chain conecta los productos del ecosistema: pagos, inteligencia artificial, formación y privacidad. El coin BOSA es su unidad común, de oferta fija en la Coinbosa Chain y sellada en el bloque 0.',
        'pt': 'A Coinbosa Chain conecta os produtos do ecossistema: pagamentos, inteligência artificial, formação e privacidade. O coin BOSA é a unidade comum a todos, com oferta fixa na Coinbosa Chain e selada no bloco 0.',
        'zh': 'Coinbosa Chain 把生态系统的各个产品连接起来：支付、人工智能、培训与隐私。原生币 BOSA 是其中的共同单位，在 Coinbosa Chain 上供应量固定，并封存于区块 0。',
        'ar': 'تربط Coinbosa Chain منتجات المنظومة: المدفوعات، والذكاء الاصطناعي، والتدريب، والخصوصية. وعملة BOSA هي وحدتها المشتركة، بعرض ثابت على Coinbosa Chain مختوم في الكتلة 0.',
    },
    # BOSA sur trois reseaux (Coinbosa Chain, Solana, BNB Smart Chain), decision de
    # l'editeur du 2026-12-13 : offre publiee reseau par reseau, offre totale = somme
    # des reseaux ; Omni Studio = modele d'IA de l'ecosysteme Coinbosa.
    # Cles = texte francais exact ; valeurs deja echappees pour le .js.
    'Offre sur la Coinbosa Chain': {
        'en': 'Supply on Coinbosa Chain',
        'es': 'Oferta en la Coinbosa Chain',
        'pt': 'Oferta na Coinbosa Chain',
        'zh': 'Coinbosa Chain 上的供应量',
        'ar': 'العرض على Coinbosa Chain',
    },
    'Offre native': {
        'en': 'Native supply',
        'es': 'Oferta nativa',
        'pt': 'Oferta nativa',
        'zh': '原生供应量',
        'ar': 'العرض الأصلي',
    },
    "Sur la Coinbosa Chain, chaîne de référence du projet, l'offre native de BOSA est strictement fixée à 700\xa0000\xa0000 BOSA au bloc de genèse. Aucune émission supplémentaire n'y sera jamais effectuée.": {
        'en': "On Coinbosa Chain, the project's reference chain, the native supply of BOSA is strictly fixed at 700,000,000 BOSA in the genesis block. No further issuance will ever take place there.",
        'es': 'En la Coinbosa Chain, cadena de referencia del proyecto, la oferta nativa de BOSA está estrictamente fijada en 700\xa0000\xa0000 BOSA en el bloque génesis. Nunca se realizará allí ninguna emisión adicional.',
        'pt': 'Na Coinbosa Chain, blockchain de referência do projeto, a oferta nativa de BOSA está estritamente fixada em 700.000.000 BOSA no bloco genesis. Nenhuma emissão adicional jamais será realizada nela.',
        'zh': 'Coinbosa Chain 是本项目的基准链，BOSA 在其上的原生供应量在创世区块中被严格固定为 700,000,000 BOSA。这条链上永远不会有任何增发。',
        'ar': 'على Coinbosa Chain، السلسلة المرجعية للمشروع، العرض الأصلي لـ BOSA مثبَّت تماماً عند 700,000,000 BOSA في كتلة genesis. ولن يجري عليها أي إصدار إضافي أبداً.',
    },
    '<b>Un seul actif, disponible sur trois réseaux.</b> BOSA est le coin natif de la Coinbosa Chain, chaîne de référence du projet. Il est aussi disponible sur Solana, sous la forme d\'un jeton SPL créé en 2022 (mint <code class="mono">8UyvxCoVXoVaftWzp7j9yo2sGL2HnHTFDV4capenyFaf</code>), et sur BNB Smart Chain, sous la forme d\'un jeton BEP-20 (<strong class="a-completer">adresse du contrat à publier</strong>). L\'utilisateur choisit le réseau sur lequel il dépose et retire ses BOSA\xa0; les plateformes d\'échange qui listent BOSA proposeront les trois réseaux, à commencer par Bite Fast. L\'offre est publiée réseau par réseau, dans le tableau ci-dessous\xa0: l\'offre totale de BOSA est la somme des trois réseaux. 200\xa0000\xa0000 BOSA avaient par ailleurs été émis sur BNB Chain, à une adresse qui n\'existe plus. L\'autorité d\'émission du jeton Solana n\'est pas détenue par le projet\xa0: il ne peut pas garantir de plafond sur Solana.': {
        'en': '<b>One asset, available on three networks.</b> BOSA is the native coin of Coinbosa Chain, the project\'s reference chain. It is also available on Solana, as an SPL token created in 2022 (mint <code class=\\"mono\\">8UyvxCoVXoVaftWzp7j9yo2sGL2HnHTFDV4capenyFaf</code>), and on BNB Smart Chain, as a BEP-20 token (<strong class=\\"a-completer\\">contract address to be published</strong>). Users choose the network on which they deposit and withdraw their BOSA; the exchanges that list BOSA will offer all three networks, starting with Bite Fast. The supply is published network by network, in the table below: the total supply of BOSA is the sum of the three networks. Separately, 200,000,000 BOSA had been issued on BNB Chain, at an address that no longer exists. The issuance authority of the Solana token is not held by the project: it cannot guarantee a cap on Solana.',
        'es': '<b>Un solo activo, disponible en tres redes.</b> BOSA es el coin nativo de la Coinbosa Chain, cadena de referencia del proyecto. También está disponible en Solana, como token SPL creado en 2022 (mint <code class=\\"mono\\">8UyvxCoVXoVaftWzp7j9yo2sGL2HnHTFDV4capenyFaf</code>), y en BNB Smart Chain, como token BEP-20 (<strong class=\\"a-completer\\">dirección del contrato por publicar</strong>). El usuario elige la red en la que deposita y retira sus BOSA; las plataformas de intercambio que listen BOSA ofrecerán las tres redes, empezando por Bite Fast. La oferta se publica red por red, en la tabla siguiente: la oferta total de BOSA es la suma de las tres redes. Por otra parte, se habían emitido 200\xa0000\xa0000 BOSA en BNB Chain, en una dirección que ya no existe. La autoridad de emisión del token de Solana no está en manos del proyecto: este no puede garantizar un tope en Solana.',
        'pt': '<b>Um único ativo, disponível em três redes.</b> BOSA é o coin nativo da Coinbosa Chain, blockchain de referência do projeto. Também está disponível na Solana, como token SPL criado em 2022 (mint <code class=\\"mono\\">8UyvxCoVXoVaftWzp7j9yo2sGL2HnHTFDV4capenyFaf</code>), e na BNB Smart Chain, como token BEP-20 (<strong class=\\"a-completer\\">endereço do contrato a publicar</strong>). O usuário escolhe a rede em que deposita e saca os seus BOSA; as plataformas de negociação que listarem BOSA oferecerão as três redes, a começar pela Bite Fast. A oferta é publicada rede por rede, na tabela abaixo: a oferta total de BOSA é a soma das três redes. Além disso, 200.000.000 BOSA tinham sido emitidos na BNB Chain, em um endereço que não existe mais. A autoridade de emissão do token na Solana não pertence ao projeto: ele não pode garantir um teto na Solana.',
        'zh': '<b>同一资产，可在三个网络上使用。</b>BOSA 是本项目基准链 Coinbosa Chain 的原生币。它也可在 Solana 上使用，形式为创建于 2022 年的 SPL 代币（mint <code class=\\"mono\\">8UyvxCoVXoVaftWzp7j9yo2sGL2HnHTFDV4capenyFaf</code>），并可在 BNB Smart Chain 上使用，形式为 BEP-20 代币（<strong class=\\"a-completer\\">合约地址待公布</strong>）。用户自行选择存入和提取 BOSA 所用的网络；上线 BOSA 的交易平台将提供这三个网络，首先是 Bite Fast。供应量按网络逐一公布，见下表：BOSA 的总供应量是三个网络供应量之和。另外，曾有 200,000,000 枚 BOSA 发行于 BNB Chain，其地址现已不存在。Solana 代币的发行权限不在项目手中：项目无法保证 Solana 上的供应量上限。',
        'ar': '<b>أصل واحد متاح على ثلاث شبكات.</b> BOSA هي العملة الأصلية لـ Coinbosa Chain، السلسلة المرجعية للمشروع. وهي متاحة أيضاً على Solana في شكل رمز SPL أُنشئ في 2022 (mint <code class=\\"mono\\">8UyvxCoVXoVaftWzp7j9yo2sGL2HnHTFDV4capenyFaf</code>)، وعلى BNB Smart Chain في شكل رمز BEP-20 (<strong class=\\"a-completer\\">عنوان العقد سيُنشر لاحقاً</strong>). ويختار المستخدم الشبكة التي يودع عليها وحداته من BOSA ويسحبها منها؛ وستتيح منصّات التداول التي تُدرج BOSA الشبكات الثلاث، بدءاً بـ Bite Fast. ويُنشر العرض شبكةً شبكة في الجدول أدناه: فالعرض الإجمالي لـ BOSA هو مجموع الشبكات الثلاث. ومن جهة أخرى، كانت 200,000,000 BOSA قد أُصدرت على BNB Chain في عنوان لم يعد موجوداً. وصلاحية الإصدار لرمز Solana ليست في يد المشروع: لذا لا يمكنه ضمان سقف للعرض على Solana.',
    },
    'Réseau': {
        'en': 'Network',
        'es': 'Red',
        'pt': 'Rede',
        'zh': '网络',
        'ar': 'الشبكة',
    },
    'Forme': {
        'en': 'Form',
        'es': 'Forma',
        'pt': 'Forma',
        'zh': '形式',
        'ar': 'الشكل',
    },
    'Offre publiée': {
        'en': 'Published supply',
        'es': 'Oferta publicada',
        'pt': 'Oferta publicada',
        'zh': '公布的供应量',
        'ar': 'العرض المنشور',
    },
    'Répartition': {
        'en': 'Distribution',
        'es': 'Reparto',
        'pt': 'Distribuição',
        'zh': '分配',
        'ar': 'التوزيع',
    },
    'Solana': {
        'en': 'Solana',
        'es': 'Solana',
        'pt': 'Solana',
        'zh': 'Solana',
        'ar': 'Solana',
    },
    'BNB Smart Chain': {
        'en': 'BNB Smart Chain',
        'es': 'BNB Smart Chain',
        'pt': 'BNB Smart Chain',
        'zh': 'BNB Smart Chain',
        'ar': 'BNB Smart Chain',
    },
    'Coin natif, chaîne de référence du projet': {
        'en': "Native coin, the project's reference chain",
        'es': 'Coin nativo, cadena de referencia del proyecto',
        'pt': 'Coin nativo, blockchain de referência do projeto',
        'zh': '原生币，本项目的基准链',
        'ar': 'عملة أصلية، السلسلة المرجعية للمشروع',
    },
    'Jeton SPL, créé en 2022': {
        'en': 'SPL token, created in 2022',
        'es': 'Token SPL, creado en 2022',
        'pt': 'Token SPL, criado em 2022',
        'zh': 'SPL 代币，创建于 2022 年',
        'ar': 'رمز SPL، أُنشئ في 2022',
    },
    'Jeton BEP-20': {
        'en': 'BEP-20 token',
        'es': 'Token BEP-20',
        'pt': 'Token BEP-20',
        'zh': 'BEP-20 代币',
        'ar': 'رمز BEP-20',
    },
    'Plafond de 700\xa0000\xa0000 BOSA, fixé au bloc de genèse\xa0: aucune émission possible': {
        'en': 'Cap of 700,000,000 BOSA, fixed in the genesis block: no issuance possible',
        'es': 'Tope de 700\xa0000\xa0000 BOSA, fijado en el bloque génesis: ninguna emisión posible',
        'pt': 'Teto de 700.000.000 BOSA, fixado no bloco genesis: nenhuma emissão possível',
        'zh': '上限 700,000,000 BOSA，固定于创世区块：不可能增发',
        'ar': 'سقف قدره 700,000,000 BOSA، مثبَّت في كتلة genesis: لا إصدار ممكناً',
    },
    '499\xa0999\xa0940,39 BOSA, relevé on-chain du 13 décembre 2026 (environ 500\xa0000\xa0000 émis, une petite part brûlée)\xa0; aucun plafond garanti par le projet': {
        'en': '499,999,940.39 BOSA, on-chain reading of December 13, 2026 (about 500,000,000 issued, a small part burned); no cap guaranteed by the project',
        'es': '499\xa0999\xa0940,39 BOSA, lectura on-chain del 13 de diciembre de 2026 (unos 500\xa0000\xa0000 emitidos, una pequeña parte quemada); ningún tope garantizado por el proyecto',
        'pt': '499.999.940,39 BOSA, leitura on-chain de 13 de dezembro de 2026 (cerca de 500.000.000 emitidos, uma pequena parte queimada); nenhum teto garantido pelo projeto',
        'zh': '499,999,940.39 BOSA，2026 年 12 月 13 日链上读数（约发行 500,000,000 枚，其中一小部分已销毁）；项目不保证任何上限',
        'ar': '499,999,940.39 BOSA، بحسب قراءة على السلسلة بتاريخ 13 ديسمبر 2026 (أُصدر نحو 500,000,000، وأُحرق جزء صغير منها)؛ ولا يضمن المشروع أي سقف',
    },
    '700\xa0000\xa0000 BOSA prévus, au déploiement du contrat': {
        'en': '700,000,000 BOSA planned, when the contract is deployed',
        'es': '700\xa0000\xa0000 BOSA previstos, al desplegarse el contrato',
        'pt': '700.000.000 BOSA previstos, na implantação do contrato',
        'zh': '计划 700,000,000 BOSA，于合约部署时发行',
        'ar': '700,000,000 BOSA مقرَّرة عند إطلاق العقد',
    },
    'La somme des trois réseaux': {
        'en': 'The sum of the three networks',
        'es': 'La suma de las tres redes',
        'pt': 'A soma das três redes',
        'zh': '三个网络之和',
        'ar': 'مجموع الشبكات الثلاث',
    },
    'Treize postes, publiés ci-dessous': {
        'en': 'Thirteen allocations, published below',
        'es': 'Trece partidas, publicadas más abajo',
        'pt': 'Treze rubricas, publicadas abaixo',
        'zh': '十三个分配项，见下文',
        'ar': 'ثلاثة عشر بنداً، منشورة أدناه',
    },
    "L'éditeur détient environ 95\xa0% des jetons": {
        'en': 'The publisher holds about 95% of the tokens',
        'es': 'El editor posee alrededor del 95\xa0% de los tokens',
        'pt': 'A empresa responsável detém cerca de 95% dos tokens',
        'zh': '发行方持有约 95% 的代币',
        'ar': 'يحوز الناشر نحو 95 % من الرموز',
    },
    'Publiée au déploiement': {
        'en': 'Published at deployment',
        'es': 'Publicado en el despliegue',
        'pt': 'Publicada na implantação',
        'zh': '部署时公布',
        'ar': 'تُنشر عند الإطلاق',
    },
    "Treize postes, cent pour cent de l'offre native.": {
        'en': 'Thirteen allocations, one hundred percent of the native supply.',
        'es': 'Trece partidas, cien por cien de la oferta nativa.',
        'pt': 'Treze rubricas, cem por cento da oferta nativa.',
        'zh': '十三个分配项，占原生供应量的百分之百。',
        'ar': 'ثلاثة عشر بنداً، ومئة في المئة من العرض الأصلي.',
    },
    "La répartition officielle de l'offre native de BOSA, sur la Coinbosa Chain, telle qu'elle figure au livre blanc. Les volumes s'additionnent exactement à l'offre scellée au bloc de genèse. Sur Solana, l'éditeur détient environ 95\xa0% des jetons\xa0; sur BNB Smart Chain, la répartition sera publiée au déploiement.": {
        'en': 'The official breakdown of the native supply of BOSA, on Coinbosa Chain, as it appears in the whitepaper. The volumes add up exactly to the supply sealed in the genesis block. On Solana, the publisher holds about 95% of the tokens; on BNB Smart Chain, the breakdown will be published at deployment.',
        'es': 'El reparto oficial de la oferta nativa de BOSA, en la Coinbosa Chain, tal como figura en el libro blanco. Los volúmenes suman exactamente la oferta sellada en el bloque génesis. En Solana, el editor posee alrededor del 95\xa0% de los tokens; en BNB Smart Chain, el reparto se publicará en el despliegue.',
        'pt': 'A distribuição oficial da oferta nativa de BOSA, na Coinbosa Chain, tal como consta no whitepaper. Os volumes somam exatamente a oferta selada no bloco genesis. Na Solana, a empresa responsável detém cerca de 95% dos tokens; na BNB Smart Chain, a distribuição será publicada na implantação.',
        'zh': 'BOSA 原生供应量在 Coinbosa Chain 上的官方分配，与白皮书所载一致。各项数量相加，正好等于封存于创世区块的供应量。在 Solana 上，发行方持有约 95% 的代币；在 BNB Smart Chain 上，分配将于部署时公布。',
        'ar': 'التوزيع الرسمي للعرض الأصلي لـ BOSA على Coinbosa Chain، كما يرد في الورقة البيضاء. وتُجمَع الأحجام لتساوي تماماً العرض المختوم في كتلة genesis. وعلى Solana، يحوز الناشر نحو 95 % من الرموز؛ أما على BNB Smart Chain، فسيُنشر التوزيع عند الإطلاق.',
    },
    "<b>Une tokenomique stricte se lit à ses totaux.</b> Les treize postes font 100\xa0% de l'offre native de la Coinbosa Chain, soit 700\xa0000\xa0000 BOSA, et cette offre est scellée au bloc de genèse\xa0: aucune ligne ne peut être créée après coup sans changer de chaîne.": {
        'en': '<b>A strict tokenomics is read in its totals.</b> The thirteen allocations make up 100% of the native supply of Coinbosa Chain, that is 700,000,000 BOSA, and this supply is sealed at the genesis block: no line can be created after the fact without changing chains.',
        'es': '<b>Una tokenómica estricta se lee en sus totales.</b> Las trece partidas suman el 100\xa0% de la oferta nativa de la Coinbosa Chain, es decir 700\xa0000\xa0000 BOSA, y esta oferta está sellada en el bloque génesis: ninguna línea puede crearse después sin cambiar de cadena.',
        'pt': '<b>Uma tokenômica estrita se lê pelos seus totais.</b> As treze rubricas somam 100% da oferta nativa da Coinbosa Chain, ou seja, 700.000.000 BOSA, e essa oferta está selada no bloco genesis: nenhuma linha pode ser criada depois sem mudar de blockchain.',
        'zh': '<b>严谨的代币经济要看它的总数。</b>十三个分配项构成 Coinbosa Chain 原生供应量的 100%，即 700,000,000 BOSA，而这一供应量封存于创世区块：任何一项都无法事后添加，除非换一条链。',
        'ar': '<b>اقتصاد الرمز الصارم يُقرأ من إجمالياته.</b> فالبنود الثلاثة عشر تشكّل 100 % من العرض الأصلي لـ Coinbosa Chain، أي 700,000,000 BOSA، وهذا العرض مختوم في كتلة genesis: فلا يمكن استحداث أي سطر بعد ذلك دون تغيير السلسلة.',
    },
    "<b>L'offre en circulation se calcule réseau par réseau.</b> Pour chaque réseau, on part de son offre, puis on retire les avoirs des portefeuilles du projet et les allocations bloquées. L'offre en circulation de BOSA est la somme des trois résultats.": {
        'en': "<b>The circulating supply is calculated network by network.</b> For each network, start from its supply, then subtract the holdings of the project's wallets and the locked allocations. The circulating supply of BOSA is the sum of the three results.",
        'es': '<b>La oferta en circulación se calcula red por red.</b> Para cada red, se parte de su oferta y se restan las tenencias de las carteras del proyecto y las asignaciones bloqueadas. La oferta en circulación de BOSA es la suma de los tres resultados.',
        'pt': '<b>A oferta em circulação é calculada rede por rede.</b> Para cada rede, parte-se da sua oferta e subtraem-se os saldos das carteiras do projeto e as alocações bloqueadas. A oferta em circulação de BOSA é a soma dos três resultados.',
        'zh': '<b>流通供应量按网络逐一计算。</b>对每个网络，从其供应量出发，减去项目钱包的持有量和锁定分配。BOSA 的流通供应量是这三个结果之和。',
        'ar': '<b>يُحسب العرض المتداول شبكةً شبكة.</b> لكل شبكة، يُنطلق من عرضها، ثم تُطرح منه أرصدة محافظ المشروع والمخصّصات المقفلة. والعرض المتداول لـ BOSA هو مجموع النتائج الثلاث.',
    },
    "Sur la Coinbosa Chain, l'offre native de BOSA est fixée à 700\xa0000\xa0000 d'unités, réparties en treize postes, et aucune émission supplémentaire n'y sera jamais effectuée. BOSA est aussi disponible sur Solana et sur BNB Smart Chain\xa0: l'offre est publiée réseau par réseau.": {
        'en': 'On Coinbosa Chain, the native supply of BOSA is fixed at 700,000,000 units, split across thirteen allocations, and no further issuance will ever take place there. BOSA is also available on Solana and on BNB Smart Chain: the supply is published network by network.',
        'es': 'En la Coinbosa Chain, la oferta nativa de BOSA está fijada en 700\xa0000\xa0000 de unidades, repartidas en trece partidas, y nunca se realizará allí ninguna emisión adicional. BOSA también está disponible en Solana y en BNB Smart Chain: la oferta se publica red por red.',
        'pt': 'Na Coinbosa Chain, a oferta nativa de BOSA está fixada em 700.000.000 de unidades, distribuídas em treze rubricas, e nenhuma emissão adicional jamais será realizada nela. O BOSA também está disponível na Solana e na BNB Smart Chain: a oferta é publicada rede por rede.',
        'zh': '在 Coinbosa Chain 上，BOSA 的原生供应量固定为 700,000,000 个单位，分为十三个分配项，这条链上永远不会有任何增发。BOSA 也可在 Solana 和 BNB Smart Chain 上使用：供应量按网络逐一公布。',
        'ar': 'على Coinbosa Chain، العرض الأصلي لـ BOSA مثبَّت عند 700,000,000 وحدة، موزَّعة على ثلاثة عشر بنداً، ولن يجري عليها أي إصدار إضافي أبداً. وBOSA متاحة أيضاً على Solana وعلى BNB Smart Chain: ويُنشر العرض شبكةً شبكة.',
    },
    "BOSA Omni AI développe Omni Studio, le modèle d'IA de l'écosystème Coinbosa\xa0: un système d'IA public destiné à tous. Vous écrivez\xa0; des agents reformulent votre demande, la répartissent entre des spécialistes, réunissent les ressources nécessaires, et vous rendent un travail terminé.": {
        'en': 'BOSA Omni AI is building Omni Studio, the AI model of the Coinbosa ecosystem: a public AI system intended for everyone. You write; agents rephrase your request, share it out among specialists, gather the resources it needs, and hand back finished work.',
        'es': 'BOSA Omni AI desarrolla Omni Studio, el modelo de IA del ecosistema Coinbosa: un sistema de IA público destinado a todos. Usted escribe; unos agentes reformulan su petición, la reparten entre especialistas, reúnen los recursos necesarios y le devuelven un trabajo terminado.',
        'pt': 'O BOSA Omni AI desenvolve o Omni Studio, o modelo de IA do ecossistema Coinbosa: um sistema de IA público destinado a todos. Escreve-se o pedido; agentes reformulam-no, repartem-no entre especialistas, reúnem os recursos necessários e devolvem um trabalho terminado.',
        'zh': 'BOSA Omni AI 正在开发 Omni Studio，它是 Coinbosa 生态系统的人工智能模型，也是一套面向公众、服务所有人的人工智能系统。您写下需求，智能体把它重述一遍，分派给各有专长的同伴，调齐所需的资源，然后把做完的工作交还给您。',
        'ar': 'تطوّر BOSA Omni AI منصّة Omni Studio، نموذج الذكاء الاصطناعي لمنظومة Coinbosa، وهي نظام ذكاء اصطناعي عام موجَّه للجميع. أنت تكتب؛ ووكلاء يعيدون صياغة طلبك، ويوزّعونه بين متخصّصين، ويجمعون الموارد اللازمة، ثم يسلّمونك عملًا منجزًا.',
    },
    'Sur la Coinbosa Chain, l\'offre native du coin BOSA est fixée à <span class="mono tnum">700\xa0000\xa0000</span> unités\xa0: aucune émission supplémentaire n\'y sera jamais effectuée, l\'offre finale est scellée au bloc genesis. BOSA est aussi disponible sur Solana et sur BNB Smart Chain.': {
        'en': 'On Coinbosa Chain, the native supply of the BOSA coin is fixed at <span class=\\"mono tnum\\">700,000,000</span> units: no further issuance will ever take place there, and the final supply is sealed in the genesis block. BOSA is also available on Solana and on BNB Smart Chain.',
        'es': 'En la Coinbosa Chain, la oferta nativa del coin BOSA está fijada en <span class=\\"mono tnum\\">700\xa0000\xa0000</span> unidades: nunca se realizará allí ninguna emisión adicional, y la oferta final está sellada en el bloque génesis. BOSA también está disponible en Solana y en BNB Smart Chain.',
        'pt': 'Na Coinbosa Chain, a oferta nativa do coin BOSA está fixada em <span class=\\"mono tnum\\">700.000.000</span> unidades: nenhuma emissão adicional jamais será realizada nela, e a oferta final está selada no bloco genesis. O BOSA também está disponível na Solana e na BNB Smart Chain.',
        'zh': '在 Coinbosa Chain 上，原生币 BOSA 的原生供应量固定为 <span class=\\"mono tnum\\">700,000,000</span> 个单位：这条链上永远不会有任何增发，最终供应量封存于创世区块。BOSA 也可在 Solana 和 BNB Smart Chain 上使用。',
        'ar': 'على Coinbosa Chain، العرض الأصلي لعملة BOSA مثبَّت عند <span class=\\"mono tnum\\">700,000,000</span> وحدة: ولن يجري عليها أي إصدار إضافي أبداً، فالعرض النهائي مختوم في كتلة genesis. وBOSA متاحة أيضاً على Solana وعلى BNB Smart Chain.',
    },
    "Le projet répond à la fragmentation entre la finance décentralisée, l'usage quotidien des cryptomonnaies et l'accès universel aux technologies d'intelligence artificielle. Le coin natif BOSA, dont l'offre est scellée à 700\xa0000\xa0000 d'unités sur la Coinbosa Chain, circule dans l'ensemble.": {
        'en': 'The project addresses the fragmentation between decentralized finance, everyday cryptocurrency use and universal access to artificial intelligence technologies. The native BOSA coin, whose supply is sealed at 700,000,000 units on Coinbosa Chain, circulates throughout.',
        'es': 'El proyecto responde a la fragmentación entre las finanzas descentralizadas, el uso cotidiano de las criptomonedas y el acceso universal a las tecnologías de inteligencia artificial. El coin nativo BOSA, cuya oferta está sellada en 700\xa0000\xa0000 de unidades en la Coinbosa Chain, circula por el conjunto.',
        'pt': 'O projeto responde à fragmentação entre as finanças descentralizadas, o uso cotidiano das criptomoedas e o acesso universal às tecnologias de inteligência artificial. O coin nativo BOSA, cuja oferta está selada em 700.000.000 de unidades na Coinbosa Chain, circula por todo o conjunto.',
        'zh': '项目回应的是去中心化金融、加密货币的日常使用与人工智能技术的普遍可及之间的割裂。原生币 BOSA 在 Coinbosa Chain 上的供应量封存为 700,000,000 个单位，在整个生态系统中流通。',
        'ar': 'يعالج المشروع التجزؤ بين التمويل اللامركزي، والاستعمال اليومي للعملات المشفّرة، والوصول الشامل إلى تقنيات الذكاء الاصطناعي. والعملة الأصلية BOSA، المختوم عرضها عند 700,000,000 وحدة على Coinbosa Chain، تدور في المنظومة كلها.',
    },
    "La marque est BOSA Omni AI\xa0; la plateforme s'appelle Omni Studio, et c'est le modèle d'IA de l'écosystème Coinbosa. Sa promesse tient en une ligne\xa0: «\xa0Un prompt. Un résultat abouti.\xa0» Une demande suffit, des agents s'occupent du reste.": {
        'en': 'The brand is BOSA Omni AI; the platform is called Omni Studio, and it is the AI model of the Coinbosa ecosystem. Its promise fits on one line: \\"One prompt. One finished result.\\" A single request is enough, the agents handle the rest.',
        'es': 'La marca es BOSA Omni AI; la plataforma se llama Omni Studio, y es el modelo de IA del ecosistema Coinbosa. Su promesa cabe en una línea: «Un prompt. Un resultado acabado.» Basta con una petición, los agentes se ocupan del resto.',
        'pt': 'A marca é BOSA Omni AI; a plataforma chama-se Omni Studio, e é o modelo de IA do ecossistema Coinbosa. A sua promessa cabe numa linha: «Um prompt. Um resultado acabado.» Basta um pedido, os agentes tratam do resto.',
        'zh': 'BOSA Omni AI 是品牌的名字，Omni Studio 是平台的名字，也是 Coinbosa 生态系统的人工智能模型。它的承诺只有一行：“一个提示词。一份完成的成果。”一次请求就够了，其余交给智能体。',
        'ar': 'العلامة هي BOSA Omni AI؛ والمنصّة تُسمّى Omni Studio، وهي نموذج الذكاء الاصطناعي لمنظومة Coinbosa. ووعدها يسع سطرًا واحدًا: «طلب واحد. نتيجة مكتملة.» طلب واحد يكفي، والوكلاء يتولّون الباقي.',
    },
    "Sur la Coinbosa Chain, l'offre native de BOSA est strictement fixée à 700\xa0000\xa0000 d'unités, scellées au bloc genesis\xa0; BOSA est aussi disponible sur Solana et sur BNB Smart Chain. La répartition complète — développement, technique, recherche, équipe, liquidité, sécurité, audit, communauté — et l'offre de chaque réseau sont publiées sur la page Chaîne &amp; BOSA.": {
        'en': 'On Coinbosa Chain, the native supply of BOSA is strictly fixed at 700,000,000 units, sealed in the genesis block; BOSA is also available on Solana and on BNB Smart Chain. The full breakdown — development, technical, research, team, liquidity, security, audit, community — and the supply of each network are published on the Chain &amp; BOSA page.',
        'es': 'En la Coinbosa Chain, la oferta nativa de BOSA está estrictamente fijada en 700\xa0000\xa0000 de unidades, selladas en el bloque génesis; BOSA también está disponible en Solana y en BNB Smart Chain. El reparto completo —desarrollo, técnica, investigación, equipo, liquidez, seguridad, auditoría, comunidad— y la oferta de cada red se publican en la página Cadena &amp; BOSA.',
        'pt': 'Na Coinbosa Chain, a oferta nativa de BOSA está estritamente fixada em 700.000.000 de unidades, seladas no bloco genesis; o BOSA também está disponível na Solana e na BNB Smart Chain. A distribuição completa — desenvolvimento, técnica, pesquisa, equipe, liquidez, segurança, auditoria, comunidade — e a oferta de cada rede estão publicadas na página Blockchain &amp; BOSA.',
        'zh': '在 Coinbosa Chain 上，BOSA 的原生供应量被严格固定为 700,000,000 个单位，并封存于创世区块；BOSA 也可在 Solana 和 BNB Smart Chain 上使用。完整的分配——开发、技术、研究、团队、流动性、安全、审计、社区——以及各网络的供应量，公布在“链 &amp; BOSA”页面上。',
        'ar': 'على Coinbosa Chain، العرض الأصلي لـ BOSA مثبَّت تماماً عند 700,000,000 وحدة، مختومة في كتلة genesis؛ وBOSA متاحة أيضاً على Solana وعلى BNB Smart Chain. والتوزيع الكامل — التطوير، والتقنية، والبحث، والفريق، والسيولة، والأمن، والتدقيق، والمجتمع — وعرض كل شبكة منشوران في صفحة السلسلة &amp; BOSA.',
    },
    "<b>Le coin natif BOSA alimente l'ensemble.</b> Son offre native, sur la Coinbosa Chain, est scellée à 700\xa0000\xa0000 d'unités\xa0: aucune émission supplémentaire n'y sera jamais effectuée.": {
        'en': '<b>The native BOSA coin powers the whole ecosystem.</b> Its native supply, on Coinbosa Chain, is sealed at 700,000,000 units: no further issuance will ever take place there.',
        'es': '<b>El coin nativo BOSA alimenta el conjunto.</b> Su oferta nativa, en la Coinbosa Chain, está sellada en 700\xa0000\xa0000 de unidades: nunca se realizará allí ninguna emisión adicional.',
        'pt': '<b>O coin nativo BOSA alimenta o conjunto.</b> Sua oferta nativa, na Coinbosa Chain, está selada em 700.000.000 de unidades: nenhuma emissão adicional jamais será realizada nela.',
        'zh': '<b>原生币 BOSA 驱动着整个生态系统。</b>它在 Coinbosa Chain 上的原生供应量封存为 700,000,000 个单位：这条链上永远不会有任何增发。',
        'ar': '<b>العملة الأصلية BOSA تُشغّل المنظومة كلها.</b> وعرضها الأصلي على Coinbosa Chain مختوم عند 700,000,000 وحدة: ولن يجري عليها أي إصدار إضافي أبداً.',
    },
    "BOSA Omni AI est la marque\xa0; Omni Studio est la plateforme, et le modèle d'IA de l'écosystème Coinbosa. Un système d'IA public, destiné à tous, pensé pour celles et ceux que le code, le raisonnement et la réflexion intéressent.": {
        'en': 'BOSA Omni AI is the brand; Omni Studio is the platform, and the AI model of the Coinbosa ecosystem. A public AI system, intended for everyone, made for those who care about code, reasoning and thinking.',
        'es': 'BOSA Omni AI es la marca; Omni Studio es la plataforma, y el modelo de IA del ecosistema Coinbosa. Un sistema de IA público, destinado a todos, pensado para quienes se interesan por el código, el razonamiento y la reflexión.',
        'pt': 'BOSA Omni AI é a marca; Omni Studio é a plataforma, e o modelo de IA do ecossistema Coinbosa. Um sistema de IA público, destinado a todos, pensado para quem se interessa por código, raciocínio e reflexão.',
        'zh': 'BOSA Omni AI 是品牌的名字，Omni Studio 是平台的名字，也是 Coinbosa 生态系统的人工智能模型。这是一套面向公众、服务所有人的人工智能系统，为关心代码、推理与思考的人而设计。',
        'ar': 'BOSA Omni AI هي العلامة؛ وOmni Studio هي المنصّة، وهي نموذج الذكاء الاصطناعي لمنظومة Coinbosa. نظام ذكاء اصطناعي عام، موجَّه للجميع، وُضع لمن تهمّهم الشيفرة والاستدلال والتفكير.',
    },
    # <<< v2.1 (2026-12-13)
    # Ajout 2026-12-13 : section « Sa place » de bosa-omni-ai.html, sans mention de partenaire
    # (le partenaire du projet BOSA Omni n'est pas celui de Coinbosa).
    "Une start-up de Coinbosa, <span class=\"grad\">au cœur de son écosystème.</span>": {"en": "A Coinbosa start-up, <span class=\\\"grad\\\">at the heart of its ecosystem.</span>", "es": "Una start-up de Coinbosa, <span class=\\\"grad\\\">en el corazón de su ecosistema.</span>", "pt": "Uma start-up da Coinbosa, <span class=\\\"grad\\\">no centro do seu ecossistema.</span>", "zh": "Coinbosa 旗下的初创项目，<span class=\\\"grad\\\">位于其生态系统的核心。</span>", "ar": "شركة ناشئة تابعة لـ Coinbosa، <span class=\\\"grad\\\">في قلب منظومتها.</span>"},
    "BOSA Omni AI n’est pas un produit isolé : il fait partie de l’écosystème Coinbosa.": {"en": "BOSA Omni AI is not a stand-alone product: it is part of the Coinbosa ecosystem.", "es": "BOSA Omni AI no es un producto aislado: forma parte del ecosistema Coinbosa.", "pt": "O BOSA Omni AI não é um produto isolado: faz parte do ecossistema Coinbosa.", "zh": "BOSA Omni AI 并非孤立的产品：它是 Coinbosa 生态系统的一部分。", "ar": "ليس BOSA Omni AI منتجًا معزولًا: إنه جزء من منظومة Coinbosa."},
    # Ajout 2026-12-13 : faits confirmes par l'editeur (
    # Coinbosa Card = carte de debit, reseau choisi a la mise en production 2027).
    # Valeurs deja echappees pour le .js ; cles = texte francais exact.
    'Une carte de débit, prévue pour 2027, qui reliera la détention de cryptomonnaies aux achats du quotidien, sans limitation régionale.': {'en': 'A debit card, planned for 2027, that will connect cryptocurrency holdings to everyday purchases, with no regional restriction.', 'es': 'Una tarjeta de débito, prevista para 2027, que conectará la tenencia de criptomonedas con las compras cotidianas, sin limitación regional.', 'pt': 'Um cartão de débito, previsto para 2027, que vai conectar a posse de criptomoedas às compras do dia a dia, sem limitação regional.', 'zh': '一张借记卡，计划于 2027 年推出，将把加密货币的持有与日常消费连接起来，不设地区限制。', 'ar': 'بطاقة خصم، مقرّرة لعام 2027، ستربط حيازة العملات المشفّرة بالمشتريات اليومية، دون قيد إقليمي.'},
    "Pensée dès 2022, elle répond à l'impossibilité, pour un détenteur de cryptomonnaies, de régler ses achats du quotidien ou d'obtenir des espèces lors d'un déplacement. Ce sera une carte de débit, conçue sans limitation régionale\xa0; sa mise en production est prévue en 2027.": {'en': 'Designed as early as 2022, it addresses the inability, for a cryptocurrency holder, to pay for everyday purchases or to obtain cash while traveling. It will be a debit card, built with no regional restriction; launch is planned for 2027.', 'es': 'Pensada desde 2022, responde a la imposibilidad, para un tenedor de criptomonedas, de pagar sus compras cotidianas o de obtener efectivo durante un desplazamiento. Será una tarjeta de débito, concebida sin limitación regional; su puesta en producción está prevista para 2027.', 'pt': 'Concebido já em 2022, ele responde à impossibilidade, para quem detém criptomoedas, de pagar suas compras do dia a dia ou de obter dinheiro em espécie em viagem. Será um cartão de débito, pensado sem limitação regional; a entrada em produção está prevista para 2027.', 'zh': '它的构想始于 2022 年，针对的是加密货币持有者既无法支付日常消费、也无法在旅途中取到现金的处境。它将是一张借记卡，设计上不设地区限制；计划于 2027 年投入运营。', 'ar': 'وُضِع تصوّرها منذ 2022، وهي تعالج عجز حامل العملات المشفّرة عن تسديد مشترياته اليومية أو عن الحصول على نقد أثناء سفره. وستكون بطاقة خصم مصمَّمة دون قيد إقليمي؛ ومن المقرّر إطلاقها في 2027.'},
    "La Coinbosa Card sera une carte de débit, conçue pour les paiements du quotidien à l'échelle mondiale. Mise en production prévue en 2027.": {'en': 'The Coinbosa Card will be a debit card, designed for everyday payments worldwide. Launch planned for 2027.', 'es': 'La Coinbosa Card será una tarjeta de débito, concebida para los pagos cotidianos a escala mundial. Puesta en producción prevista para 2027.', 'pt': 'O Coinbosa Card será um cartão de débito, pensado para os pagamentos do dia a dia em escala mundial. Entrada em produção prevista para 2027.', 'zh': 'Coinbosa Card 将是一张借记卡，面向全球范围的日常支付而设计。计划于 2027 年投入运营。', 'ar': 'ستكون Coinbosa Card بطاقة خصم مصمَّمة لمدفوعات الحياة اليومية على النطاق العالمي. ومن المقرّر إطلاقها في 2027.'},
    "Pensée dès 2022, elle répond au problème des détenteurs de cryptomonnaies qui ne peuvent ni régler leurs achats du quotidien ni obtenir des espèces immédiatement en déplacement à l'étranger. Contrairement à des cartes concurrentes restreintes à l'Europe ou aux États-Unis, elle est conçue sans limitation régionale. Ce sera une carte de débit\xa0: le réseau, Visa ou Mastercard, sera choisi à la mise en production, prévue en 2027.": {'en': 'Designed as early as 2022, it addresses the problem of cryptocurrency holders who can neither pay for their everyday purchases nor obtain cash immediately while traveling abroad. Unlike competing cards restricted to Europe or the United States, it is built with no regional restriction. It will be a debit card: the network, Visa or Mastercard, will be chosen at launch, planned for 2027.', 'es': 'Pensada desde 2022, responde al problema de los tenedores de criptomonedas que no pueden ni pagar sus compras cotidianas ni obtener efectivo de inmediato durante un viaje al extranjero. A diferencia de tarjetas competidoras restringidas a Europa o a Estados Unidos, está concebida sin limitación regional. Será una tarjeta de débito: la red, Visa o Mastercard, se elegirá en la puesta en producción, prevista para 2027.', 'pt': 'Concebido já em 2022, ele responde ao problema dos detentores de criptomoedas que não conseguem nem pagar suas compras do dia a dia nem obter dinheiro em espécie de imediato em viagem ao exterior. Ao contrário de cartões concorrentes restritos à Europa ou aos Estados Unidos, ele é pensado sem limitação regional. Será um cartão de débito: a rede, Visa ou Mastercard, será escolhida na entrada em produção, prevista para 2027.', 'zh': '它的构想始于 2022 年，回应的是加密货币持有者的处境：既无法支付日常消费，也无法在境外出行时立刻取到现金。与仅限欧洲或美国使用的同类卡片不同，它在设计上不设地区限制。它将是一张借记卡，计划于 2027 年投入运营；卡组织（Visa 或 Mastercard）届时选定。', 'ar': 'وُضِع تصوّرها منذ 2022، وهي تعالج مشكلة حاملي العملات المشفّرة الذين لا يستطيعون تسديد مشترياتهم اليومية ولا الحصول على نقد فوري أثناء تنقّلهم في الخارج. وخلافاً لبطاقات منافسة مقصورة على أوروبا أو الولايات المتحدة، فهي مصمَّمة دون قيد إقليمي. وستكون بطاقة خصم: تُختار الشبكة، Visa أو Mastercard، عند الإطلاق المقرّر في 2027.'},
    "Pensée dès 2022, la Coinbosa Card sera une carte de débit ouvrant l'accès direct aux paiements physiques mondiaux. Sa mise en production est prévue en 2027.": {'en': 'Designed as early as 2022, the Coinbosa Card will be a debit card opening direct access to physical payments worldwide. Its launch is planned for 2027.', 'es': 'Pensada desde 2022, la Coinbosa Card será una tarjeta de débito que abrirá el acceso directo a los pagos físicos mundiales. Su puesta en producción está prevista para 2027.', 'pt': 'Concebido já em 2022, o Coinbosa Card será um cartão de débito que abrirá o acesso direto aos pagamentos físicos mundiais. A entrada em produção está prevista para 2027.', 'zh': 'Coinbosa Card 的构想始于 2022 年，它将是一张借记卡，直接打开全球实体支付的通道。计划于 2027 年投入运营。', 'ar': 'وُضِع تصوّرها منذ 2022، وستكون Coinbosa Card بطاقة خصم تفتح وصولاً مباشراً إلى المدفوعات المادية عالمياً. ومن المقرّر إطلاقها في 2027.'},
    "<b>À venir\xa0: une carte de débit, sans limitation régionale.</b> Contrairement aux cartes concurrentes restreintes à l'Europe ou aux États-Unis, la Coinbosa Card est conçue pour l'échelle mondiale. Le réseau, Visa ou Mastercard, sera choisi à la mise en production, prévue en 2027. Son site est hors ligne pendant le développement, qui continue.": {'en': '<b>Upcoming: a debit card, with no regional restriction.</b> Unlike competing cards restricted to Europe or the United States, the Coinbosa Card is designed for worldwide use. The network, Visa or Mastercard, will be chosen at launch, planned for 2027. Its website is offline while development continues.', 'es': '<b>Próximamente: una tarjeta de débito, sin limitación regional.</b> A diferencia de las tarjetas competidoras restringidas a Europa o a Estados Unidos, la Coinbosa Card está concebida para la escala mundial. La red, Visa o Mastercard, se elegirá en la puesta en producción, prevista para 2027. Su sitio web está fuera de línea durante el desarrollo, que continúa.', 'pt': '<b>Em breve: um cartão de débito, sem limitação regional.</b> Ao contrário dos cartões concorrentes restritos à Europa ou aos Estados Unidos, o Coinbosa Card é pensado para a escala mundial. A rede, Visa ou Mastercard, será escolhida na entrada em produção, prevista para 2027. O site está fora do ar durante o desenvolvimento, que continua.', 'zh': '<b>即将推出：一张不设地区限制的借记卡。</b>与仅限欧洲或美国使用的同类卡片不同，Coinbosa Card 面向全球范围设计。它计划于 2027 年投入运营，卡组织（Visa 或 Mastercard）届时选定。开发期间其网站暂时下线，开发仍在继续。', 'ar': '<b>قريباً: بطاقة خصم دون قيد إقليمي.</b> فخلافاً للبطاقات المنافسة المقصورة على أوروبا أو الولايات المتحدة، صُمِّمت Coinbosa Card للنطاق العالمي. وستُختار الشبكة، Visa أو Mastercard، عند الإطلاق المقرّر في 2027. وموقعها متوقّف خلال فترة التطوير، الذي يتواصل.'},
    'Carte de débit, mise en production prévue en 2027\xa0; le réseau, Visa ou Mastercard, sera choisi à ce moment-là. Son site est hors ligne pendant le développement, qui continue.': {'en': 'Debit card, launch planned for 2027; the network, Visa or Mastercard, will be chosen at that point. Its website is offline while development continues.', 'es': 'Tarjeta de débito, puesta en producción prevista para 2027; la red, Visa o Mastercard, se elegirá en ese momento. Su sitio web está fuera de línea durante el desarrollo, que continúa.', 'pt': 'Cartão de débito, entrada em produção prevista para 2027; a rede, Visa ou Mastercard, será escolhida nesse momento. O site está fora do ar durante o desenvolvimento, que continua.', 'zh': '借记卡，计划于 2027 年投入运营；卡组织（Visa 或 Mastercard）届时选定。开发期间其网站暂时下线，开发仍在继续。', 'ar': 'بطاقة خصم، من المقرّر إطلاقها في 2027؛ وستُختار الشبكة، Visa أو Mastercard، في ذلك الحين. وموقعها متوقّف خلال فترة التطوير، الذي يتواصل.'},
    # >>> 2026-12-14 : decisions de l'editeur. Sur Solana, un NOUVEAU jeton SPL sera cree ;
    # Solana et BNB Smart Chain sont presentes au futur (les jetons n'existent pas encore) :
    # 700 000 000 prevus, adresse a publier, repartition publiee au deploiement ; le jeton SPL
    # de 2022 sera remplace. Coinbosa VPN : « En test ».
    # Cles = texte francais exact de i18n-fr.json ; valeurs deja echappees pour le .js.
    '<b>Un seul actif, sur trois réseaux.</b> BOSA est le coin natif de la Coinbosa Chain, chaîne de référence du projet. Il sera aussi disponible sur Solana, sous la forme d\'un nouveau jeton SPL (<strong class="a-completer">adresse du jeton à publier</strong>), et sur BNB Smart Chain, sous la forme d\'un jeton BEP-20 (<strong class="a-completer">adresse du contrat à publier</strong>). L\'utilisateur choisit le réseau sur lequel il dépose et retire ses BOSA\xa0; les plateformes d\'échange qui listent BOSA proposeront les trois réseaux, à commencer par Bite Fast. L\'offre est publiée réseau par réseau, dans le tableau ci-dessous\xa0: l\'offre totale de BOSA est la somme des trois réseaux. Le jeton SPL créé en 2022 (mint <code class="mono">8UyvxCoVXoVaftWzp7j9yo2sGL2HnHTFDV4capenyFaf</code>) sera remplacé par le nouveau jeton SPL, dont l\'adresse sera publiée à sa création. 200\xa0000\xa0000 BOSA avaient par ailleurs été émis sur BNB Chain, à une adresse qui n\'existe plus.': {
        'en': '<b>One asset, across three networks.</b> BOSA is the native coin of Coinbosa Chain, the project\'s reference chain. It will also be available on Solana, as a new SPL token (<strong class=\\"a-completer\\">token address to be published</strong>), and on BNB Smart Chain, as a BEP-20 token (<strong class=\\"a-completer\\">contract address to be published</strong>). Users choose the network on which they deposit and withdraw their BOSA; the exchanges that list BOSA will offer all three networks, starting with Bite Fast. The supply is published network by network, in the table below: the total supply of BOSA is the sum of the three networks. The SPL token created in 2022 (mint <code class=\\"mono\\">8UyvxCoVXoVaftWzp7j9yo2sGL2HnHTFDV4capenyFaf</code>) will be replaced by the new SPL token, whose address will be published when it is created. Separately, 200,000,000 BOSA had been issued on BNB Chain, at an address that no longer exists.',
        'es': '<b>Un solo activo, en tres redes.</b> BOSA es el coin nativo de la Coinbosa Chain, cadena de referencia del proyecto. También estará disponible en Solana, como nuevo token SPL (<strong class=\\"a-completer\\">dirección del token por publicar</strong>), y en BNB Smart Chain, como token BEP-20 (<strong class=\\"a-completer\\">dirección del contrato por publicar</strong>). El usuario elige la red en la que deposita y retira sus BOSA; las plataformas de intercambio que listen BOSA ofrecerán las tres redes, empezando por Bite Fast. La oferta se publica red por red, en la tabla siguiente: la oferta total de BOSA es la suma de las tres redes. El token SPL creado en 2022 (mint <code class=\\"mono\\">8UyvxCoVXoVaftWzp7j9yo2sGL2HnHTFDV4capenyFaf</code>) será sustituido por el nuevo token SPL, cuya dirección se publicará en el momento de su creación. Por otra parte, se habían emitido 200\xa0000\xa0000 BOSA en BNB Chain, en una dirección que ya no existe.',
        'pt': '<b>Um único ativo, em três redes.</b> BOSA é o coin nativo da Coinbosa Chain, blockchain de referência do projeto. Também estará disponível na Solana, como novo token SPL (<strong class=\\"a-completer\\">endereço do token a publicar</strong>), e na BNB Smart Chain, como token BEP-20 (<strong class=\\"a-completer\\">endereço do contrato a publicar</strong>). O usuário escolhe a rede em que deposita e saca os seus BOSA; as plataformas de negociação que listarem BOSA oferecerão as três redes, a começar pela Bite Fast. A oferta é publicada rede por rede, na tabela abaixo: a oferta total de BOSA é a soma das três redes. O token SPL criado em 2022 (mint <code class=\\"mono\\">8UyvxCoVXoVaftWzp7j9yo2sGL2HnHTFDV4capenyFaf</code>) será substituído pelo novo token SPL, cujo endereço será publicado na sua criação. Além disso, 200.000.000 BOSA tinham sido emitidos na BNB Chain, em um endereço que não existe mais.',
        'zh': '<b>同一资产，跨三个网络。</b>BOSA 是本项目基准链 Coinbosa Chain 的原生币。它也将可在 Solana 上使用，形式为新的 SPL 代币（<strong class=\\"a-completer\\">代币地址待公布</strong>），并可在 BNB Smart Chain 上使用，形式为 BEP-20 代币（<strong class=\\"a-completer\\">合约地址待公布</strong>）。用户自行选择存入和提取 BOSA 所用的网络；上线 BOSA 的交易平台将提供这三个网络，首先是 Bite Fast。供应量按网络逐一公布，见下表：BOSA 的总供应量是三个网络供应量之和。创建于 2022 年的 SPL 代币（mint <code class=\\"mono\\">8UyvxCoVXoVaftWzp7j9yo2sGL2HnHTFDV4capenyFaf</code>）将由新的 SPL 代币取代，新代币的地址将在其创建时公布。另外，曾有 200,000,000 枚 BOSA 发行于 BNB Chain，其地址现已不存在。',
        'ar': '<b>أصل واحد على ثلاث شبكات.</b> BOSA هي العملة الأصلية لـ Coinbosa Chain، السلسلة المرجعية للمشروع. وستكون متاحة أيضاً على Solana في شكل رمز SPL جديد (<strong class=\\"a-completer\\">عنوان الرمز سيُنشر لاحقاً</strong>)، وعلى BNB Smart Chain في شكل رمز BEP-20 (<strong class=\\"a-completer\\">عنوان العقد سيُنشر لاحقاً</strong>). ويختار المستخدم الشبكة التي يودع عليها وحداته من BOSA ويسحبها منها؛ وستتيح منصّات التداول التي تُدرج BOSA الشبكات الثلاث، بدءاً بـ Bite Fast. ويُنشر العرض شبكةً شبكة في الجدول أدناه: فالعرض الإجمالي لـ BOSA هو مجموع الشبكات الثلاث. أما رمز SPL الذي أُنشئ في 2022 (mint <code class=\\"mono\\">8UyvxCoVXoVaftWzp7j9yo2sGL2HnHTFDV4capenyFaf</code>)، فسيحلّ محلّه رمز SPL الجديد، الذي سيُنشر عنوانه عند إنشائه. ومن جهة أخرى، كانت 200,000,000 BOSA قد أُصدرت على BNB Chain في عنوان لم يعد موجوداً.',
    },
    'Jeton SPL': {
        'en': 'SPL token',
        'es': 'Token SPL',
        'pt': 'Token SPL',
        'zh': 'SPL 代币',
        'ar': 'رمز SPL',
    },
    '700\xa0000\xa0000 BOSA prévus, à la création du jeton': {
        'en': '700,000,000 BOSA planned, when the token is created',
        'es': '700\xa0000\xa0000 BOSA previstos, al crearse el token',
        'pt': '700.000.000 BOSA previstos, na criação do token',
        'zh': '计划 700,000,000 BOSA，于代币创建时发行',
        'ar': '700,000,000 BOSA مقرَّرة عند إنشاء الرمز',
    },
    "La répartition officielle de l'offre native de BOSA, sur la Coinbosa Chain, telle qu'elle figure au livre blanc. Les volumes s'additionnent exactement à l'offre scellée au bloc de genèse. Sur Solana et sur BNB Smart Chain, la répartition sera publiée au déploiement.": {
        'en': 'The official breakdown of the native supply of BOSA, on Coinbosa Chain, as it appears in the whitepaper. The volumes add up exactly to the supply sealed in the genesis block. On Solana and on BNB Smart Chain, the breakdown will be published at deployment.',
        'es': 'El reparto oficial de la oferta nativa de BOSA, en la Coinbosa Chain, tal como figura en el libro blanco. Los volúmenes suman exactamente la oferta sellada en el bloque génesis. En Solana y en BNB Smart Chain, el reparto se publicará en el despliegue.',
        'pt': 'A distribuição oficial da oferta nativa de BOSA, na Coinbosa Chain, tal como consta no whitepaper. Os volumes somam exatamente a oferta selada no bloco genesis. Na Solana e na BNB Smart Chain, a distribuição será publicada na implantação.',
        'zh': 'BOSA 原生供应量在 Coinbosa Chain 上的官方分配，与白皮书所载一致。各项数量相加，正好等于封存于创世区块的供应量。在 Solana 和 BNB Smart Chain 上，分配将于部署时公布。',
        'ar': 'التوزيع الرسمي للعرض الأصلي لـ BOSA على Coinbosa Chain، كما يرد في الورقة البيضاء. وتُجمَع الأحجام لتساوي تماماً العرض المختوم في كتلة genesis. أما على Solana وعلى BNB Smart Chain، فسيُنشر التوزيع عند الإطلاق.',
    },
    "<b>Ces services comptent parmi les cas d'usage réels de l'écosystème.</b>\n        Le livre blanc cite, à ce titre, l'Academy, la chaîne et Omni IA, déjà\n        en production, ainsi que le VPN, en test.": {
        'en': "<b>These services are among the ecosystem's real-world use cases.</b> On that basis, the whitepaper cites the Academy, the chain and Omni AI, already in production, as well as the VPN, in testing.",
        'es': '<b>Estos servicios figuran entre los casos de uso reales del ecosistema.</b> El libro blanco cita, a este respecto, la Academy, la cadena y Omni IA, ya en producción, así como el VPN, en pruebas.',
        'pt': '<b>Esses serviços estão entre os casos de uso reais do ecossistema.</b> O whitepaper cita, a esse título, a Academy, a blockchain e o Omni IA, já em produção, assim como o VPN, em testes.',
        'zh': '<b>这些服务属于生态系统的实际用例。</b>白皮书为此列举了已经投入生产的 Academy、链与 Omni IA，以及处于测试中的 VPN。',
        'ar': '<b>هذه الخدمات من حالات الاستعمال الفعلية في المنظومة.</b> وتذكر الورقة البيضاء في هذا الباب Academy، والسلسلة، وOmni IA، القائمة في الإنتاج بالفعل، وكذلك VPN، قيد الاختبار.',
    },
    'En test': {
        'en': 'In testing',
        'es': 'En pruebas',
        'pt': 'Em testes',
        'zh': '测试中',
        'ar': 'قيد الاختبار',
    },
    'Réseau privé et confidentialité en ligne. En test.': {
        'en': 'A private network and online privacy. In testing.',
        'es': 'Red privada y privacidad en línea. En pruebas.',
        'pt': 'Rede privada e privacidade online. Em testes.',
        'zh': '私有网络与在线隐私。测试中。',
        'ar': 'شبكة خاصة وخصوصية على الإنترنت. قيد الاختبار.',
    },
    "Sur la Coinbosa Chain, l'offre native de BOSA est strictement fixée à 700\xa0000\xa0000 d'unités, scellées au bloc genesis\xa0; BOSA sera aussi disponible sur Solana et sur BNB Smart Chain. La répartition complète — développement, technique, recherche, équipe, liquidité, sécurité, audit, communauté — et l'offre de chaque réseau sont publiées sur la page Chaîne &amp; BOSA.": {
        'en': 'On Coinbosa Chain, the native supply of BOSA is strictly fixed at 700,000,000 units, sealed in the genesis block; BOSA will also be available on Solana and on BNB Smart Chain. The full breakdown — development, technical, research, team, liquidity, security, audit, community — and the supply of each network are published on the Chain &amp; BOSA page.',
        'es': 'En la Coinbosa Chain, la oferta nativa de BOSA está estrictamente fijada en 700\xa0000\xa0000 de unidades, selladas en el bloque génesis; BOSA también estará disponible en Solana y en BNB Smart Chain. El reparto completo —desarrollo, técnica, investigación, equipo, liquidez, seguridad, auditoría, comunidad— y la oferta de cada red se publican en la página Cadena &amp; BOSA.',
        'pt': 'Na Coinbosa Chain, a oferta nativa de BOSA está estritamente fixada em 700.000.000 de unidades, seladas no bloco genesis; o BOSA também estará disponível na Solana e na BNB Smart Chain. A distribuição completa — desenvolvimento, técnica, pesquisa, equipe, liquidez, segurança, auditoria, comunidade — e a oferta de cada rede estão publicadas na página Blockchain &amp; BOSA.',
        'zh': '在 Coinbosa Chain 上，BOSA 的原生供应量被严格固定为 700,000,000 个单位，并封存于创世区块；BOSA 也将可在 Solana 和 BNB Smart Chain 上使用。完整的分配——开发、技术、研究、团队、流动性、安全、审计、社区——以及各网络的供应量，公布在“链 &amp; BOSA”页面上。',
        'ar': 'على Coinbosa Chain، العرض الأصلي لـ BOSA مثبَّت تماماً عند 700,000,000 وحدة، مختومة في كتلة genesis؛ وستكون BOSA متاحة أيضاً على Solana وعلى BNB Smart Chain. والتوزيع الكامل — التطوير، والتقنية، والبحث، والفريق، والسيولة، والأمن، والتدقيق، والمجتمع — وعرض كل شبكة منشوران في صفحة السلسلة &amp; BOSA.',
    },
    "Sur la Coinbosa Chain, l'offre native de BOSA est fixée à 700\xa0000\xa0000 d'unités, réparties en treize postes, et aucune émission supplémentaire n'y sera jamais effectuée. BOSA sera aussi disponible sur Solana et sur BNB Smart Chain\xa0: l'offre est publiée réseau par réseau.": {
        'en': 'On Coinbosa Chain, the native supply of BOSA is fixed at 700,000,000 units, split across thirteen allocations, and no further issuance will ever take place there. BOSA will also be available on Solana and on BNB Smart Chain: the supply is published network by network.',
        'es': 'En la Coinbosa Chain, la oferta nativa de BOSA está fijada en 700\xa0000\xa0000 de unidades, repartidas en trece partidas, y nunca se realizará allí ninguna emisión adicional. BOSA también estará disponible en Solana y en BNB Smart Chain: la oferta se publica red por red.',
        'pt': 'Na Coinbosa Chain, a oferta nativa de BOSA está fixada em 700.000.000 de unidades, distribuídas em treze rubricas, e nenhuma emissão adicional jamais será realizada nela. O BOSA também estará disponível na Solana e na BNB Smart Chain: a oferta é publicada rede por rede.',
        'zh': '在 Coinbosa Chain 上，BOSA 的原生供应量固定为 700,000,000 个单位，分为十三个分配项，这条链上永远不会有任何增发。BOSA 也将可在 Solana 和 BNB Smart Chain 上使用：供应量按网络逐一公布。',
        'ar': 'على Coinbosa Chain، العرض الأصلي لـ BOSA مثبَّت عند 700,000,000 وحدة، موزَّعة على ثلاثة عشر بنداً، ولن يجري عليها أي إصدار إضافي أبداً. وستكون BOSA متاحة أيضاً على Solana وعلى BNB Smart Chain: ويُنشر العرض شبكةً شبكة.',
    },
    'Sur la Coinbosa Chain, l\'offre native du coin BOSA est fixée à <span class="mono tnum">700\xa0000\xa0000</span> unités\xa0: aucune émission supplémentaire n\'y sera jamais effectuée, l\'offre finale est scellée au bloc genesis. BOSA sera aussi disponible sur Solana et sur BNB Smart Chain.': {
        'en': 'On Coinbosa Chain, the native supply of the BOSA coin is fixed at <span class=\\"mono tnum\\">700,000,000</span> units: no further issuance will ever take place there, and the final supply is sealed in the genesis block. BOSA will also be available on Solana and on BNB Smart Chain.',
        'es': 'En la Coinbosa Chain, la oferta nativa del coin BOSA está fijada en <span class=\\"mono tnum\\">700\xa0000\xa0000</span> unidades: nunca se realizará allí ninguna emisión adicional, y la oferta final está sellada en el bloque génesis. BOSA también estará disponible en Solana y en BNB Smart Chain.',
        'pt': 'Na Coinbosa Chain, a oferta nativa do coin BOSA está fixada em <span class=\\"mono tnum\\">700.000.000</span> unidades: nenhuma emissão adicional jamais será realizada nela, e a oferta final está selada no bloco genesis. O BOSA também estará disponível na Solana e na BNB Smart Chain.',
        'zh': '在 Coinbosa Chain 上，原生币 BOSA 的原生供应量固定为 <span class=\\"mono tnum\\">700,000,000</span> 个单位：这条链上永远不会有任何增发，最终供应量封存于创世区块。BOSA 也将可在 Solana 和 BNB Smart Chain 上使用。',
        'ar': 'على Coinbosa Chain، العرض الأصلي لعملة BOSA مثبَّت عند <span class=\\"mono tnum\\">700,000,000</span> وحدة: ولن يجري عليها أي إصدار إضافي أبداً، فالعرض النهائي مختوم في كتلة genesis. وستكون BOSA متاحة أيضاً على Solana وعلى BNB Smart Chain.',
    },
    # <<< 2026-12-14
    "Language": {"en": "Language", "es": "Idioma", "pt": "Idioma",
                 "ar": "اللغة", "zh": "语言"},
    "À propos": {"en": "About", "es": "Acerca de", "pt": "Sobre",
                 "ar": "من نحن", "zh": "关于"},
    "Chaîne &amp; BOSA": {"en": "Chain &amp; BOSA", "es": "Cadena y BOSA",
                          "pt": "Blockchain e BOSA", "ar": "السلسلة &amp; BOSA",
                          "zh": "链与 BOSA"},
    "Développeurs": {"en": "Developers", "es": "Desarrolladores",
                     "pt": "Desenvolvedores", "ar": "المطوّرون", "zh": "开发者"},
    "Rejoindre": {"en": "Join", "es": "Unirse", "pt": "Participar",
                  "ar": "انضم", "zh": "加入"},
    # Fiche du reseau, fabriquee par app.js. Chaque valeur reprend le terme que
    # la traductrice de la langue a DEJA employe ailleurs dans son fichier :
    #   « Machine virtuelle » -> Virtual machine / 虚拟机 ;
    #   « Compatible EVM »    -> EVM-compatible / 兼容 EVM ;
    #   « BRC20 · compatible ERC-20 » -> BRC20 (ERC-20 compatible) / BRC20（兼容 ERC-20）.
    "Machine": {"en": "Virtual machine", "es": "Máquina virtual",
                "pt": "Máquina virtual", "ar": "الآلة الافتراضية", "zh": "虚拟机"},
    "Compatible EVM": {"en": "EVM-compatible", "es": "Compatible con EVM",
                       "pt": "Compatível com EVM", "ar": "متوافق مع EVM",
                       "zh": "兼容 EVM"},
    "18 décimales": {"en": "18 decimals", "es": "18 decimales",
                     "pt": "18 casas decimais", "ar": "18 خانة عشرية",
                     "zh": "18 位小数"},
    "BRC20 · compatible ERC-20": {
        "en": "BRC20 · ERC-20 compatible", "es": "BRC20 · compatible con ERC-20",
        "pt": "BRC20 · compatível com ERC-20", "ar": "BRC20 · متوافق مع ERC-20",
        "zh": "BRC20 · 兼容 ERC-20"},
}


def cles_de(txt):
    """Rend {cle: valeur} en respectant l'échappement des guillemets."""
    d = {}
    for m in re.finditer(r'^\s*"([^"]+)"\s*:\s*"((?:[^"\\]|\\.)*)"\s*,?\s*$',
                         txt, re.M):
        d[m.group(1)] = m.group(2)
    return d


def main():
    ecrire = "--ecrire" in sys.argv
    fr = json.loads((ASSETS / "i18n-fr.json").read_text(encoding="utf-8"))
    # texte français -> liste de clés qui le portent
    par_texte = {}
    for k, v in fr.items():
        par_texte.setdefault(v.strip(), []).append(k)

    souci = 0
    for f in sorted(ASSETS.glob("i18n-*.js")):
        code = f.stem.split("-")[-1]
        txt = f.read_text(encoding="utf-8")
        trad = cles_de(txt)
        if not trad:
            print(f"  {f.name} : illisible, ignoré")
            souci += 1
            continue

        retirees = [k for k in trad if k not in fr]
        ajoutees, orphelines = {}, []
        for k in fr:
            if k in trad:
                continue
            # On cherche une clé déjà traduite qui porte EXACTEMENT le même
            # texte français : sa traduction est la bonne, par construction.
            jumelles = [j for j in par_texte.get(fr[k].strip(), [])
                        if j != k and j in trad]
            if jumelles:
                ajoutees[k] = trad[jumelles[0]]
            elif fr[k].strip() in SECOURS and code in SECOURS[fr[k].strip()]:
                ajoutees[k] = SECOURS[fr[k].strip()][code]
            else:
                orphelines.append(k)

        print(f"  {f.name:14} retirées {len(retirees):3} | "
              f"reprises {len(ajoutees):3} | NON RÉSOLUES {len(orphelines):3}")
        for o in orphelines:
            print(f"        · {o}  =>  {fr[o][:60]}")
            souci += 1

        if ecrire:
            for k in retirees:
                trad.pop(k, None)
            trad.update(ajoutees)
            corps = ",\n".join(f' "{k}": "{trad[k]}"' for k in sorted(fr) if k in trad)
            entete = txt.split("window.__I18N")[0].rstrip()
            f.write_text(
                f"{entete}\nwindow.__I18N = window.__I18N || {{}};\n"
                f"window.__I18N.{code} = {{\n{corps}\n}};\n", encoding="utf-8")

    if not ecrire:
        print("\n  RAPPORT SEULEMENT — rien n'a été écrit.")
    return 1 if souci else 0


if __name__ == "__main__":
    sys.exit(main())
