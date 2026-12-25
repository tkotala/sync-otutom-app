//go:build !windows

package folder

import "io/fs"

// Jinde než ve Windows je skrytý soubor jen ten s tečkou v názvu.
func hidden(fs.FileInfo) bool { return false }
func hide(string)             {}
