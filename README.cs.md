# Sync OtuTom

Web a stažení: **https://sync.otutom.com** · Autor: [OtuTom](https://otutom.com) · [English](README.md)

Synchronizace složek mezi vlastními zařízeními (Windows, Linux, Android) po místní síti, hotspotu a Tailscale,
mezi telefony volitelně i přes Bluetooth.
Bez cloudu, bez účtu a bez reklam.

- Architektura: [docs/ARCHITEKTURA.md](docs/ARCHITEKTURA.md)
- Stav: síť, synchronizace složek, omezení, běh na pozadí a servery bez aplikace (SFTP, WebDAV, SMB, FTPS, FTP).

<p><img src="docs/obr/cs-1.webp" width="240" alt="Přehled"> <img src="docs/obr/cs-2.webp" width="240" alt="Před hromadným smazáním se zeptá"> <img src="docs/obr/cs-3.webp" width="240" alt="Zařízení a síťové disky"></p>

Poctivé [srovnání se Syncthingem a Resilio Sync](https://sync.otutom.com/cs/compare/) je na webu. Obrázky jsou s ukázkovými daty.

## Instalace
- **Windows:** spustit stažený `.exe`. Sám se uloží do `%LOCALAPPDATA%\Programs\Sync OtuTom`, přidá se do nabídky Start a spouští se po přihlášení,
  po jednom povolení správce i bez něj, hned po zapnutí počítače (jde vypnout v Nastavení i u ikony u hodin). Novější `.exe` běžící verzi vymění. `-zde` spustí program bez instalace.
  Odebrat jde v Nastavení Windows → Aplikace; nastavení a soubory zůstanou.
- **Linux:** `curl -fsSL https://sync.otutom.com/instalace.sh | bash`, nebo stažený program s `-instalovat` (služba uživatele, běží od zapnutí počítače i bez přihlášení, bez správce; ovládá se v prohlížeči,
  z jiných zařízení po zadání hesla: `sync-otutom -pristup`), `-rozhrani` vypíše adresu, `-kod` párovací kód, `-odinstalovat`.
- **Android:** `.apk`, povolit přístup ke všem souborům.
- **Nová verze:** aplikace ji stáhne předem, ověří podpis a předá i spárovaným zařízením. Nainstaluje se po klepnutí na Nainstalovat, na Linuxu sama, až je klid (jde vypnout). Vypíná se v Nastavení.
- **Ovládání serveru:** v aplikaci na telefonu nebo počítači dole „Ovládání jiných zařízení“, zadat adresu a heslo serveru.

Instalačky a jejich kontrolní součty: https://sync.otutom.com

## Vývoj
- `internal/` jádro v Go, `cmd/sync-otutom` program pro Windows a Linux, `mobile` + `android/` aplikace pro Android.
- Zkoušky: `go test ./...`. `testy/sit.py` zkouší hotspot, VPN a změny sítě ve jmenných prostorech (root).
- `web/` stránky sync.otutom.com: `stavba.py <složka s instalačkami> <kam>`, překlady `preloz.py`.

## Licence
Otevřený kód pod licencí [Apache 2.0](LICENSE). Program smíš používat, měnit i šířit, také komerčně. Kdo ho šíří dál, musí ponechat soubor [NOTICE](NOTICE)
s autorem a webem https://sync.otutom.com. Části třetích stran v `third_party/` mají vlastní licence.
