package node

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// Vault chrání klíč k heslům prostředky systému: Windows DPAPI, Android Keystore.
type Vault interface {
	Seal(b []byte) ([]byte, error)
	Open(b []byte) ([]byte, error)
}

var errSecret = errors.New("uložené heslo nejde přečíst, zadej ho znovu")

// secretKey vrátí klíč k heslům serverů. V souboru leží zabalený systémem; kde to systém neumí, chrání ho práva souboru.
func (n *Node) secretKey(create bool) ([]byte, error) {
	n.keyMu.Lock()
	defer n.keyMu.Unlock()
	if n.key != nil {
		return n.key, nil
	}
	file := filepath.Join(n.dir, "hesla.klic")
	b, err := os.ReadFile(file)
	switch {
	case errors.Is(err, fs.ErrNotExist) && create:
	case err != nil:
		return nil, errSecret
	case len(b) == 33 && b[0] == 0:
		n.key = b[1:]
		return n.key, nil
	case len(b) > 1 && b[0] == 1 && n.vault != nil:
		if k, err := n.vault.Open(b[1:]); err == nil && len(k) == 32 {
			n.key = k
			return k, nil
		}
		if !create {
			return nil, errSecret
		}
	case !create:
		return nil, errSecret
	}
	k := make([]byte, 32)
	rand.Read(k)
	out := append([]byte{0}, k...)
	if n.vault != nil {
		if x, err := n.vault.Seal(k); err == nil {
			if y, err := n.vault.Open(x); err == nil && string(y) == string(k) {
				out = append([]byte{1}, x...)
			}
		}
		if out[0] == 0 {
			n.log.Log("systémové úložiště klíčů nefunguje, hesla chrání jen práva souboru")
		}
	}
	if err := os.WriteFile(file+".tmp", out, 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(file+".tmp", file); err != nil {
		return nil, err
	}
	n.key = k
	return k, nil
}

// Rewrap přebalí klíč k heslům jiným úložištěm (nil = výchozí pro přihlášeného uživatele). Bez uloženého klíče nedělá nic.
func Rewrap(dir string, to Vault) error {
	if to == nil {
		to = systemVault()
	}
	file := filepath.Join(dir, "hesla.klic")
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(b) == 33 && b[0] == 0 || to == nil {
		return nil
	}
	if err != nil {
		return err
	}
	if len(b) < 2 || b[0] != 1 {
		return errSecret
	}
	k, err := to.Open(b[1:])
	if err != nil || len(k) != 32 {
		return errSecret
	}
	x, err := to.Seal(k)
	if err != nil {
		return err
	}
	if y, err := to.Open(x); err != nil || string(y) != string(k) {
		return errSecret
	}
	if err := os.WriteFile(file+".tmp", append([]byte{1}, x...), 0o600); err != nil {
		return err
	}
	return os.Rename(file+".tmp", file)
}

func aead(key []byte) cipher.AEAD {
	b, _ := aes.NewCipher(key)
	g, _ := cipher.NewGCM(b)
	return g
}

// seal zašifruje heslo; bind ho sváže s adresou, jinam ho nejde přenést ani úpravou nastavení.
func (n *Node) seal(plain []byte, bind string) ([]byte, error) {
	key, err := n.secretKey(true)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, 12)
	rand.Read(nonce)
	return aead(key).Seal(nonce, nonce, plain, []byte(bind)), nil
}

func (n *Node) unseal(b []byte, bind string) ([]byte, error) {
	key, err := n.secretKey(false)
	if err != nil {
		return nil, err
	}
	if len(b) < 12 {
		return nil, errSecret
	}
	out, err := aead(key).Open(nil, b[:12], b[12:], []byte(bind))
	if err != nil {
		return nil, errSecret
	}
	return out, nil
}
