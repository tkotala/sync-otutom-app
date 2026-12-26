# Sync OtuTom

Synchronizace složek mezi vlastními zařízeními (Windows, Linux, Android) po místní síti, hotspotu a Tailscale,
mezi telefony volitelně i přes Bluetooth.
Bez cloudu, bez torrentů, bez vlastních serverů a bez licencí.

- Architektura: [docs/ARCHITEKTURA.md](docs/ARCHITEKTURA.md)
- Stav: síť, synchronizace složek, omezení, běh na pozadí a servery bez aplikace (SFTP, WebDAV, SMB, FTPS, FTP).

## Instalace
- **Windows:** spustit stažený `.exe`. Sám se uloží do `%LOCALAPPDATA%\Programs\Sync OtuTom`, přidá se do nabídky Start a spouští se po přihlášení,
  po jednom povolení správce i bez něj, hned po zapnutí počítače (jde vypnout v Nastavení i u ikony u hodin). Novější `.exe` běžící verzi vymění. `-zde` spustí program bez instalace.
  Odebrat jde v Nastavení Windows → Aplikace; nastavení a soubory zůstanou.
- **Linux:** `curl -fsSL https://sync.otutom.com/instalace.sh | bash`, nebo stažený program s `-instalovat` (služba uživatele, běží od zapnutí počítače i bez přihlášení, bez správce; ovládá se v prohlížeči,
  z jiných zařízení po zadání hesla: `sync-otutom -pristup`), `-rozhrani` vypíše adresu, `-kod` párovací kód, `-odinstalovat`.
- **Android:** `.apk`, povolit přístup ke všem souborům.
- **Nová verze:** aplikace ji stáhne předem, ověří podpis a předá i spárovaným zařízením. Nainstaluje se až po klepnutí na Nainstalovat. Vypíná se v Nastavení.

Instalačky a jejich kontrolní součty: https://sync.otutom.com

## Vývoj
- `internal/` jádro v Go, `cmd/sync-otutom` program pro Windows a Linux, `mobile` + `android/` aplikace pro Android.
- `web/` stránky sync.otutom.com: `stavba.py <složka s instalačkami> <kam>`, překlady `preloz.py`.

## Licence
MIT, viz [LICENSE](LICENSE). Části třetích stran v `third_party/` mají vlastní licence.
