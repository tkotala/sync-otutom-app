# Záloha a obnova nastavení (bod 6a, návrh 30. 12. 2026)

Cíl: po odinstalaci, na novém telefonu nebo při přechodu z verze z webu na verzi z Obchodu Play se aplikace vrátí do původního stavu **bez párování**.
Zadání: jeden zaheslovaný soubor, uložit do telefonu tak, aby přežil odinstalaci, i na spárované zařízení.

## Co v záloze je
| Je | Není, a proč |
|---|---|
| klíč zařízení (`klic.pem`) | indexy složek a serverů: starý index by vydával mezitím chybějící soubory za smazané |
| spárovaná zařízení a jejich adresy | soubory uživatele |
| složky, servery, ovládaná zařízení, i s hesly | heslo pro ovládání tohoto zařízení (`pristup.json`): po obnově se přístup zvenčí nemá otevřít sám |
| přepínače, omezení, jazyk, logy, dny v koši | stav: aktuality, dokončené příjmy, zákazy hotspotů, zjištěné verze |

Hesla jsou na disku zašifrovaná klíčem svázaným se systémem (Keystore, DPAPI). Do zálohy se rozšifrují, při obnově se hned zašifrují klíčem nového zařízení.

## Soubor
`SOTZALOHA1` + sůl 16 B + nonce 12 B + AES-256-GCM(gzip(JSON)); klíč z hesla přes Argon2id (3 průchody, 64 MB, 2 vlákna, pevně dané číslem verze v hlavičce),
hlavička je součástí ověření. Heslo aspoň 10 znaků. Zapomenuté heslo obnovit nejde, aplikace to řekne předem. Nejvýš 4 MB.
Špatné heslo a poškozený soubor se rozlišit nedají, hláška říká obojí.

## Kam
- **Telefon:** `Sync OtuTom/Backup/` ve sdíleném úložišti vedle Přijatých, odinstalace ji nechá být. Počítač: stejně, vedle Přijatých.
- **Spárované zařízení:** stejný soubor běžným odesláním, skončí v jeho Přijatých.
- Zpět výběrem souboru. Starší zálohy aplikace nemaže.
- Jen tomu, kdo sedí u aplikace: přes ovládání z jiného zařízení zálohovat ani obnovovat nejde (klíč zařízení a heslo by šly sítí).

## Obnova
1. Soubor + heslo → **přehled**: odkud a z kdy je, která zařízení, složky a servery obsahuje a co z dnešního nastavení nahradí. Nic se zatím nemění.
2. Potvrzení → nové soubory se připraví do `obnova/` a poslední se zapíše značka `hotovo`. Aplikace se spustí znovu.
3. Start, ještě před načtením klíče: je-li značka, dosavadní `klic.pem`, `nastaveni.json`, `slozky/` a `servery/` se **přesunou** do `pred-obnovou/<čas>/` a nové se dají na místo.
   Pád kdekoli uprostřed: krok se při dalším startu dokončí. Bez značky se připravené soubory nepoužijí.

## Aby se nic nesmazalo
- Po obnově začíná **každá** složka bez indexu, i když tam index zůstal. Nová replika jen slučuje: co chybí tady, se stáhne; co chybí jinde, se pošle; rozdílné = konfliktní kopie.
- Cena: soubory smazané jinde v době, kdy tohle zařízení nebylo připojené, se mohou vrátit, a složky se jednou celé porovnají. Přehled to napíše.
- Složka se rozjede sama jen tam, kde v ní leží její značka (stejný telefon po odinstalaci). Jinde stojí a čeká, až uživatel potvrdí místo („Založit tady“ / „Vybrat jiné“):
  nepřipojená karta nebo cesta z jiného počítače tak nic nezaloží ani nestáhne.
- U serverů platí totéž: záznam, který index nezná, není smazání.

## Dvě zařízení se stejným klíčem
Obnova na nový telefon, zatímco starý dál běží: obě se hlásí stejným ID a střídala by se. Proto má nastavení **pořadí obnovy** `gen` (čas obnovy v µs, vždy větší než to v záloze).
Posílá se v `hello`; kdo zařízení zná, pamatuje si nejvyšší a nižší odmítne větou „tohle zařízení bylo obnoveno jinde“. Bez pole = 0, starší verze aplikace ho nevnímají a chovají se jako dosud.
Nic se nesmaže ani nezruší: když se starý telefon má vrátit, obnoví se z téže zálohy a jeho pořadí je zase nejvyšší.
Kdyby hodiny při dřívější obnově šly napřed, čerstvě obnovené zařízení odmítnutí s vyšším číslem jednou převezme (číslo + 1), dokud ho ještě nikdo nepřijal.

## Části
1. Jádro (`internal/node/backup.go`): soubor, přehled, příprava, provedení při startu, `gen`, umístění složky. Zkoušky: špatné heslo, změněný bajt, uříznutý soubor, pád mezi kroky,
   prázdná složka po obnově nic nesmaže na druhém zařízení, dvě zařízení se stejným klíčem, hesla po obnově fungují a na disku nejsou čitelná.
2. Rozhraní + Android (soubor do sdíleného úložiště, restart jádra) + restart na Windows a v Linuxu.
3. Emulátor: verze z webu → odinstalace → verze z Play → obnova.
4. Texty do všech jazyků (OpenCode), nápověda a web.
