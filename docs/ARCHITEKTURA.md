# Sync OtuTom – architektura

Popisuje, jak se zařízení poznají, najdou, spojí a pošlou si soubor.
Co ještě není ověřené, je v oddílu 9.

## 1. Části
| Balíček | Úkol |
|---|---|
| `internal/identity` | klíč zařízení, certifikát, ID |
| `internal/netpath` | druh adresy (LAN, Tailscale, jiná), přepínače, rozhraní |
| `internal/discovery` | hledání zařízení |
| `internal/pairing` | kód a QR |
| `internal/wire` | rámce protokolu |
| `internal/node` | spojení, přepínání cest, přenos, stav |
| `internal/folder` | synchronizace jedné složky: index, porovnání, konflikty, archiv, pojistky |
| `internal/api` | místní rozhraní a stránka |
| `cmd/sync-otutom` | program pro Windows a Linux |
| `mobile` | vazba pro Android (gomobile) |

Rozhraní a výběr sítě dodává `Platform`: na počítačích ze systému, na Androidu z Kotlinu, protože od Androidu 11
nesmí aplikace číst rozhraní přes netlink a `net.Interfaces()` v Go tam selže.

## 2. Totožnost
- Klíč ECDSA P-256 vznikne při prvním spuštění, soukromý klíč neopouští zařízení (soubor s právy 0600).
- **ID = SHA-256 veřejného klíče (SPKI).** IP, port ani název totožnost netvoří. Dvě adresy se stejným ID jsou jedno zařízení.
- Certifikát je podepsaný sám sebou a slouží jen jako obal klíče.

## 3. Spojení
- TCP port 28480, TLS 1.3, certifikát předkládají obě strany a obě počítají ID druhé strany z klíče.
- Známé ID: běžné spojení. Neznámé ID: povolené jsou jen zprávy párování, a jen když na zařízení běží párování.
- Volající předem ví, které ID čeká. Jiné ID na adrese = chyba „na adrese odpovídá jiné zařízení“, nic se nepošle a tip se zahodí.
- Rámec: 4 B délka, 1 B druh, obsah. Řízení je JSON, data jsou binární. Nejvyšší délka je omezená.

### Druhy cest
1. **LAN:** adresa leží v přímo připojené síti netunelového rozhraní, nebo je link-local IPv6.
2. **Tailscale:** 100.64.0.0/10 nebo fd7a:115c:a1e0::/48 a neplatí bod 1.
3. **Jiná:** nepoužije se. Soukromá adresa mimo připojenou síť totiž může vést třeba přes podsíť Tailscale ven.

Mobilní rozhraní se nikdy nepočítá jako LAN. Soket pro LAN se připne na rozhraní (Linux `SO_BINDTODEVICE`, Windows
`IP_UNICAST_IF`, Android `Network.bindSocket`), aby ho nepohltila VPN.

**Příchozí spojení:** na Linuxu se poslouchá i na každé místní adrese IPv4 zvlášť, soketem připnutým na její rozhraní (samotné připnutí bez adresy nestačilo).
MPTCP je vypnuté, jeho podspojení by mohla jít mimo povolenou cestu. Jinak systém odpoví
podle tabulky tras, a když VPN pohltí i místní síť, odejde odpověď do ní a spojení nevznikne. Našla to zkouška `testy/sit.py`.

**Spojení z 127.0.0.1** se počítá jako Tailscale, ne jako LAN. Našla to zkouška 24. 12.: v telefonu běží i Debian s vlastním Tailscalem bez tunelu
a ten příchozí spojení předává přes loopback. Verze 3e0fa6c je brala jako LAN, takže obešla přepínače i pojistku mobilních dat.

### Přepínače
Předvolby na hlavní obrazovce: **Doma** = vše zapnuto, **Cesty** = jen LAN a hotspot.

Platí pro odchozí i přijatá spojení. Po vypnutí se nevyhovující spojení ihned zavřou.

| LAN | Tailscale | Internet | Povolené cesty |
|---|---|---|---|
| ano | – | – | LAN |
| – | ano | ano | Tailscale |
| – | ano | ne | Tailscale jen s prokázanou přímou adresou v místní síti (`CurAddr` z `tailscale status --json`), jinak čekat |

**Internet rozhoduje uživatel** (`internal/node/internet.go`): žádná pojistka podle mobilních dat ani roamingu. Zařízení se ptá aplikace
na bráně a na 2. a 3. skoku cesty (`netpath.Hop`, paket s malým TTL na 192.0.2.1, ICMP odpověď čte bez práv správce) a ta vrátí podepsaný
pokyn. Zákaz platí od kohokoli na cestě, zruší ho jen jeho autor (podpis a rostoucí čas), jiná cesta, nebo 12 h bez potvrzení. Ptá se každých
20 s, což drží průchod routerem, takže změnu hotspot pošle hned i za něj. U nové sítě se Tailscale nenavazuje, dokud zjišťování neskončí (do 2,5 s).
Hotspot za routerem se počítá jako LAN. Odpověď musí odejít z portu dotazu a po rozhraní tazatele (`ReplyExtra`), jinak neprojde NAT nebo ji vezme VPN.
Přímá místní cesta Tailscalu se kontroluje po 3 s. Přejde-li na jinou, může tak krátce poslat data mimo místní síť.

### Stavy zařízení
`nenalezeno → zkouším → spojeno → (ztraceno) → zkouším`

- Pokus začne hned při: změně sítě, probuzení, nalezení adresy, změně přepínače, ručním pokynu. Jinak po 2, 4, 8… nejvýš 30 s.
- Všechny povolené adresy se zkoušejí souběžně, Tailscale o 300 ms později, takže při shodě vyhraje LAN.
- Spojení může navázat kterákoli strana. Může jich být víc: **každá strana posílá po nejlepším a přijímá ze všech.**
  Není tedy třeba se dohadovat, které platí. Přebytečná po 10 s zavře zařízení s nižším ID.
- Při spojení po Tailscale se LAN zkouší dál. Po přechodu se neukončené bloky vyžádají znovu.
- Živost: ping po 5 s, bez jakéhokoli příjmu 15 s se spojení zavře a naváže.

## 4. Hledání
Souběžně, při změně sítě ihned, potom šetrně (po 30 s bez spojení, jinak po 5 min):
1. mDNS oznámení `_sync-otutom._tcp.local` (224.0.0.251:5353),
2. broadcast na UDP 28480 na každém rozhraní LAN,
3. poslední známé adresy,
4. **brána sítě** (u klienta hotspotu vysílající zařízení) přes UDP i přímo TCP,
5. dotaz UDP postupně na celou místní /24, nejvýš jednou za změnu sítě a na pokyn,
6. ruční adresa nebo QR, `tailscale status --json` na počítačích.

Nalezená adresa je jen **tip**, dokud na ní TLS neprokáže ID. Zpráva obsahuje ID, název a port, nic tajného.

### Adresy zařízení
Seznam `{adresa, port, zdroj, preferovaná, naposledy ověřená, poslední chyba}`. Zdroje: ruční, příchozí spojení, hledání,
Tailscale, MagicDNS, oznámená druhou stranou. Oznámená vlastní adresa Tailscale je jen tip, u sdíleného zařízení nemusí platit.
Preferovaná se zkouší první v rámci svého druhu, nepřebíjí přednost LAN.

## 5. Párování
1. Jedno zařízení zobrazí kód: 6 znaků z 31 (bez 0/O, 1/I/L), platí 5 minut, jednou, nejvýš 3 pokusy.
2. Druhé ho zadá. Obě strany provedou **CPace** (výměna klíče ověřená heslem) s oběma ID v kontextu.
3. Potvrdí si klíč HMAC. Teprve pak si uloží ID toho druhého.

CPace místo HMAC z kódu (tak to má OtuTom Share): kdo se vloží mezi zařízení, může zkusit jeden kód na jeden pokus,
z odposlechu ho nedopočítá. **QR** nese totéž: ID, adresy a kód. ID se navíc porovná už při TLS.

Obsah QR začíná `SYNCOTUTOM:` a nemění se, ať si rozumí staré i nové verze. Foťák telefonu ho bere jako odkaz a otevře aplikaci,
která se k tomu schématu hlásí (Android rozlišuje velikost písmen, proto je v manifestu obojí). Odkaz může poslat i cizí stránka,
takže se před spárováním vždy ptá. Webová správa běží na HTTP a tam prohlížeč živou kameru nepustí: kód se vyfotí, stránka snímek zmenší
a zařízení ho přečte samo (`pairing/photo.go`, `/api/qr`). Páruje se to zařízení, které se právě ovládá; odkaz z foťáku vždy tenhle telefon.

## 6. Přenos souboru (etapa 1)
1. Odesílatel pošle nabídku: číslo, název, velikost, otisk SHA-256 každého bloku 1 MiB.
2. Příjemce ověří, co už má v dočasném souboru, a vyžádá si chybějící bloky.
3. Každý blok po přijetí ověří a zapíše. Po posledním `fsync` a přejmenování bez přepsání (při shodě názvu přidá číslo).
4. Po výpadku nebo změně cesty se nabídka pošle znovu a pokračuje se chybějícími bloky.

Název souboru se bere jen jako poslední část cesty, znaky zakázané ve Windows se nahradí. Cíl je jen složka přijatých souborů.

## 7. Místní rozhraní
127.0.0.1 na náhodném portu, token v hlavičce, kontrola `Host` a `Origin`. Stejná stránka na počítači i ve WebView.
Diagnostika: rozhraní a jejich druh, brána, co se kde zkusilo, čas a výsledek lidsky, uložení logu.

| Příznak | Hláška |
|---|---|
| brána odpovídá, zařízení v /24 ne | Hotspot nepouští zařízení k sobě |
| připnutí na Wi-Fi selže nebo EPERM při běžící VPN | VPN blokuje místní síť |
| EPERM bez VPN | Chybí oprávnění k místní síti |
| odmítnuté spojení | Na adrese aplikace neběží |

**Logy** (`internal/node/log.go`): průběžný log je v soukromé složce aplikace. Do `<Kam>/Sync OtuTom/<Zařízení> RRRR-MM-DD.log.txt`, výchozí Kam je
`Quick Share/Logy` ve stažených souborech, se jen připisuje, nejvýš jednou za 30 minut a jen když něco přibylo. Po chybě do 5 minut, po pádu při dalším startu.
Kolik už tam je, si aplikace pamatuje v `odeslano.json`. Nechává se posledních 7 dnů, kdy aplikace na zařízení běžela, nejvýš 2 MB na den.
Zapisuje samostatné vlákno, takže nedostupná síťová složka nic nezdrží. „Poslat log“ předá log druhému zařízení.

**Složky `Log`, `Logy`, `Logs`** (`internal/folder/logs.go`): soubory v nich se posílají až po ostatních, společně jednou za 30 minut, ne přes Bluetooth.
Přepsaná podoba nejde do koše, smazaný log v něm zůstane 3 dny (na serveru po dobu nastavenou složce). Skrytých složek, třeba `.git/logs`, se to netýká.
Hotové přenosy samotných logů se nezapisují do logu, jinak by si je zařízení posílala dokola.

Hláška je nejpravděpodobnější příčina, proto se vždy ukáže i původní chyba.

## 8. Android
- **Wi-Fi bez internetu:** `requestNetwork` s `TRANSPORT_WIFI` a odebraným `NET_CAPABILITY_INTERNET`, `NOT_VPN` zůstává. Oprávnění `CHANGE_NETWORK_STATE`.
- **Telefon vysílá hotspot:** síť přes callback vidět nemusí. Adresy se berou z `NetworkInterface`, poslouchá se na všech rozhraních, soket se nepřipíná.
- **Služba:** `connectedDevice` (předpoklad `CHANGE_NETWORK_STATE`). V dokumentaci nemá časový limit a není mezi typy zakázanými po startu telefonu.
  `dataSync` má 6 h za 24 h, proto ne.
- **Cílové API 36.** `ACCESS_LOCAL_NETWORK` se vynucuje až od cíle 37; je ve skupině Zařízení v okolí a pokrývá i příchozí TCP a nativní sokety.
  Přechod na 37 až po zkoušce.
- `Network.bindSocket` vyžaduje nepřipojený soket.

## 9. Zjištěno na telefonu (24. 12. 2026, Android 14 a 17, Samsung)
1. **Se zapnutým Tailscalem připnutí na Wi-Fi neprojde** (`EPERM`) v Androidu 14 ani 17. Nepřipnutý soket jde správně po Wi-Fi, dokud trasy VPN místní síť nepokrývají.
2. Na jednom telefonu (Android 14) VPN místní síť pokrývá nebo se její trasy nedají zjistit: sám spojení nenaváže, **příchozí ale přijme**. Stačí tedy druhá strana.
3. Vysílač hotspotu svou síť v `NetworkInterface` vidí (`swlan0`, `ap_br_swlan0`) a hledání funguje oběma směry i se zapnutým Tailscalem.
4. Zbývá ověřit: oba telefony s VPN přes vše, „Blokovat připojení bez VPN“, `ACCESS_LOCAL_NETWORK` při cíli 37, zhasnutý displej přes noc.

## 10. Zkoušky
- Jednotkové a dvě až tři zařízení v jednom procesu: místně na Serveru i v Actions.
- Jmenné prostory sítě: jen v Actions, na Serveru je bez sudo nepovoluje AppArmor. Bez internetu, bez multicastu, změna adresy,
  výchozí trasa přes tun, jedno zařízení na dvou adresách.

## 11. Synchronizace složek (etapa 2)
Balíček `internal/folder` nezná síť, jen rozhraní `Net` (pošli zprávu, vyžádej blok). Zkoušky ho proto spouštějí bez sítě a s pády kdekoli.

### Index
- Jeden soubor bbolt na složku v soukromé složce aplikace, ne v synchronizované (ta může být na kartě nebo přes FUSE).
- Záznam: cesta, druh (soubor, složka, smazáno), velikost, čas a autor změny, otisky bloků, **verze** a pořadové číslo změny.
- **Verze** je vektor `replika -> počítadlo`. Replika je náhodné číslo vzniklé s indexem, ne ID zařízení: kdo index ztratí, začne jako nová replika,
  jeho soubory jsou „souběžné“ a jen se slučují. Počítadlo je pořadové číslo změny (aspoň čas v µs), takže se nikdy nepoužije dvakrát.
- Čas a velikost na disku se drží zvlášť od času změny. Souborový systém, který čas zaokrouhlí nebo neuloží, tak nevyrábí falešné změny.

### Výměna
- Příjemce si říká o změny od posledního čísla, které má uložené (`fsub`), dostane dávku (`fidx`) a řekne si o další. Ztracená zpráva nevadí, dotaz se zopakuje.
  Nová změna se jen oznámí (`fnew`). Jiná replika nebo číslo mimo rozsah = celý index znovu.
- Ukládají se jen cizí záznamy, které **nejsou** překonané místním. Místní verze jen roste, takže zahozený záznam už nikdy potřeba nebude.
- Data: `fget` (cesta, otisk obsahu, blok) a rámec bloku. Odesílatel nedrží stav. Každý blok se ověří.

### Rozhodnutí o cestě
| Vztah verzí | Co se stane |
|---|---|
| cizí je starší nebo stejná | nic |
| stejný obsah | verze se sloučí, data se nepřenáší |
| cizí je novější | převezme se, stará verze jde do archivu |
| souběžné | vyhraje složka > soubor > smazání, pak novější čas, pak otisk |

U souběžné změny jedná **jen zařízení, které drží poražený obsah**: udělá z něj konfliktní kopii, převezme vítěze a zvýší své počítadlo. Vítěz nesmí
verze sloučit sám, jeho záznam by pak poraženému vypadal jako obyčejná novější verze a konfliktní kopie by nevznikla.
Sloučení bez zvýšení je dovolené jen u stejného obsahu, díky tomu stejná verze vždy znamená stejný obsah.

### Zápis na disk
1. Obsah do `.sync-otutom/tmp/<otisk>.part`, ověřit, `fsync`. Přerušený přenos naváže. Je-li stejný obsah už ve složce, zkopíruje se místně;
   má-li se původní soubor smazat, jen se přejmenuje (přesun složky nic nepřenáší a neplní archiv).
2. Pod zámkem cesty: rozhodnout znovu, ověřit, že soubor na disku odpovídá indexu (jinak ho nejdřív porovnat), starý přesunout do archivu nebo konfliktní
   kopie, nový přejmenovat na místo, `fsync` složky, zapsat index.
3. Pád kdekoli uprostřed je bezpečný bez žurnálu: chybějící soubor je pro další porovnání smazání **souběžné** s novou verzí, a ta nad smazáním vyhrává.

### Překrývající se složky
Synchronizovat jde i podsložku složky, která se už synchronizuje, třeba s jiným zařízením (`internal/folder/near.go`). Každá má vlastní index a archiv, protokol
se nemění. Zámky cest mají společné podle skutečného místa na disku a verze patří souboru, ne složce: kdo najde na disku podobu, kterou zná druhá složka, převezme
i její verzi a neohlásí ji jako vlastní změnu. Bez toho by u zařízení, která mají obě, vznikaly konfliktní kopie a vracely se smazané soubory. Pojistka proti
hromadnému mazání se na smazání z jiného zařízení neptá podruhé. Zakázané zůstává jen úplně stejné místo dvakrát.

Všechny cesty jdou přes `os.Root`, takže ani odkaz uvnitř složky nevede ven. Symbolické odkazy se nesynchronizují.

### Co se synchronizuje
Všechny podsložky a soubory, viditelné i skryté (tečkové názvy, příznak „skrytý“ ve Windows, `desktop.ini`, `Thumbs.db`, `.thumbnails`, koš Androidu `.trashed-*`,
rozpracované `*.part`) i prázdné složky. Vždy se vynechá jen `.sync-otutom*`, provozní soubory Resilia a Syncthingu (`.sync`, `*.!sync`, `.stfolder`, …; kopie jinde
by je rozbila) a `$RECYCLE.BIN` se `System Volume Information`. Další výjimky jen podle uživatele. Odkazy a podsložky, do kterých systém aplikaci nepustí, se vypíšou jako potíž.
Příznak „skrytý“ se při nahrazení souboru novou verzí zachová, na druhé zařízení se nepřenáší.

### Pojistky
- V kořeni je `.sync-otutom/slozka-<replika>.json` s číslem složky a repliky. Chybí-li (odpojená karta, prázdný bod připojení), složka stojí. Jen cizí značka = nový index, jen slučování.
  Každá replika má vlastní soubor: Resilio nebo Syncthing nad stejnou složkou kopíruje i `.sync-otutom` a společnou `slozka.json` (verze do 25. 12. 2026) si zařízení navzájem přepisovala.
- Zmizí-li najednou aspoň 10 souborů a zároveň čtvrtina složky, nebo aspoň 1000 souborů, složka se zastaví a zeptá se: smazat i jinde, nebo obnovit.
- Nečitelná složka neznamená smazaný obsah.
- Složka smazaná jinde, ve které je tady ještě něco nesynchronizovaného, se obnoví i tam.
- Archiv `.sync-otutom/archiv/<den>/…`, výchozí 30 dní.
- Odkládání do archivu se napřed zapíše do indexu (`stranou`) a po přesunu ověří. Co někdo přepsal těsně před přesunem, vrátí se jako konfliktní kopie,
  po pádu programu hned při dalším otevření složky.
- Názvy lišící se jen velikostí písmen a názvy zakázané ve Windows se na takovém systému nepřevezmou a ukážou se jako potíž, nic se nepřepíše.

### Režimy
Obousměrně; jen odesílat (cizí změny se neprovádějí); jen přijímat (místní změny se nehlásí, při cizí změně téhož souboru z nich je konfliktní kopie).

### Poznání změny
Soubor se znovu čte, jen když nesedí velikost, čas změny obsahu nebo (Linux, Android) systémový čas změny. Díky tomu se pozná i prohození dvou stejně
velkých souborů se stejným časem. Ve Windows Go systémový čas bez otevření souboru nevydá, tam rozhoduje velikost a čas změny obsahu.

**Kdy se porovnává.** Index je snímek složky (názvy, velikosti, časy, otisky) a zůstává na disku i po aktualizaci. Po startu se proto projde jen výpis disku proti indexu a čtou se
jen soubory, které nesedí; zařízení si pošlou jen záznamy od posledního známého čísla. Za běhu hlásí změny systém. Celý výpis se opakuje po 10 minutách, a dokud hlídání nic nepropáslo,
rozestup roste až na hodinu.

**První porovnání velkých složek** (`turn.go`). Čte se celý obsah. Složky na jednom disku se při něm střídají po 5 s, čte vždy jen jedna: na točivém disku tři naráz zvládly dohromady asi 15 MB/s
(27. 12. 2026). Běžné změny na řadu nečekají. Nabídky ostatních zařízení se během porovnávání procházejí nejvýš jednou za minutu; dřív po každém zápisu do indexu, u 40 tisíc souborů skoro vteřina procesoru každé 2 s.
Soubory se stejným obsahem (hlavně prázdné) se stahují jednou, ale zařazují souběžně, jakmile obsah v zařízení je; dřív šly po jednom a kvůli každému se prošly všechny nabídky.

**Živé soubory** (`hot.go`). Log, do kterého se pořád píše, se dřív posílal po každém řádku celý a každá verze skončila v koši (26. 12. 2026: 192 MB za 10 minut). První tři změny jdou hned,
další po minutě klidu, nejpozději po 30 s, 1, 2, 5 a pak 10 minutách. Když na změnu čeká stahování nebo druhé zařízení, porovná se hned (`Folder.must`).
Nová verze souboru se skládá z bloků té předchozí, ze sítě jde jen to, co se změnilo; log „hotovo“ uvádí obojí.

## 12. Omezení, instalace a běh na pozadí (etapa 3)
- Složky jdou pozastavit všechny najednou, pustit jen při nabíjení nebo jen ve vybraných sítích (podle adres, název Wi-Fi by chtěl na Androidu oprávnění k poloze).
  Omezení platí jen pro složky, ručně poslané soubory jdou vždy.
- **Windows:** stažený program se zkopíruje do `%LOCALAPPDATA%\Programs\Sync OtuTom`, běžící verzi ukončí přes místní rozhraní (`/api/quit`), vymění ji a pustí se odtud.
  Stálá cesta znamená, že se brána firewall ptá jen jednou. Spouštění po přihlášení je v `HKCU\…\Run`, ikona u hodin přes `Shell_NotifyIcon`.
  Verze do 24. 12. 2026 `/api/quit` neznají, uživatel je musí zavřít sám; program ho o to požádá.
  Odebrání (`-odinstalovat`) je v seznamu aplikací Windows (`HKCU\…\Uninstall`): smaže program, zástupce a spouštění; nastavení, složky a přijaté soubory zůstanou.
- **Ovládání z jiných zařízení** (`internal/api/access.go`): vypnuto, dokud uživatel nezadá heslo (aspoň 10 znaků) v Nastavení nebo přes `-pristup`. Pak se na portu 28482 otevře stejná stránka
  pro Tailscale a na přání i pro místní síť; ostatní adresy dostanou 403. Heslo je na disku jen jako otisk Argon2id. Prohlížeč po přihlášení drží vlastní náhodný klíč v cookie
  (HttpOnly, SameSite=Strict, 400 dní, používáním se prodlužuje), na disku je jen jeho otisk. Od pátého špatného pokusu z jedné adresy se čeká 30 s až hodinu. Nové heslo odhlásí všechny.
  Ukončit aplikaci nebo vypnout přístup zvenčí nejde. Spojení je HTTP: přes Tailscale ho šifruje Tailscale, v místní síti šifrované není.
- **Ovládání jiného zařízení z aplikace** (`internal/node/far.go`, `internal/api/far.go`): aplikace si uloží adresu a heslo, přihlásí se na port 28482 jako prohlížeč a příkazy stránky předává přes
  `/api/far/<id>/…`. Heslo i přihlašovací klíč jsou na disku zašifrované a svázané s adresou. Jen místní síť a Tailscale, bez přesměrování. Odmítnuté heslo se 15 minut znovu nezkouší, stránka se totiž ptá každou vteřinu.
  Kdo je sám přihlášený zvenčí, uložená zařízení nevidí a použít je nemůže.
- **Windows bez přihlášení** (`boot_windows.go`): úloha Plánovače se spouští se systémem pod účtem uživatele (S4U, bez uloženého hesla) a běží dál i po odhlášení. V ní je hlídač
  (`-sluzba hlidat`), který drží jádro (`-jadro`), po pádu ho pustí znovu a po výměně programu hned. Ikona u hodin (`-ikona`) je samostatný proces po přihlášení, s jádrem mluví přes místní rozhraní.
  Správce je potřeba jednou, k zápisu úlohy a pravidla brány firewall (jen soukromé rozsahy a Tailscale). Když se jádro v úloze nespustí, úloha se zase smaže a vše zůstane po staru.
  Zda běžet bez přihlášení, říká soubor `pri-startu` v nastavení; vypnutí ho jen přepíše, správce nechce. Potíže hlídač píše do `spousteni.log` tamtéž.
  Uživatelův klíč DPAPI bez přihlášení není, klíč k heslům se proto přebalí klíčem počítače a před ostatními ho chrání práva složky s nastavením. Síťové disky připojené písmenem úloha nevidí.
- **Linux:** služba `systemd --user`, rozhraní v prohlížeči na pevném místním portu 28481. Instalace i první spuštění po aktualizaci zapnou běh bez přihlášení (`loginctl enable-linger`);
  ten platí pro všechny služby uživatele, proto ho aplikace vypne, jen když ho sama zapnula.

## 13. Servery bez aplikace (etapa 5, 25. 12. 2026)
Server je propojení **jedné složky na jednom zařízení** s adresářem na serveru: SFTP, WebDAV, SMB, FTPS, FTP. Změny z něj zapíše jako běžnou místní změnu,
rovnou do indexu složky, a ten je rozešle ostatním zařízením. Protokol mezi zařízeními se nemění. Stačí, když server obsluhuje jedno zařízení; rozhraní to má napsat.

### Porovnání tří stavů
Vlastní bolt soubor drží pro každou cestu `base`: otisk obsahu (`Entry.key`), který byl naposledy na obou stranách, a velikost, čas a případně ETag ze serveru.
Místní stav se bere z indexu složky (nic se znovu nečte), vzdálený z výpisu.

| místně proti base | na serveru proti base | co se stane |
|---|---|---|
| stejné | změněno / nové | stáhnout do `.sync-otutom/tmp`, ověřit velikost, pod zámkem cesty ověřit, že se místní soubor nezměnil, starý do archivu, nový na místo, zapsat do indexu (vše pod zámkem cesty) |
| změněno / nové | stejné | nahrát pod dočasným názvem, ověřit velikost, starý na serveru přejmenovat do `.sync-otutom/archiv/<den>/<čas>-<náhoda>/`, nový přejmenovat na místo |
| stejné | chybí | místní do archivu (s pojistkou) |
| chybí | stejné | na serveru přejmenovat do archivu (s pojistkou) |
| změněno | změněno | stejný obsah → jen zapsat base; jinak vyhraje novější čas, poražený dostane konfliktní název a zůstane na obou stranách |
| změněno / chybí | chybí / změněno | změna vyhrává nad smazáním |
| je | je, bez base | první spojení: slučování jako u změny na obou stranách, nikdy mazání |

- Server neumí „přejmenuj, jen když se to nezměnilo“. Po odložení do archivu se proto soubor znovu zkontroluje; když ho mezitím někdo přepsal, vrátí se na místo.
- Výpis musí ukázat i skrytou složku se značkou, jinak se synchronizace zastaví: skryté soubory by vypadaly jako smazané.
- Adresář na serveru se založí jen při přidání serveru, nikdy později (mohl by chybět kvůli odpojenému disku).
- Mazání jen po **úplném** a bezchybném výpisu a jen když je v kořeni na serveru značka `.sync-otutom/slozka.json` s číslem složky (chrání před prázdným připojeným diskem).
- Pojistka proti hromadnému mazání má stejné meze jako u složky (`guardFiles`, `guardMany`) pro oba směry.
- Vynechávání stejné jako u složky: skryté soubory se synchronizují.
- Nastavení složky „Jen přijímat“ znamená, že na server se jen nahrává: cizí změny do ní nepatří odnikud.
- Přerušené stahování i nahrávání začíná znovu od začátku souboru; rozdělané kusy jsou `.part` v pracovní složce a uklidí se.
- Server s hrubým časem (starý FTP, jen minuty) dostane u čerstvých souborů base s neplatným časem, takže se příště porovnají znovu.
- Server, který neumí nastavit čas, nevadí: po nahrání se do base uloží to, co vrátí výpis.
- Server bez rozlišení velikosti písmen (`server_case.go`): foto → Foto se před srovnáním najde jako dvojice a na druhé straně se jen přejmenuje.
  Na serveru to jde přes archiv a zápis v `stranou`, takže výpadek uprostřed nevypadá jako smazání. Smazání uvnitř složky se provedou dřív než její přejmenování.

- **Mez:** server hlásí jen velikost a čas (WebDAV někdy i ETag). Když někdo mezi dvěma výpisy na místo souboru přejmenuje jiný se stejnou velikostí i časem,
  záměna se nepozná. Změní-li se zároveň místní verze, nahraje se přes něj a cizí obsah zůstane jen v archivu na serveru (náhodné zkoušky, semínko 1199).
- SMB: `third_party/go-smb2` je kopie knihovny s jedinou změnou, přejmenování na serveru nikdy nepřepíše existující soubor (původní to dělala bez možnosti volby).

### Rozvržení kódu
- `internal/remote`: rozhraní `FS` (List, Open, Put, Rename, Remove, Mkdir, Stat, Close) a po jednom souboru na protokol. Každý bere cizí `Dial(ctx, adresa)`.
- `internal/folder/server.go`: porovnání a provedení, využije `lock`, `toArchive`, `free`, `conflictName`, `ignored`.
- `internal/node/servers.go`: nastavení, plánování (po místní změně hned, jinak výpis každých 5 minut a na tlačítko), `Dial` podle přepínačů sítí: `classify` + `allowed` + `Bind`
  jako u zařízení (`dialTCP`). Veřejná adresa jen s povoleným Internetem, platí i zákaz hotspotu; hlídá se i během přenosu (`watchedConn`).
- Hesla (`internal/node/secret.go`): v nastavení leží zašifrovaná AES-GCM a svázaná s adresou a jménem, takže se po změně adresy nepošlou jinam.
  Klíč je v `hesla.klic`, zabalený přes Windows DPAPI nebo Android Keystore (`Klice.kt`); na Linuxu ho chrání práva souboru 0600. Nikdy v logu, stavu ani Diagnostice.
- SFTP: otisk klíče serveru uživatel potvrdí při přidání, potom je připnutý. FTPS a WebDAV: platný certifikát, vlastní podepsaný jen po potvrzení otisku.
  FTP a WebDAV bez šifrování mimo LAN a Tailscale jen po výslovném potvrzení.

### Zkoušky
`internal/remote` proti serverům v témže procesu (SFTP, WebDAV, FTPS, FTP, starý FTP), `internal/folder/server_test.go` porovnání nad obyčejným adresářem: stejný obsah po náhodných změnách na obou stranách, pády spojení uprostřed, prázdný kořen bez značky nesmí nic smazat.

## 14. Zátěž (etapa 4)
`testy/zatez.py`: dvě kopie na Serveru (3 jádra, nízká priorita, ext4), soubory 20–6 000 B ve 1 000 složkách a k nim jeden 200 MB. Vždy jediné měření 25. 12. 2026
na vytíženém stroji, časy mezi běhy kolísají o desítky procent (5 000 souborů 46 a 59 s, 50 000 souborů 382 a 255 s).

| | Sync OtuTom, 5 000 | Syncthing 2.2.0, 5 000 | Sync OtuTom, 50 000 (GOGC=50) |
|---|---|---|---|
| první srovnání | 59 s | 130 s | 255 s |
| paměť nejvýš (obě kopie) | 31 a 31 MB | 127 a 114 MB | 66 a 62 MB |
| paměť v klidu | 23 a 30 MB | 100 a 106 MB | 57 a 58 MB, z toho vlastní 7 a 10 |
| malá změna | 1,2 s | 11,4 s | 1,2 s |
| přejmenovaná složka | 1,8 s | 11,1 s | 4,0 s |

- Syncthing má u změn ve výchozím nastavení 10 s čekání, samotná práce mu trvá asi vteřinu. Pracuje v potomkovi, měřit se musí celý strom procesů.
- Většina naší paměti je namapovaný rejstřík, který si systém může vzít zpět. S výchozím GOGC=100 bylo v klidu 62 a 65 MB, proto `Start` nastavuje 50.
- Procesor v klidu do 1 %. Syncthing při měření ještě pracoval, jeho klid se neporovnává.
- Neměřeno: rychlost proti síti (cíl 80 %), skutečný telefon a Windows.

## 15. Pády na Androidu (25. 12. 2026)
- **Zakázaná volání jádra.** Android aplikaci za volání mimo svůj seznam na místě ukončí (SIGSYS), v logu po tom nic nezůstane. `os.Root.Chmod` v Go 1.27 volá
  `fchmodat2`; povolil ho až Android 17. Aplikace proto na Androidu 14 a 16 padala při každém nahrazení existujícího souboru. Práva se nastavují přes otevřený soubor (`fchmod`).
  `testy/volani.sh` spustí zkoušky pod `strace` a porovná použitá volání se seznamem `testy/android-volani.txt` (průnik Androidu 14, 15 a 16 z bionic).
- **Chybějící třídy.** Skener QR potřebuje `androidx.core`, který v APK nebyl. `testy/apk_tridy.py` po sestavení hledá v APK odkazy na třídy, které v něm nejsou.
- **Pád uprostřed výměny.** Stará verze už je v koši a nová ještě není na místě: po startu se stará vrátí, aby to nevypadalo jako smazání (`unfinished`).
- `Pady.kt` zapíše do logu důvod posledního ukončení, který hlásí systém.

## 16. Nová verze
- Verze začíná časem sestavení, novější je tedy ta, která je v abecedě dál. Zařízení si ji říkají v pozdravu; kdo potká novější, ukáže upozornění.
- Na `sync.otutom.com/verze.json` (záloha: poslední vydání na GitHubu, jen upozornění) se aplikace ptá každých 6 hodin, když je internet povolený. Vypíná se v Nastavení.
- **Podpis.** `verze.json` nese podpis Ed25519 přes verzi, velikosti a otisky (`release.signed`, skládá ho `web/stavba.py`). Veřejný klíč je v aplikaci, soukromý jen u vydavatele.
  Druhému zařízení se nevěří nic: seznam platí jen s podpisem, soubor jen s otiskem. Starší verze než běžící se nepřijme.
- **Předání.** Zařízení s internetem stáhne instalačku pro sebe a po 10 minutách i pro připojená zařízení se starší verzí jiného systému. Zprávy `rel` (seznam a co mám), `relget` a `reldat`
  (kusy po 512 kB, naváže se). Bluetooth se nepoužívá. Soubory leží v `instalacky/` v nastavení aplikace, jiné verze se odtud mažou. Zprávu `rel` dostane jen ten, kdo v pozdravu poslal `plat`.
- **Linux se aktualizuje sám** (`internal/api/self.go`, `system_other.go`), pokud to uživatel v Nastavení nevypne: až se nic nepřenáší, nejpozději po 6 hodinách. Stažený program se napřed zkusí spustit
  s `-verze`, dosavadní zůstane jako `sync-otutom.predchozi`. Dokud nová verze nevydrží 2 minuty, počítají se starty v `zkouska-verze.json`; po pěti neúspěšných se vrátí předchozí a tahle verze se už nezkouší.
- **Instalace jinde** jen po klepnutí: Windows spustí stažené exe, Android okno systému (`Instalace.kt`), Linux vymění program a restartuje službu. Přehled u každého zařízení ukazuje verzi a zda je nová připravená.

## 17. Bluetooth
Nouzová cesta pro malé soubory mezi telefony a tablety (Android 12 a novější). Zapíná se u složky na obou stranách, strop velikosti souboru je v Nastavení (výchozí 20 MB).
- **Kdy běží:** jen se zařízením, ke kterému nevede LAN ani Tailscale. Druh cesty `Bluetooth` je nejhorší ze všech; jakmile vznikne lepší, `pruneRedundant` ho zavře.
  Přes Bluetooth se nabízejí jen složky s touto volbou, větší soubory čekají na síť (`folder.SizeLimit`), jednotlivě poslané soubory také.
- **Nalezení:** zařízení s vyšším ID vysílá přes BLE šestibajtovou značku a číslo kanálu, druhé ji hledá a volá. Značka je otisk ID a dnešního data (UTC): pozná ji jen zařízení, které ID zná,
  a každý den je jiná.
- **Přenos:** kanál L2CAP nad BLE bez párování v systému. `Radio.kt` přelévá bajty do páru soketů, po kterém jede stejné TLS 1.3 s připnutými klíči jako po síti. Zabezpečení na Bluetooth nestojí.
- Naráz jsou na cestě nejvýš dva bloky, ať zprávy o životě spojení neuváznou za daty.
- Zkouška `TestBluetooth` nahrazuje rádio rourou. **Rádio samo (`Radio.kt`) na Serveru vyzkoušet nejde**, ověřuje se na dvou telefonech.
- Windows a Linux Bluetooth zatím neumí.

## Stahování a místo na disku (25. 12. 2026)
- Dokud po spuštění, přidání nebo pokračování neskončí první celé porovnání složky (`Folder.whole`), nic se nestahuje. Jinak by se stahovalo i to, co na disku už leží.
- Před stažením se cesta ověří na disku; leží-li tam něco, co index nezná, jen se porovná.
- Soubory od 64 MB jdou jeden po druhém v celém zařízení (`Options.Big`), rozdělaný má přednost. Malé kvůli nim nečekají.
- `.sync-otutom/tmp/*.part`, které už nikdo nechce, se mažou po 10 minutách, při nedostatku místa hned. Uklidí se i po odebrané složce a ve vnořené složce, která se dřív synchronizovala zvlášť. Koš zůstává.
- Volných zůstane vždy 5 % disku, nejvýš 2 GB. Když se soubor nevejde, složka hlásí `malo-mista` a kolik chybí, po minutě to zkusí znovu.
- Názvy, které Windows nedovolí (`nul`, `con`), se přeskočí s jedním hlášením.
