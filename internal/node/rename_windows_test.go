package node

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Soubor chvíli drží jiný program: přejmenování počká, cizí chybu ale vrátí hned.
func TestRenameHeld(t *testing.T) {
	d := t.TempDir()
	from, to := filepath.Join(d, "a.part"), filepath.Join(d, "a")
	if err := os.WriteFile(from, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(from) // Go otevírá bez sdílení mazání, stejně jako antivir
	if err != nil {
		t.Fatal(err)
	}
	if os.Rename(from, to) == nil {
		t.Skip("držený soubor jde přejmenovat, není co zkoušet")
	}
	time.AfterFunc(300*time.Millisecond, func() { f.Close() })
	if err := rename(from, to); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if rename(from, to) == nil || time.Since(start) > 200*time.Millisecond {
		t.Fatal("chybějící soubor se má vrátit hned jako chyba")
	}
}
