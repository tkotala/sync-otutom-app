//go:build !linux

package folder

import (
	"io/fs"
	"os"
)

func renameNew(r *os.Root, from, to string, same bool) error {
	return renameChecked(r, from, to, same)
}

// changeTime tu Go bez otevření souboru nevydá, stačí velikost a čas změny obsahu.
func changeTime(fs.FileInfo) int64 { return 0 }
