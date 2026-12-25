package folder

import (
	"path"
	"strings"
)

// Synchronizuje se všechno, i skryté. Výjimkou jsou jen vlastní index, provozní soubory jiných
// synchronizací (kopie na druhém zařízení by je rozbila) a koš a zámek disku Windows.
var always = []string{
	".sync-otutom*", ".sync", ".stfolder*", ".stversions", ".stignore", "~syncthing~*", ".syncthing.*",
	"*.!sync", "$recycle.bin", "system volume information",
}

// junk smí zmizet se smazanou složkou, cenná data to nejsou.
var junk = map[string]bool{"thumbs.db": true, "desktop.ini": true, ".ds_store": true}

// ignored: vzor bez lomítka platí pro kteroukoli část cesty, s lomítkem od kořene složky.
func ignored(p string, patterns []string) bool {
	low := fold(p)
	parts := strings.Split(low, "/")
	name := func(pat string) bool {
		for _, s := range parts {
			if ok, _ := path.Match(pat, s); ok {
				return true
			}
		}
		return false
	}
	for _, pat := range always {
		if name(pat) {
			return true
		}
	}
	for _, pat := range patterns {
		if pat = fold(strings.TrimSpace(pat)); pat == "" {
			continue
		}
		pat = strings.TrimSuffix(pat, "/")
		if !strings.Contains(pat, "/") {
			if name(pat) {
				return true
			}
			continue
		}
		pat = strings.TrimPrefix(pat, "/")
		for i := range parts {
			if ok, _ := path.Match(pat, strings.Join(parts[:i+1], "/")); ok {
				return true
			}
		}
	}
	return false
}
