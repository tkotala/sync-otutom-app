package folder

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	bolt "go.etcd.io/bbolt"
)

// Server bez rozlišení velikosti písmen: přejmenování foto -> Foto tam nejde poznat ani provést jako smazání a nový
// soubor, obě jména znamenají totéž. Proto se takové dvojice najdou předem a přejmenují.

// recase vrátí přejmenování a cesty, které na ně v tomhle kole čekají.
func (r *serverRound) recase(items map[string]*item) (out []*item, held map[string]bool, err error) {
	there, here := map[string]string{}, map[string]string{} // fold -> název, "" = je jich víc
	add := func(m map[string]string, p string) {
		k := fold(p)
		if _, twice := m[k]; twice {
			p = ""
		}
		m[k] = p
	}
	for p, it := range items {
		if it.info != nil {
			add(there, p)
		}
		if it.rec != nil && !it.rec.Del {
			add(here, p)
		}
	}
	// Obě strany už mají stejný nový název (nebo aspoň složku): co bylo srovnáno pod starým, platí dál.
	err = r.s.db.Update(func(tx *bolt.Tx) error {
		for p, it := range items {
			if it.b == nil || it.info != nil || it.rec == nil || !it.rec.Del {
				continue
			}
			a, b := there[fold(p)], here[fold(p)]
			if a == "" || b == "" || path.Dir(a) != path.Dir(b) {
				continue
			}
			q := a
			if a != b {
				q = path.Join(path.Dir(a), path.Base(p))
			}
			if q == p || q != a && q != b || items[q].b != nil {
				continue
			}
			items[q].b, it.b = it.b, nil
			j, _ := json.Marshal(items[q].b)
			if err := errors.Join(tx.Bucket(bBase).Put([]byte(q), j), tx.Bucket(bBase).Delete([]byte(p))); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	held = map[string]bool{}
	pairs := map[string]*item{}
	for k, q := range here {
		p := there[k]
		if p == "" || q == "" || p == q || path.Dir(p) != path.Dir(q) || strings.ToLower(p) != strings.ToLower(q) || r.s.stuck[q] {
			continue
		}
		if covered(r.unknown, p) || ignored(q, r.f.cfg().Ignore) {
			continue
		}
		it := &item{p: p, to: q, do: actCaseThere}
		if r.mode != Send && items[q].b != nil && items[p].b == nil { // přejmenoval server
			it = &item{p: q, to: p, do: actCaseHere}
		} else if r.mode == Recv {
			if items[p].b != nil { // přejmenovalo zařízení, na server se nic neposílá
				continue
			}
			it = &item{p: q, to: p, do: actCaseHere}
		}
		held[p], held[q] = true, true
		pairs[p], pairs[q] = it, it
	}
	if len(pairs) == 0 {
		return nil, held, nil
	}
	// Co na jedné straně ze složky zmizelo, se musí smazat ještě pod starým názvem, jinak by se to vrátilo.
	wait := map[*item]bool{}
	for p, it := range items {
		k := fold(p)
		_, a := there[k]
		_, b := here[k]
		if a && b || covered(r.unknown, p) || ignored(p, r.f.cfg().Ignore) {
			continue
		}
		for up := path.Dir(p); up != "."; up = path.Dir(up) {
			pair := pairs[up]
			if pair == nil {
				continue
			}
			if it.do = decideServer(it.rec, it.info, it.b, r.mode); it.do == actDelHere || it.do == actDelThere {
				out = append(out, it)
				wait[pair] = true
			}
			break
		}
	}
	for p, it := range pairs {
		if p == it.p && !wait[it] {
			out = append(out, it)
		}
	}
	return out, held, nil
}

// caseThere přejmenuje na serveru. Jde přes jiný název, protože nový server považuje za obsazený.
func (r *serverRound) caseThere(it *item) error {
	via := r.archive + "/" + it.to
	if err := r.mkdir(path.Dir(via)); err != nil {
		return err
	}
	a := archived{Path: it.to, Back: true}
	if err := r.s.note(via, &a); err != nil {
		return err
	}
	err := r.fs.Rename(r.ctx, it.p, via)
	if err == nil {
		if err = r.f.step("na serveru stranou"); err != nil {
			return err
		}
		if err = r.settle(via, a); errors.Is(err, errChanged) {
			err = nil
		}
	}
	if err != nil {
		if _, e := r.fs.Stat(r.ctx, via); errors.Is(e, fs.ErrNotExist) {
			return errors.Join(err, r.s.note(via, nil))
		}
		return errRetry // stranou nesmí zůstat, další kolo začne vrácením
	}
	list, err := r.fs.List(r.ctx, strings.TrimPrefix(path.Dir(it.to), "."))
	if err != nil {
		return err
	}
	for _, i := range list {
		if i.Name == path.Base(it.p) { // server si název upravuje sám, dokola to nezkoušet
			if r.s.stuck == nil {
				r.s.stuck = map[string]bool{}
			}
			r.s.stuck[it.to] = true
			return errors.New("server u názvu nezachovává velikost písmen")
		}
	}
	r.n.Add(1)
	return nil
}

// caseHere přejmenuje tady; do indexu se to dostane porovnáním s diskem jako každé jiné přejmenování.
func (r *serverRound) caseHere(it *item) error {
	f := r.f
	defer f.lock.lock(fold(it.p))()
	defer f.queueScan(it.p, it.to)
	if exactly(r.root, it.to) || !exactly(r.root, it.p) {
		return errChanged
	}
	if err := f.move(r.root, it.p, it.to); err != nil {
		return err
	}
	r.n.Add(1)
	return nil
}

// exactly: na disku je přesně tenhle název, včetně velikosti písmen.
func exactly(root *os.Root, p string) bool {
	for ; p != "."; p = path.Dir(p) {
		names, err := readNames(root, filepath.FromSlash(path.Dir(p)))
		if err != nil || !slices.Contains(names, path.Base(p)) {
			return false
		}
	}
	return true
}
