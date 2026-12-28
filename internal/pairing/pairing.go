// Package pairing páruje dvě zařízení krátkým kódem přes CPace: kdo se vloží
// mezi ně, může na jeden pokus zkusit jediný kód a z odposlechu ho nedopočítá.
package pairing

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"strings"
	"sync"
	"time"

	"filippo.io/cpace"
	"github.com/tkotala/sync-otutom-app/internal/identity"
	"github.com/tkotala/sync-otutom-app/internal/wire"
)

const (
	alphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"
	Length   = 6
	Validity = 5 * time.Minute
	Attempts = 3
	context_ = "sync-otutom/1 pair"
)

var (
	ErrCode    = errors.New("kód nesouhlasí")
	ErrNotOpen = errors.New("na druhém zařízení není zobrazený platný kód")
)

func NewCode() (string, error) {
	b := make([]byte, Length)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return "", err
		}
		b[i] = alphabet[n.Int64()]
	}
	return string(b), nil
}

func Normalize(s string) string {
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(" -_.\t\n\r", r) {
			return -1
		}
		return r
	}, strings.ToUpper(s))
}

// Offer je zobrazený kód: jednorázový, časově omezený, s počtem pokusů.
type Offer struct {
	mu    sync.Mutex
	code  string
	until time.Time
	left  int
}

func NewOffer() (*Offer, error) {
	c, err := NewCode()
	return &Offer{code: c, until: time.Now().Add(Validity), left: Attempts}, err
}

func (o *Offer) Code() string     { return o.code }
func (o *Offer) Until() time.Time { return o.until }

func (o *Offer) Open() bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.left > 0 && time.Now().Before(o.until)
}

// take odečte pokus předem, aby souběžná spojení nezískala pokusy navíc.
func (o *Offer) take() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.left <= 0 || time.Now().After(o.until) {
		return false
	}
	o.left--
	return true
}

func (o *Offer) Close() {
	o.mu.Lock()
	o.left = 0
	o.mu.Unlock()
}

func tag(key []byte, role string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(context_ + "|" + role))
	return m.Sum(nil)
}

// Join je strana, která kód zadala.
func Join(rw io.ReadWriter, self, peer identity.ID, code string) error {
	a, st, err := cpace.Start(Normalize(code), cpace.NewContextInfo(string(self), string(peer), []byte(context_)))
	if err != nil {
		return err
	}
	if err = wire.WriteMsg(rw, wire.Msg{T: "pair1", Data: a}); err != nil {
		return err
	}
	m, err := expect(rw, "pair2")
	if err != nil {
		return err
	}
	if len(m.Data) <= sha256.Size {
		return errors.New("neplatná odpověď párování")
	}
	cut := len(m.Data) - sha256.Size
	key, err := st.Finish(m.Data[:cut])
	if err != nil {
		return err
	}
	if !hmac.Equal(m.Data[cut:], tag(key, "B")) {
		return ErrCode
	}
	if err = wire.WriteMsg(rw, wire.Msg{T: "pair3", Data: tag(key, "A")}); err != nil {
		return err
	}
	_, err = expect(rw, "paired")
	return err
}

// Accept je strana, která kód zobrazila. Zprávu "paired" posílá volající,
// až druhé zařízení opravdu uloží.
func Accept(rw io.ReadWriter, self, peer identity.ID, o *Offer) error {
	m, err := expect(rw, "pair1")
	if err != nil {
		return err
	}
	if o == nil || !o.take() {
		wire.WriteMsg(rw, wire.Msg{T: "error", Err: ErrNotOpen.Error()})
		return ErrNotOpen
	}
	b, key, err := cpace.Exchange(o.code, cpace.NewContextInfo(string(peer), string(self), []byte(context_)), m.Data)
	if err != nil {
		return err
	}
	if err = wire.WriteMsg(rw, wire.Msg{T: "pair2", Data: append(b, tag(key, "B")...)}); err != nil {
		return err
	}
	if m, err = expect(rw, "pair3"); err != nil {
		return err
	}
	if !hmac.Equal(m.Data, tag(key, "A")) {
		return ErrCode
	}
	o.Close()
	return nil
}

func expect(r io.Reader, t string) (wire.Msg, error) {
	m, err := wire.ReadMsg(r, 16<<10)
	if err != nil {
		return m, err
	}
	if m.T == "error" {
		return m, errors.New(m.Err)
	}
	if m.T != t {
		return m, errors.New("neočekávaná zpráva párování")
	}
	return m, nil
}

// QR je obsah QR kódu.
type QR struct {
	V     int         `json:"v"`
	ID    identity.ID `json:"id"`
	Name  string      `json:"n"`
	Code  string      `json:"c"`
	Port  int         `json:"p"`
	Addrs []string    `json:"a"`
}

// Foťák telefonu bere obsah jako odkaz a otevře aplikaci přihlášenou ke schématu SYNCOTUTOM (AndroidManifest.xml).
const qrPrefix = "SYNCOTUTOM:"

func (q QR) Encode() string { b, _ := json.Marshal(q); return qrPrefix + string(b) }

func DecodeQR(s string) (QR, error) {
	var q QR
	s = strings.TrimSpace(s)
	if len(s) < len(qrPrefix) || !strings.EqualFold(s[:len(qrPrefix)], qrPrefix) {
		return q, errors.New("tohle není QR kód Sync OtuTom")
	}
	rest := s[len(qrPrefix):]
	if len(rest) > 4096 || json.Unmarshal([]byte(rest), &q) != nil || q.V != 1 {
		return q, errors.New("tohle není QR kód Sync OtuTom")
	}
	id, err := identity.Parse(string(q.ID))
	q.ID = id
	return q, err
}
