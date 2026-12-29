# Sync OtuTom v Obchodu Play – návrh varianty (28. 12. 2026)

> **Rozhodnutí uživatele 29. 12. 2026, má přednost před návrhem níže:** dvě sestavení z jednoho kódu (`direct` pro web a GitHub, `play` pro Obchod Play) se stejným názvem `com.otutom.sync` a stejným podpisovým klíčem (kopii dostane Google). Název `com.otutom.syncotutom` neplatí.
> Shizuku je jen v `direct`: pravidla Play uvádějí mezi porušeními obcházení správy napájení. Na novinky a nové verze upozorní v obou jen oranžový puntík v Nastavení → O aplikaci → Co je nového (žádné oznámení telefonu): seznam anglických nadpisů z webu, klepnutí otevře aktualitu na webu. Novou verzi vede `direct` na web, `play` do Play.
> Výjimka z úspory baterie je bod v seznamu kontrol s návodem. V aktualitách na webu se zmíní i výhody verze z webu; předem ověřit, zda na takovou stránku smí odkazovat verze z Play. V kódu to zatím hotové není.

Stav: obě varianty jsou v kódu (`src/direct`, `src/play`), nic není nahrané. Název balíčku schvaluje uživatel PŘED prvním nahráním, potom už nejde změnit.

## Dvě varianty z jednoho kódu (`productFlavors`, stejně jako MB)

| | `direct` (web, GitHub, Quick Share) | `play` (Obchod Play) |
|---|---|---|
| applicationId | `com.otutom.sync`, beze změny | `com.otutom.syncotutom`, schválil uživatel 29. 12. 2026 |
| výstup | APK | AAB |
| nové verze | vlastní, REQUEST_INSTALL_PACKAGES | jen Obchod Play |
| Shizuku (Drzeni.kt, dotaz na balíček, budík hlídání) | ano | ne |
| výjimka z úspory baterie | přímá žádost | jen odkaz na seznam v nastavení telefonu |
| přístup ke všem souborům, služba connectedDevice | ano | ano, s prohlášením v konzoli |

**Proč jiný název balíčku:** aplikaci z Play podepisuje Google jiným klíčem, takže přes naši APK nainstalovat nejde a naopak.
Se stejným názvem by uživatel musel naši aplikaci napřed odinstalovat a přišel by o párování. S jiným názvem zůstanou stávající zařízení beze změny.
**Dopad:** obě varianty jdou mít v telefonu vedle sebe, ale nesmí synchronizovat stejné složky. Varianta `play` má `direct` poznat a upozornit (vyzkoušet).

## Pravidla Googlu (přečteno 28. 12. 2026)

| Téma | Co stránka říká | Závěr |
|---|---|---|
| [Všechny soubory](https://support.google.com/googleplay/android-developer/answer/10467955) | Povoleno mj. pro správu souborů a zálohování; synchronizace jmenovaná není. Nutné prohlášení. | **Hlavní riziko.** Zdůvodnit správou složek mimo aplikaci a tím, proč nestačí výběr složky systémem. |
| [Služba na popředí](https://support.google.com/googleplay/android-developer/answer/13392821) | connectedDevice: průběžný přenos do vnějšího zařízení i přes síť. Příklady jsou hodinky, sluchátka, auto; telefon ani počítač nejmenuje. Popis a video. | Zůstat u connectedDevice. dataSync nejde: zálohování jen na pokyn uživatele. |
| [Baterie](https://developer.android.com/training/monitoring-device-state/doze-standby) | Přímá žádost jen pro vyjmenované případy, synchronizace mezi nimi není. Otevřít seznam v nastavení smí většina aplikací. | Oprávnění vynechat. |
| [Instalace balíčků](https://support.google.com/googleplay/android-developer/answer/12085295) | Jen když je posílání a instalace balíčků hlavní funkcí; pravidlo míří proti aktualizacím mimo Play. | Oprávnění i vlastní aktualizace vynechat. |
| [Cílová verze](https://support.google.com/googleplay/android-developer/answer/11926878) | Nové aplikace od 31. 8. 2026 API 36. | Splněno (targetSdk 36). |
| [Uzavřený test](https://support.google.com/googleplay/android-developer/answer/14151465) | Osobní účty založené po 13. 11. 2023: 12 testerů 14 dní v kuse. | Skupina OtuTom Testers. |

Nativní knihovna `libgojni.so` má úseky zarovnané na 16 KB (ověřeno `readelf` ve verzi 22.27).

## Co upravit
1. `build.gradle.kts`: flavor `direct` a `play`; Shizuku jen `directImplementation`.
2. `src/direct`: Drzeni.kt, Instalace.kt, HlidacReceiver a jejich oprávnění a `queries`. `src/play`: stejné funkce prázdné, `zadostBaterie` otevře seznam v nastavení.
3. Jádro (`internal/node/update.go`, `release.go`): ve variantě `play` nehledat, nestahovat ani nenabízet nové verze pro tenhle telefon.
   Nabídky v Nastavení (Nové verze, Shizuku) schovat. Stahování jazykových balíčků zůstává, jsou to jen texty.
4. Nahrávací klíč vlastní, hned zálohovat.
5. Zápis cs a en, bezpečnost dat, ochrana soukromí na sync.otutom.com, ikona 512, obrázek 1024×500, snímky, video ke službě na popředí.

## Zkouška 29. 12. 2026 (emulátor, Android 14)
Varianta `play` prošla: úvod, povolení, seznam úspory baterie, Nastavení bez nových verzí, upozornění na dvě verze, start po restartu telefonu.
**Obě varianty vedle sebe nejdou:** chtějí stejný port 28480, druhá se nespustí a ohlásí obsazený port. Uživatel zvažuje jednu společnou APK pro web, GitHub i Play, do té doby se neopravuje a do Play se nic nenahrává.

Nevyzkoušeno: párování a přenos v této variantě, Android 15 a novější, posouzení Googlem.
