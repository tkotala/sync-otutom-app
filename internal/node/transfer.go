package node

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/identity"
	"github.com/tkotala/sync-otutom-app/internal/netpath"
	"github.com/tkotala/sync-otutom-app/internal/rate"
	"github.com/tkotala/sync-otutom-app/internal/wire"
)

const (
	minBlock  = 1 << 20
	maxBlock  = 16 << 20
	maxBlocks = 1 << 16
	window    = 8 << 20 // vyžádaná a nedoručená data

	StHash   = "porovnávám"
	StWait   = "čekám na zařízení"
	StRun    = "přenáším"
	StDone   = "hotovo"
	StFailed = "chyba"
)

type outgoing struct {
	id       string
	peer     identity.ID
	path     string
	name     string
	size     int64
	mod      time.Time
	bs       int64
	hashes   [][]byte
	started  time.Time
	finished time.Time
	rate     rate.Meter
	temp     bool // kopie ve vlastní složce odchozi, po odeslání se smaže

	// pod Node.mu
	state string
	err   string
	have  int64
	f     *os.File
}

type incoming struct {
	id      string
	peer    identity.ID
	name    string
	size    int64
	bs      int64
	hashes  [][]byte
	started time.Time
	rate    rate.Meter

	mu       sync.Mutex // chrání zbytek; Node.mu se uvnitř nebere
	state    string
	err      string
	f        *os.File
	part     string
	got      []bool
	asked    map[uint32]bool
	next     int
	have     int64
	bad      int
	c        *conn
	moved    time.Time
	finished time.Time
}

func (t *incoming) closeFile() {
	t.mu.Lock()
	if t.f != nil {
		t.f.Close()
		t.f = nil
	}
	t.mu.Unlock()
}

func blocks(size, bs int64) int { return int((size + bs - 1) / bs) }

// SendFile pošle soubor. Číslo přenosu vychází z obsahu, takže po restartu
// stejný soubor naváže tam, kde skončil.
func (n *Node) SendFile(to identity.ID, path, name string) error {
	return n.sendFile(to, path, name, false)
}

// OutboxFile vytvoří soubor ve vlastní složce odchozi; pošle ho SendTemp a pak smaže.
func (n *Node) OutboxFile() (*os.File, error) {
	dir := filepath.Join(n.dir, "odchozi")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return os.CreateTemp(dir, "odeslat-*")
}

func (n *Node) SendTemp(to identity.ID, path, name string) error {
	err := n.sendFile(to, path, name, true)
	if err != nil {
		os.Remove(path)
	}
	return err
}

func (n *Node) sendFile(to identity.ID, path, name string, temp bool) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return errors.New("poslat jde jen soubor")
	}
	if n.peer(to) == nil {
		return errors.New("neznámé zařízení")
	}
	if name == "" {
		name = filepath.Base(path)
	}
	t := &outgoing{temp: temp, peer: to, path: path, name: SafeName(name), size: st.Size(), mod: st.ModTime(), state: StHash, started: time.Now(), bs: minBlock}
	for t.bs < maxBlock && blocks(t.size, t.bs) > maxBlocks {
		t.bs *= 2
	}
	if blocks(t.size, t.bs) > maxBlocks {
		return errors.New("soubor je větší než 1 TB")
	}
	tmp := fmt.Sprintf("hash-%d", n.seq.Add(1))
	n.mu.Lock()
	t.id = tmp
	n.out[tmp] = t
	n.mu.Unlock()
	go func() {
		id, err := t.hash(n)
		n.mu.Lock()
		delete(n.out, tmp)
		if err != nil {
			t.state, t.err = StFailed, err.Error()
			n.out[tmp] = t
			n.mu.Unlock()
			return
		}
		if old := n.out[id]; old != nil && old.state != StDone && old.state != StFailed {
			n.mu.Unlock()
			return // stejný soubor už se posílá
		}
		t.id, t.state = id, StWait
		n.out[id] = t
		p := n.peers[to]
		var c *conn
		if p != nil {
			c = p.fast()
		}
		n.mu.Unlock()
		n.log.Log("k odeslání: %s, %d B", t.name, t.size)
		if c != nil {
			n.sendOffer(c, t)
		}
	}()
	return nil
}

func (t *outgoing) hash(n *Node) (string, error) {
	f, err := os.Open(t.path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	all := sha256.New()
	fmt.Fprintf(all, "%s|%s|%s|%d|%d|", n.id.ID, t.peer, t.name, t.size, t.bs)
	buf := make([]byte, t.bs)
	for left := t.size; left > 0; {
		if n.ctx.Err() != nil {
			return "", n.ctx.Err()
		}
		b := buf[:min(left, t.bs)]
		if _, err := io.ReadFull(f, b); err != nil {
			return "", errors.New("soubor se během čtení změnil")
		}
		h := sha256.Sum256(b)
		t.hashes = append(t.hashes, h[:])
		all.Write(h[:])
		left -= int64(len(b))
		n.mu.Lock()
		t.have = t.size - left
		n.mu.Unlock()
	}
	n.mu.Lock()
	t.have = 0
	n.mu.Unlock()
	return hex.EncodeToString(all.Sum(nil)[:8]), nil
}

func (n *Node) sendOffer(c *conn, t *outgoing) {
	c.send(wire.Msg{T: "offer", ID: t.id, File: t.name, Size: t.size, BlockSize: t.bs, Hashes: t.hashes})
}

// resume po navázání nebo změně nejlepší cesty znovu nabídne nedokončené.
func (n *Node) resume(c *conn) {
	n.tellFolders(c)
	if c.kind == netpath.Bluetooth { // jednotlivé soubory počkají na síť
		return
	}
	n.mu.Lock()
	var list []*outgoing
	for _, t := range n.out {
		if t.peer == c.p.id && (t.state == StWait || t.state == StRun) {
			list = append(list, t)
		}
	}
	n.mu.Unlock()
	for _, t := range list {
		n.sendOffer(c, t)
	}
}

func blockID(b []byte) string { return hex.EncodeToString(b) }

func (n *Node) sendBlock(c *conn, w want) error {
	t := w.t
	off := int64(w.idx) * t.bs
	b := make([]byte, min(t.bs, t.size-off))
	n.mu.Lock()
	f, st := t.f, t.state
	var err error
	if f == nil && (st == StWait || st == StRun) {
		if f, err = os.Open(t.path); err == nil {
			t.f = f
		}
	}
	n.mu.Unlock()
	if st != StWait && st != StRun {
		return nil
	}
	if err == nil {
		var fi os.FileInfo
		if fi, err = os.Stat(t.path); err == nil && (fi.Size() != t.size || !fi.ModTime().Equal(t.mod)) {
			err = errors.New("soubor se během přenosu změnil")
		}
	}
	if err == nil {
		_, err = f.ReadAt(b, off)
	}
	if err != nil {
		n.failOut(t, err.Error())
		c.send(wire.Msg{T: "abort", ID: t.id, Err: err.Error()})
		return nil
	}
	var h [12]byte
	hex.Decode(h[:8], []byte(t.id))
	binary.BigEndian.PutUint32(h[8:], w.idx)
	if err = wire.Write(c.tls, wire.Block, h[:], b); err == nil {
		t.rate.Add(len(b))
	}
	return err
}

func (n *Node) failOut(t *outgoing, why string) {
	n.mu.Lock()
	if t.state != StDone {
		t.state, t.err, t.finished = StFailed, why, time.Now()
	}
	if t.f != nil {
		t.f.Close()
		t.f = nil
	}
	n.mu.Unlock()
	n.log.Log("odeslání %s: %s", t.name, why)
}

func (n *Node) transferMsg(c *conn, m wire.Msg) {
	if m.T == "offer" {
		n.gotOffer(c, m)
		return
	}
	if m.T == "abort" { // odesílatel to vzdal
		n.mu.Lock()
		t := n.in[string(c.p.id)+m.ID]
		n.mu.Unlock()
		if t != nil {
			t.mu.Lock()
			t.fail(m.Err)
			t.mu.Unlock()
		}
		return
	}
	n.mu.Lock()
	t := n.out[m.ID]
	if t == nil || t.peer != c.p.id || t.state == StHash {
		n.mu.Unlock()
		return
	}
	if t.state == StWait && m.T == "want" {
		t.state = StRun
	}
	if m.Size > 0 && m.Size <= t.size {
		t.have = m.Size
	}
	n.mu.Unlock()
	switch m.T {
	case "want":
		for _, i := range m.Want {
			if int(i) >= len(t.hashes) {
				continue
			}
			select {
			case c.wants <- want{t, i}:
			default:
				c.close("příliš mnoho požadavků")
				return
			}
		}
	case "done":
		n.mu.Lock()
		first := t.state != StDone
		t.state, t.have, t.finished = StDone, t.size, time.Now()
		if t.f != nil {
			t.f.Close()
			t.f = nil
		}
		n.mu.Unlock()
		if first && t.temp {
			os.Remove(t.path)
		}
		if first {
			n.log.Log("odesláno: %s za %s přes %s", t.name, time.Since(t.started).Round(time.Millisecond), c.kind)
		}
	case "error":
		n.failOut(t, "druhé zařízení: "+m.Err)
	}
}

func (n *Node) gotOffer(c *conn, m wire.Msg) {
	reject := func(why string) { c.send(wire.Msg{T: "error", ID: m.ID, Err: why}) }
	if raw, err := hex.DecodeString(m.ID); err != nil || len(raw) != 8 ||
		m.BlockSize < minBlock || m.BlockSize > maxBlock || m.Size < 0 || m.Size > maxBlock*maxBlocks ||
		len(m.Hashes) != blocks(m.Size, m.BlockSize) {
		reject("vadná nabídka")
		return
	}
	for _, h := range m.Hashes {
		if len(h) != sha256.Size {
			reject("vadná nabídka")
			return
		}
	}
	key := string(c.p.id) + m.ID
	n.mu.Lock()
	dir := n.cfg.Received
	if path := n.cfg.Finished[key]; path != "" {
		if st, err := os.Stat(path); err == nil && st.Size() == m.Size {
			n.mu.Unlock()
			c.send(wire.Msg{T: "done", ID: m.ID}) // jen se ztratilo potvrzení
			return
		}
		delete(n.cfg.Finished, key)
		delete(n.in, key)
	}
	t := n.in[key]
	if t == nil {
		t = &incoming{id: m.ID, peer: c.p.id, name: SafeName(m.File), size: m.Size, bs: m.BlockSize, hashes: m.Hashes, started: time.Now(), state: StHash}
		n.in[key] = t
	}
	n.mu.Unlock()
	go n.receive(c, t, dir) // ověření rozdělaného souboru nesmí brzdit čtení ze sítě
}

// fail volat se zámkem t.mu.
func (t *incoming) fail(why string) {
	if t.state != StDone {
		t.state, t.err, t.finished = StFailed, why, time.Now()
	}
	if t.f != nil {
		t.f.Close()
		t.f = nil
	}
}

func (n *Node) receive(c *conn, t *incoming, dir string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.state == StDone {
		c.send(wire.Msg{T: "done", ID: t.id})
		return
	}
	if c.closed() {
		return // opožděná nabídka ze zaniklého spojení; platí ta z nového
	}
	t.c, t.moved, t.err, t.bad = c, time.Now(), "", 0
	t.asked = map[uint32]bool{}
	if t.f == nil {
		t.state = StHash
		if err := t.open(dir); err != nil {
			t.fail(err.Error())
			n.log.Log("příjem %s: %v", t.name, err)
			c.send(wire.Msg{T: "error", ID: t.id, Err: err.Error()})
			return
		}
		n.log.Log("příjem: %s, %d B, už mám %d B", t.name, t.size, t.have)
	}
	t.state, t.next = StRun, 0
	n.ask(t)
}

// rewire převede rozdělané příjmy ze zaniklých spojení na nejlepší živé. Příjemce
// si zbytek vyžádá sám a nespoléhá na to, že nová nabídka dorazí ve správném pořadí.
func (n *Node) rewire(p *peer) {
	n.mu.Lock()
	var list []*incoming
	for _, t := range n.in {
		if t.peer == p.id {
			list = append(list, t)
		}
	}
	n.mu.Unlock()
	for _, t := range list {
		t.mu.Lock()
		if t.state == StRun && t.f != nil && t.c.closed() {
			n.mu.Lock()
			best := p.fast()
			n.mu.Unlock()
			if best != nil {
				t.c, t.asked, t.next, t.moved = best, map[uint32]bool{}, 0, time.Now()
				n.ask(t)
			}
		}
		t.mu.Unlock()
	}
}

// open otevře dočasný soubor a zjistí, které bloky už v něm jsou v pořádku.
func (t *incoming) open(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	t.part = filepath.Join(dir, ".sync-otutom-"+t.peer.Short()+"-"+t.id+".part")
	f, err := os.OpenFile(t.part, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	t.got, t.have = make([]bool, len(t.hashes)), 0
	buf := make([]byte, t.bs)
	for i := range t.hashes {
		b := buf[:t.blockLen(i)]
		if k, _ := f.ReadAt(b, int64(i)*t.bs); k == 0 {
			break // dál už soubor nesahá
		} else if h := sha256.Sum256(b); k == len(b) && string(h[:]) == string(t.hashes[i]) {
			t.got[i] = true
			t.have += int64(len(b))
		}
	}
	t.f = f
	return nil
}

func (t *incoming) blockLen(i int) int64 { return min(t.bs, t.size-int64(i)*t.bs) }

// ask doplní okno požadavků, nebo soubor dokončí. Volat se zámkem t.mu.
func (n *Node) ask(t *incoming) {
	if t.have == t.size && !hasFalse(t.got) {
		n.finish(t)
		return
	}
	var list []uint32
	for limit := max(2, int(window/t.bs)); len(t.asked) < limit && t.next < len(t.got); t.next++ {
		if !t.got[t.next] {
			t.asked[uint32(t.next)] = true
			list = append(list, uint32(t.next))
		}
	}
	if len(list) == 0 && len(t.asked) == 0 { // chybí jen vadné bloky z dřívějška
		t.next = 0
		if t.bad > 0 {
			n.ask(t)
		}
		return
	}
	if len(list) > 0 {
		t.c.send(wire.Msg{T: "want", ID: t.id, Want: list, Size: t.have})
	}
}

func hasFalse(b []bool) bool {
	for _, x := range b {
		if !x {
			return true
		}
	}
	return false
}

func (n *Node) gotBlock(c *conn, id string, idx uint32, b []byte) {
	n.mu.Lock()
	t := n.in[string(c.p.id)+id]
	n.mu.Unlock()
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.state != StRun || t.f == nil || int(idx) >= len(t.got) {
		return
	}
	t.rate.Add(len(b))
	t.moved = time.Now()
	delete(t.asked, idx)
	if !t.got[idx] {
		h := sha256.Sum256(b)
		if string(h[:]) != string(t.hashes[idx]) || int64(len(b)) != t.blockLen(int(idx)) {
			if t.bad++; t.bad > 3 {
				t.fail("data nesouhlasí s otiskem")
				t.c.send(wire.Msg{T: "error", ID: t.id, Err: t.err})
				return
			}
		} else if _, err := t.f.WriteAt(b, int64(idx)*t.bs); err != nil {
			t.fail(err.Error())
			n.log.Log("příjem %s: %v", t.name, err)
			t.c.send(wire.Msg{T: "error", ID: t.id, Err: err.Error()})
			return
		} else {
			t.got[idx] = true
			t.have += int64(len(b))
		}
	}
	n.ask(t)
}

// finish uloží soubor pod volným názvem; existující nikdy nepřepíše. Volat se zámkem t.mu.
func (n *Node) finish(t *incoming) {
	err := t.f.Truncate(t.size)
	if err == nil {
		err = t.f.Sync()
	}
	if e := t.f.Close(); err == nil {
		err = e
	}
	t.f = nil
	var path string
	if err == nil {
		path, err = publish(t.part, filepath.Dir(t.part), t.name)
	}
	if err != nil {
		t.fail(err.Error())
		t.c.send(wire.Msg{T: "error", ID: t.id, Err: err.Error()})
		return
	}
	t.state, t.finished = StDone, time.Now()
	t.c.send(wire.Msg{T: "done", ID: t.id})
	d := time.Since(t.started)
	n.log.Log("přijato: %s, %d B za %s přes %s", filepath.Base(path), t.size, d.Round(time.Millisecond), t.c.kind)
	go func() {
		n.mu.Lock()
		if n.cfg.Finished == nil {
			n.cfg.Finished = map[string]string{}
		}
		for k := range n.cfg.Finished {
			if len(n.cfg.Finished) < 200 {
				break
			}
			delete(n.cfg.Finished, k)
		}
		n.cfg.Finished[string(t.peer)+t.id] = path
		n.mu.Unlock()
		n.save()
	}()
}

// publish si volný název nejdřív zabere (O_EXCL), pak přes něj přejmenuje.
func publish(part, dir, name string) (string, error) {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 1; i < 10000; i++ {
		path := filepath.Join(dir, name)
		if i > 1 {
			path = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", base, i, ext))
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		f.Close()
		if err = os.Rename(part, path); err != nil {
			os.Remove(path)
			return "", err
		}
		return path, nil
	}
	return "", errors.New("nenašel se volný název")
}

// stalled znovu vyžádá bloky, které se 20 s nepohnuly (například je druhá strana zahodila).
func (n *Node) stalled() {
	n.mu.Lock()
	list := make([]*incoming, 0, len(n.in))
	for _, t := range n.in {
		list = append(list, t)
	}
	n.mu.Unlock()
	for _, t := range list {
		if !t.mu.TryLock() {
			continue
		}
		dead := t.state == StRun && t.c.closed()
		if !dead && t.state == StRun && time.Since(t.moved) > 20*time.Second {
			t.asked, t.next, t.moved = map[uint32]bool{}, 0, time.Now()
			n.ask(t)
		}
		t.mu.Unlock()
		if p := n.peer(t.peer); dead && p != nil {
			n.rewire(p) // pojistka, běžně to obstará změna spojení
		}
	}
}
