// Package identity drží klíč zařízení. ID je otisk veřejného klíče; adresa ani název totožnost netvoří.
package identity

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base32"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ID je SHA-256 veřejného klíče (SPKI) v base32 bez výplně, 52 znaků.
type ID string

var enc = base32.StdEncoding.WithPadding(base32.NoPadding)

func FromCert(c *x509.Certificate) ID {
	s := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return ID(enc.EncodeToString(s[:]))
}

func Parse(s string) (ID, error) {
	s = strings.ToUpper(strings.TrimSpace(s))
	if b, err := enc.DecodeString(s); err != nil || len(b) != sha256.Size {
		return "", errors.New("neplatné ID zařízení")
	}
	return ID(s), nil
}

// Short je krátký tvar jen k zobrazení.
func (id ID) Short() string {
	if len(id) < 8 {
		return string(id)
	}
	return string(id[:4] + "-" + id[4:8])
}

type Identity struct {
	ID   ID
	Cert tls.Certificate
}

// LoadOrCreate načte klíč ze složky, nebo ho při prvním spuštění vytvoří.
// Poškozený soubor je chyba: tiché vytvoření nového klíče by zrušilo všechna spárování.
func LoadOrCreate(dir string) (*Identity, error) {
	path := filepath.Join(dir, "klic.pem")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if data, err = generate(); err != nil {
			return nil, err
		}
		if err = os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		tmp := path + ".tmp"
		if err = os.WriteFile(tmp, data, 0o600); err != nil {
			return nil, err
		}
		if err = os.Rename(tmp, path); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	id, err := FromPEM(data)
	if err != nil {
		return nil, fmt.Errorf("klíč zařízení %s nejde přečíst: %w", path, err)
	}
	return id, nil
}

// FromPEM přečte klíč z obsahu souboru klic.pem.
func FromPEM(data []byte) (*Identity, error) {
	cert, err := tls.X509KeyPair(data, data)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, err
	}
	cert.Leaf = leaf
	return &Identity{ID: FromCert(leaf), Cert: cert}, nil
}

func generate() ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, err
	}
	// Platnost se nekontroluje (rozhoduje otisk), telefon v zahraničí může mít špatný čas.
	tpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "sync-otutom"},
		NotBefore:    time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:     time.Date(2120, 1, 1, 0, 0, 0, 0, time.UTC),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, key.Public(), key)
	if err != nil {
		return nil, err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	out := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return append(out, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})...), nil
}

// TLS vrátí nastavení, které vyžaduje certifikát druhé strany. Důvěru v něj
// posuzuje volající podle PeerID; TLS samo prokáže jen držení klíče.
func (i *Identity) TLS() *tls.Config {
	return &tls.Config{
		Certificates:           []tls.Certificate{i.Cert},
		MinVersion:             tls.VersionTLS13,
		ClientAuth:             tls.RequireAnyClientCert,
		InsecureSkipVerify:     true, // místo řetězce autorit se porovnává otisk klíče
		SessionTicketsDisabled: true,
		NextProtos:             []string{"sync-otutom/1"},
		ServerName:             "sync-otutom",
	}
}

func PeerID(cs tls.ConnectionState) (ID, error) {
	if len(cs.PeerCertificates) == 0 {
		return "", errors.New("druhá strana neukázala klíč")
	}
	return FromCert(cs.PeerCertificates[0]), nil
}

// Sign podepíše zprávu klíčem zařízení; key je veřejný klíč (SPKI), ze kterého plyne ID.
func (i *Identity) Sign(msg []byte) (key, sig []byte, err error) {
	k, ok := i.Cert.PrivateKey.(*ecdsa.PrivateKey)
	if !ok {
		return nil, nil, errors.New("nečekaný druh klíče")
	}
	h := sha256.Sum256(msg)
	sig, err = ecdsa.SignASN1(rand.Reader, k, h[:])
	return i.Cert.Leaf.RawSubjectPublicKeyInfo, sig, err
}

// Verify ověří podpis a vrátí ID toho, kdo zprávu podepsal.
func Verify(key, msg, sig []byte) (ID, error) {
	k, err := x509.ParsePKIXPublicKey(key)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(msg)
	if p, ok := k.(*ecdsa.PublicKey); !ok || !ecdsa.VerifyASN1(p, h[:], sig) {
		return "", errors.New("podpis nesouhlasí")
	}
	s := sha256.Sum256(key)
	return ID(enc.EncodeToString(s[:])), nil
}
