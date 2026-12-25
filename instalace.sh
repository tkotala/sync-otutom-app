#!/bin/sh
# Nainstaluje nebo aktualizuje Sync OtuTom na Linuxu pro přihlášeného uživatele, bez správce.
set -eu
web=https://sync.otutom.com
case "$(uname -m)" in
  x86_64) a=amd64 ;;
  aarch64|arm64) a=arm64 ;;
  *) echo "Procesor $(uname -m) zatím nepodporujeme." >&2; exit 1 ;;
esac
d=$(mktemp -d)
trap 'rm -rf "$d"' EXIT
curl -fsSL "$web/verze.json" -o "$d/verze.json"
soubor=$(grep -o "/stahnout/[^\"]*-$a\.linux" "$d/verze.json")
otisk=$(grep -A 3 -- "-$a\.linux" "$d/verze.json" | grep -o '[0-9a-f]\{64\}')
curl -fL "$web$soubor" -o "$d/sync-otutom"
echo "$otisk  $d/sync-otutom" | sha256sum -c - >/dev/null || { echo "Stažený soubor nemá správný otisk, neinstaluji." >&2; exit 1; }
chmod +x "$d/sync-otutom"
"$d/sync-otutom" -instalovat
