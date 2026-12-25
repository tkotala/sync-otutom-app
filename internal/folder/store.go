package folder

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"time"

	bolt "go.etcd.io/bbolt"
)

var (
	bFiles = []byte("files") // cesta -> record
	bSeq   = []byte("seq")   // pořadí změny -> cesta
	bNeed  = []byte("need")  // cesta 0 zařízení -> Entry, který místní verze nepřekonává
	bHash  = []byte("hash")  // otisk obsahu + cesta
	bFold  = []byte("fold")  // fold(cesta) -> cesta
	bMeta  = []byte("meta")
)

// record je místní stav cesty.
type record struct {
	Entry
	Seq   uint64      `json:"q"`
	DMod  int64       `json:"t,omitempty"` // čas na disku; 0 = nejistý, znovu přečíst obsah
	DChg  int64       `json:"c,omitempty"` // systémový čas změny na disku; 0 = neznámý
	Local bool        `json:"l,omitempty"` // jen přijímat: změna, která se nehlásí
	mode  fs.FileMode // práva nahrazovaného souboru
	hide  bool        // nahrazovaný soubor je ve Windows skrytý
}

type tracker struct {
	Replica string `json:"r"`
	Seq     uint64 `json:"s"`
}

type meta struct {
	Folder  string `json:"folder"`
	Replica string `json:"replica"`
}

type store struct {
	db   *bolt.DB
	meta meta
}

// knownReplica přečte z indexu, kterou replikou složky jsme; "" = index není nebo je k jiné složce.
func knownReplica(file, folder string) (string, error) {
	if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	db, err := bolt.Open(file, 0o600, &bolt.Options{Timeout: 5 * time.Second, NoFreelistSync: true, FreelistType: bolt.FreelistMapType})
	if err != nil {
		return "", err
	}
	defer db.Close()
	var m meta
	db.View(func(tx *bolt.Tx) error {
		if b := tx.Bucket(bMeta); b != nil {
			json.Unmarshal(b.Get([]byte("meta")), &m)
		}
		return nil
	})
	if m.Folder != folder {
		return "", nil
	}
	return m.Replica, nil
}

// openStore otevře index; nesouhlasí-li s očekávanou složkou nebo replikou, začne nový.
func openStore(file, folder, replica string) (*store, error) {
	db, err := bolt.Open(file, 0o600, &bolt.Options{Timeout: 5 * time.Second, NoFreelistSync: true, FreelistType: bolt.FreelistMapType})
	if err != nil {
		return nil, err
	}
	db.MaxBatchDelay = 5 * time.Millisecond
	s := &store{db: db}
	db.View(func(tx *bolt.Tx) error {
		if b := tx.Bucket(bMeta); b != nil {
			json.Unmarshal(b.Get([]byte("meta")), &s.meta)
		}
		return nil
	})
	if s.meta.Folder == folder && s.meta.Replica != "" && s.meta.Replica == replica {
		return s, nil
	}
	db.Close()
	if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if db, err = bolt.Open(file, 0o600, &bolt.Options{Timeout: 5 * time.Second, NoFreelistSync: true, FreelistType: bolt.FreelistMapType}); err != nil {
		return nil, err
	}
	db.MaxBatchDelay = 5 * time.Millisecond
	var r [8]byte
	rand.Read(r[:])
	s = &store{db: db, meta: meta{folder, hex.EncodeToString(r[:])}}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{bFiles, bSeq, bNeed, bHash, bFold, bMeta} {
			if _, err := tx.CreateBucket(b); err != nil {
				return err
			}
		}
		j, _ := json.Marshal(s.meta)
		return tx.Bucket(bMeta).Put([]byte("meta"), j)
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func be(n uint64) []byte { return binary.BigEndian.AppendUint64(nil, n) }

func getNum(tx *bolt.Tx, k string) int64 {
	b := tx.Bucket(bMeta).Get([]byte(k))
	if len(b) != 8 {
		return 0
	}
	return int64(binary.BigEndian.Uint64(b))
}

func addNum(tx *bolt.Tx, k string, d int64) error {
	if d == 0 {
		return nil
	}
	return tx.Bucket(bMeta).Put([]byte(k), be(uint64(getNum(tx, k)+d)))
}

func lastSeq(tx *bolt.Tx) uint64 { return uint64(getNum(tx, "seq")) }

// nextSeq roste i po obnově staršího indexu ze zálohy, proto vychází z času.
func nextSeq(tx *bolt.Tx) (uint64, error) {
	n := max(lastSeq(tx)+1, uint64(time.Now().UnixMicro()))
	return n, tx.Bucket(bMeta).Put([]byte("seq"), be(n))
}

func get(tx *bolt.Tx, p string) *record {
	b := tx.Bucket(bFiles).Get([]byte(p))
	if b == nil {
		return nil
	}
	r := &record{}
	if json.Unmarshal(b, r) != nil {
		return nil
	}
	r.Path = p
	return r
}

func hashKey(r *record) []byte { return append([]byte(r.key()), r.Path...) }

func unlink(tx *bolt.Tx, r *record) error {
	err := tx.Bucket(bSeq).Delete(be(r.Seq))
	if r.file() {
		err = errors.Join(err, tx.Bucket(bHash).Delete(hashKey(r)), addNum(tx, "files", -1), addNum(tx, "bytes", -r.Size))
	}
	if !r.Del {
		if k := []byte(fold(r.Path)); string(tx.Bucket(bFold).Get(k)) == r.Path {
			err = errors.Join(err, tx.Bucket(bFold).Delete(k))
		}
	}
	return err
}

// put uloží nový stav cesty s novým pořadovým číslem. bump = je to nová změna této repliky.
func (s *store) put(tx *bolt.Tx, r *record, bump bool) error {
	if old := get(tx, r.Path); old != nil {
		if err := unlink(tx, old); err != nil {
			return err
		}
	}
	seq, err := nextSeq(tx)
	if err != nil {
		return err
	}
	r.Seq = seq
	if bump {
		r.V = r.V.with(s.meta.Replica, seq)
	}
	p := []byte(r.Path)
	if err = errors.Join(s.raw(tx, r), tx.Bucket(bSeq).Put(be(seq), p)); err != nil {
		return err
	}
	if !r.Del {
		if err = tx.Bucket(bFold).Put([]byte(fold(r.Path)), p); err != nil {
			return err
		}
	}
	if r.file() {
		return errors.Join(tx.Bucket(bHash).Put(hashKey(r), []byte{1}), addNum(tx, "files", 1), addNum(tx, "bytes", r.Size))
	}
	return nil
}

// raw přepíše záznam beze změny pořadí; jen pro místní údaje o disku.
func (s *store) raw(tx *bolt.Tx, r *record) error {
	j, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return tx.Bucket(bFiles).Put([]byte(r.Path), j)
}

// forget záznam úplně zapomene, jako by cestu složka nikdy neznala.
func (s *store) forget(tx *bolt.Tx, p string) error {
	r := get(tx, p)
	if r == nil {
		return nil
	}
	return errors.Join(unlink(tx, r), tx.Bucket(bFiles).Delete([]byte(p)))
}

func needKey(p, peer string) []byte { return []byte(p + "\x00" + peer) }

type remote struct {
	peer string
	Entry
}

func needs(tx *bolt.Tx, p string) []remote {
	var out []remote
	pre := needKey(p, "")
	c := tx.Bucket(bNeed).Cursor()
	for k, v := c.Seek(pre); bytes.HasPrefix(k, pre); k, v = c.Next() {
		r := remote{peer: string(k[len(pre):])}
		if json.Unmarshal(v, &r.Entry) == nil {
			r.Path = p
			out = append(out, r)
		}
	}
	return out
}

func eachRecord(tx *bolt.Tx, dir string, f func(*record) error) error {
	c := tx.Bucket(bFiles).Cursor()
	visit := func(k, v []byte) error {
		r := &record{}
		if err := json.Unmarshal(v, r); err != nil {
			return err
		}
		r.Path = string(k)
		return f(r)
	}
	if dir != "" {
		if v := tx.Bucket(bFiles).Get([]byte(dir)); v != nil {
			if err := visit([]byte(dir), v); err != nil {
				return err
			}
		}
		dir += "/"
	}
	for k, v := c.Seek([]byte(dir)); k != nil && bytes.HasPrefix(k, []byte(dir)); k, v = c.Next() {
		if err := visit(k, v); err != nil {
			return err
		}
	}
	return nil
}

func getTracker(tx *bolt.Tx, peer string) (t tracker) {
	json.Unmarshal(tx.Bucket(bMeta).Get([]byte("peer:"+peer)), &t)
	return
}

func putTracker(tx *bolt.Tx, peer string, t tracker) error {
	j, _ := json.Marshal(t)
	return tx.Bucket(bMeta).Put([]byte("peer:"+peer), j)
}

// dropNeeds zapomene, co zařízení nabízelo.
func dropNeeds(tx *bolt.Tx, peer string) error {
	suffix := []byte("\x00" + peer)
	var keys [][]byte
	c := tx.Bucket(bNeed).Cursor()
	for k, _ := c.First(); k != nil; k, _ = c.Next() {
		if bytes.HasSuffix(k, suffix) {
			keys = append(keys, bytes.Clone(k))
		}
	}
	for _, k := range keys {
		if err := tx.Bucket(bNeed).Delete(k); err != nil {
			return err
		}
	}
	return nil
}
