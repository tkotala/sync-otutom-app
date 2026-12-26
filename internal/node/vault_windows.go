package node

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// dpapi: klíč rozšifruje jen tentýž uživatel Windows na tomhle počítači. Bez přihlášení ale systém uživatelův klíč nemá,
// proto se pro běh před přihlášením váže jen na počítač a před ostatními ho chrání práva složky s nastavením.
type dpapi struct{ machine bool }

func systemVault() Vault { return dpapi{} }

// MachineVault se používá, když aplikace běží i bez přihlášeného uživatele.
func MachineVault() Vault { return dpapi{machine: true} }

func blob(b []byte) *windows.DataBlob {
	return &windows.DataBlob{Size: uint32(len(b)), Data: unsafe.SliceData(b)}
}

func take(b *windows.DataBlob) []byte {
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(b.Data)))
	return append([]byte(nil), unsafe.Slice(b.Data, b.Size)...)
}

func (d dpapi) Seal(b []byte) ([]byte, error) {
	var out windows.DataBlob
	flags := uint32(windows.CRYPTPROTECT_UI_FORBIDDEN)
	if d.machine {
		flags |= windows.CRYPTPROTECT_LOCAL_MACHINE
	}
	if err := windows.CryptProtectData(blob(b), nil, nil, 0, nil, flags, &out); err != nil {
		return nil, err
	}
	return take(&out), nil
}

func (dpapi) Open(b []byte) ([]byte, error) {
	var out windows.DataBlob
	if err := windows.CryptUnprotectData(blob(b), nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	return take(&out), nil
}
