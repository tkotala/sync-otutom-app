// Package wire je rámcování protokolu: 4 B délka, 1 B druh, obsah.
package wire

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
)

const (
	JSON  byte = 1
	Block byte = 2

	MaxJSON  = 8 << 20
	MaxBlock = 12 + 16<<20
)

// Msg je řídicí zpráva; pole se používají podle T.
type Msg struct {
	T string `json:"t"`

	// hello
	Name  string   `json:"name,omitempty"`
	Port  int      `json:"port,omitempty"`
	Addrs []string `json:"addrs,omitempty"` // tipy na vlastní adresy
	Pair  bool     `json:"pair,omitempty"`
	Ver   string   `json:"ver,omitempty"`  // verze aplikace
	Plat  string   `json:"plat,omitempty"` // druh instalačky, kterou zařízení potřebuje
	Gen   int64    `json:"gen,omitempty"`  // pořadí obnovy ze zálohy; u error to, které druhá strana zná

	// párování
	Data []byte `json:"data,omitempty"`

	// přenos
	ID        string   `json:"id,omitempty"`
	File      string   `json:"file,omitempty"`
	Size      int64    `json:"size,omitempty"`
	BlockSize int64    `json:"bs,omitempty"`
	Hashes    [][]byte `json:"hashes,omitempty"`
	Want      []uint32 `json:"want,omitempty"`

	// složky
	Folder string          `json:"folder,omitempty"`
	Body   json.RawMessage `json:"body,omitempty"`

	Err string `json:"err,omitempty"`
}

var ErrTooBig = errors.New("příliš velký rámec")

func Write(w io.Writer, kind byte, parts ...[]byte) error {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	var h [5]byte
	binary.BigEndian.PutUint32(h[:4], uint32(n))
	h[4] = kind
	if _, err := w.Write(h[:]); err != nil {
		return err
	}
	for _, p := range parts {
		if _, err := w.Write(p); err != nil {
			return err
		}
	}
	return nil
}

func WriteMsg(w io.Writer, m Msg) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(b) > MaxJSON {
		return ErrTooBig
	}
	return Write(w, JSON, b)
}

// Read přečte rámec; limit JSON zmenšuje volající, dokud druhé straně nevěří.
func Read(r io.Reader, maxJSON int) (byte, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := int(binary.BigEndian.Uint32(h[:4]))
	limit := 0
	switch h[4] {
	case JSON:
		limit = maxJSON
	case Block:
		limit = MaxBlock
	default:
		return 0, nil, errors.New("neznámý druh rámce")
	}
	if n < 0 || n > limit {
		return 0, nil, ErrTooBig
	}
	b := make([]byte, n)
	_, err := io.ReadFull(r, b)
	return h[4], b, err
}

func ReadMsg(r io.Reader, max int) (Msg, error) {
	k, b, err := Read(r, max)
	if err != nil {
		return Msg{}, err
	}
	if k != JSON {
		return Msg{}, errors.New("čekala se řídicí zpráva")
	}
	var m Msg
	err = json.Unmarshal(b, &m)
	return m, err
}
