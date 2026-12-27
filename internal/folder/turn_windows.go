package folder

import (
	"path/filepath"
	"strings"
)

// diskOf pozná, které složky leží na stejném disku.
func diskOf(real string) string { return strings.ToLower(filepath.VolumeName(real)) }
