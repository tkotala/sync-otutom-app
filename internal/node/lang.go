package node

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/texts"
)

// Jazyky rozhraní. Čeština a angličtina jsou v aplikaci, ostatní se stáhnou z webu, vždy jen ten vybraný.
// Seznam balíčků je podepsaný klíčem vydání a balíček platí jen s otiskem ze seznamu.

const (
	langListMax = 256 << 10
	langPackMax = 1 << 20
)

var langCode = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z0-9]{2,8}){0,2}$`)

type langFile struct {
	Name string `json:"nazev"` // jak si jazyk říká sám
	Size int64  `json:"velikost"`
	SHA  string `json:"sha256"`
}

type langList struct {
	V     string              `json:"verze"`
	Langs map[string]langFile `json:"jazyky"`
	Sig   []byte              `json:"podpis"`
}

// signed je podepsaný text; stejný skládá jazyky/balicky.py.
func (l *langList) signed() []byte {
	s := "sync-otutom jazyky\n" + l.V + "\n"
	codes := make([]string, 0, len(l.Langs))
	for k := range l.Langs {
		codes = append(codes, k)
	}
	slices.Sort(codes)
	for _, k := range codes {
		f := l.Langs[k]
		s += fmt.Sprintf("%s %d %s %s\n", k, f.Size, f.SHA, f.Name)
	}
	return []byte(s)
}

func readLangs(b []byte) *langList {
	var l *langList
	if json.Unmarshal(b, &l) != nil || l == nil || !versionForm.MatchString(l.V) || !ed25519.Verify(releaseKey, l.signed(), l.Sig) {
		return nil
	}
	return l
}

// LangInfo je jazyk na výběr.
type LangInfo struct {
	Code string `json:"code"`
	Name string `json:"name"`
	Size int64  `json:"size,omitempty"` // 0 = je přímo v aplikaci
	Have bool   `json:"have"`
}

// LangOffer je nabídka jazyků; Err říká, proč v ní ty z webu chybí.
type LangOffer struct {
	Langs []LangInfo `json:"langs"`
	Err   string     `json:"err,omitempty"`
}

func (n *Node) langPath(name string) string { return filepath.Join(n.dir, "jazyky", name+".json") }

func (n *Node) langWeb(name string, limit int64) ([]byte, error) {
	if !n.internetOK() {
		return nil, errors.New("internet je vypnutý")
	}
	ctx, cancel := context.WithTimeout(n.ctx, time.Minute)
	defer cancel()
	r, err := n.webGet(ctx, strings.TrimSuffix(updateSites[0].url, "/verze.json")+"/jazyky/"+name+".json", 0)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = errors.New("nečekaná data")
	}
	return b, err
}

// langSave zapíše celý soubor, nebo nechá ten dosavadní.
func (n *Node) langSave(name string, b []byte) error {
	p := n.langPath(name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(p+".tmp", b, 0o600); err != nil {
		return err
	}
	return rename(p+".tmp", p)
}

// langStored je naposledy uložený seznam, nil = žádný platný.
func (n *Node) langStored() *langList {
	b, err := os.ReadFile(n.langPath("seznam"))
	if err != nil {
		return nil
	}
	return readLangs(b)
}

// langNew stáhne seznam. Starší, než už tu je, nepřijme.
func (n *Node) langNew() (*langList, []byte, error) {
	b, err := n.langWeb("seznam", langListMax)
	if err != nil {
		return nil, nil, err
	}
	l := readLangs(b)
	if l == nil {
		return nil, nil, errors.New("seznam jazyků nemá platný podpis")
	}
	if old := n.langStored(); old != nil && l.V < old.V {
		return nil, nil, errors.New("seznam jazyků je starší než ten, který tu už je")
	}
	return l, b, nil
}

// loadPack přečte uložený balíček a ověří ho proti seznamu.
func (n *Node) loadPack(l *langList, code string) *texts.Lang {
	if l == nil || !langCode.MatchString(code) {
		return nil
	}
	b, err := os.ReadFile(n.langPath(code))
	if err != nil {
		return nil
	}
	p, _ := openPack(l, code, b)
	return p
}

func openPack(l *langList, code string, b []byte) (*texts.Lang, error) {
	f, ok := l.Langs[code]
	sum := sha256.Sum256(b)
	if !ok || int64(len(b)) != f.Size || hex.EncodeToString(sum[:]) != f.SHA {
		return nil, errors.New("jazykový balíček nesouhlasí s otiskem")
	}
	return texts.Pack(code, b)
}

// Languages je nabídka jazyků; bez internetu to, co tu už je.
func (n *Node) Languages() LangOffer {
	var o LangOffer
	out := []LangInfo{{Code: "cs", Name: "Čeština", Have: true}, {Code: "en", Name: "English", Have: true}}
	n.langMu.Lock()
	defer n.langMu.Unlock()
	old := n.langStored()
	l, _, err := n.langNew()
	if err != nil {
		n.log.Log("jazyky: seznam nejde stáhnout: %v", err)
		l, o.Err = old, human(err)
	}
	if l == nil {
		l = &langList{}
	}
	for k, f := range l.Langs {
		if k != "cs" && k != "en" && langCode.MatchString(k) {
			have := n.loadPack(old, k) != nil
			if err == nil || have {
				out = append(out, LangInfo{Code: k, Name: f.Name, Size: f.Size, Have: have})
			}
		}
	}
	slices.SortFunc(out, func(a, b LangInfo) int { return strings.Compare(a.Code, b.Code) })
	o.Langs = out
	return o
}

// SetLang vybere jazyk a když tu ještě není, stáhne ho. Prázdný = podle telefonu nebo počítače.
func (n *Node) SetLang(code string) error {
	var pack *texts.Lang
	if code != "" && code != "cs" && code != "en" {
		if !langCode.MatchString(code) {
			return errors.New("neznámý jazyk")
		}
		n.langMu.Lock()
		defer n.langMu.Unlock()
		if pack = n.loadPack(n.langStored(), code); pack == nil {
			var err error
			if pack, err = n.langFetch(code); err != nil {
				return fmt.Errorf("jazyk nejde stáhnout: %w", err)
			}
		}
	}
	n.mu.Lock()
	n.cfg.Lang, n.pack = code, pack
	n.mu.Unlock()
	n.save()
	return nil
}

// langFetch stáhne seznam a balíček a uloží oboje. Volat s langMu.
func (n *Node) langFetch(code string) (*texts.Lang, error) {
	l, list, err := n.langNew()
	if err != nil {
		return nil, err
	}
	f, ok := l.Langs[code]
	if !ok {
		return nil, errors.New("neznámý jazyk")
	}
	if f.Size > langPackMax {
		return nil, errors.New("nečekaná data")
	}
	b, err := n.langWeb(code, langPackMax)
	if err != nil {
		return nil, err
	}
	p, err := openPack(l, code, b)
	if err != nil {
		return nil, err
	}
	if err := n.langSave(code, b); err != nil {
		return nil, err
	}
	if err := n.langSave("seznam", list); err != nil {
		return nil, err
	}
	n.log.Log("jazyk %s je stažený, %d B", code, len(b))
	return p, nil
}

// langRefresh po dotazu na novou verzi vymění vybraný balíček, když je na webu novější.
func (n *Node) langRefresh() {
	n.mu.Lock()
	code := n.cfg.Lang
	n.mu.Unlock()
	if code == "" || code == "cs" || code == "en" {
		return
	}
	n.langMu.Lock()
	defer n.langMu.Unlock()
	l, _, err := n.langNew()
	if err == nil && n.loadPack(l, code) != nil {
		return // beze změny
	}
	var p *texts.Lang
	if err == nil {
		p, err = n.langFetch(code)
	}
	if err != nil {
		n.log.Log("jazyky: %s nejde obnovit: %v", code, err)
		return
	}
	n.mu.Lock()
	if n.cfg.Lang == code {
		n.pack = p
	}
	n.mu.Unlock()
}

// Lang je jazyk rozhraní, nil = čeština. system je jazyk telefonu, počítače nebo prohlížeče.
func (n *Node) Lang(system string) *texts.Lang {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case n.pack != nil:
		return n.pack
	case n.cfg.Lang != "":
		return texts.For(n.cfg.Lang)
	}
	return texts.For(system)
}
