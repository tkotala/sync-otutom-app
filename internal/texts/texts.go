// Package texts převádí české hlášky jádra do jiných jazyků. Jádro mluví vždy česky, i mezi zařízeními
// různých verzí; překládá se až to, co má vidět člověk.
package texts

import (
	_ "embed"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// jadro.json: české vzory hlášek z kódu a jejich anglické znění. Úplnost hlídá TestHlaskyJadra.
//
//go:embed jadro.json
var coreJSON []byte

// Line je hláška se zástupnými místy {0}, {1}.
type Line struct {
	Cs string `json:"cs"`
	En string `json:"en"`
}

// Lang je jazyk rozhraní, jak ho dostane stránka. Texts je podle anglického znění, Core podle českých vzorů.
type Lang struct {
	Code  string            `json:"code"`
	Texts map[string]string `json:"texts,omitempty"`
	Core  [][2]string       `json:"core,omitempty"`
}

var hole = regexp.MustCompile(`\{\d\}`)

// Core vrátí hlášky od nejurčitější, obecné vzory jako „{0}: {1}“ jsou poslední.
var Core = sync.OnceValue(func() []Line {
	var l []Line
	if err := json.Unmarshal(coreJSON, &l); err != nil {
		panic(err)
	}
	size := func(s string) int { return len(hole.ReplaceAllString(s, "")) }
	slices.SortStableFunc(l, func(a, b Line) int { return size(b.Cs) - size(a.Cs) })
	return l
})

// English je angličtina, která je v aplikaci vždy.
var English = sync.OnceValue(func() *Lang {
	l := &Lang{Code: "en"}
	for _, x := range Core() {
		l.Core = append(l.Core, [2]string{x.Cs, x.En})
	}
	return l
})

// For vybere jazyk podle kódu z telefonu, počítače nebo prohlížeče; nil je čeština.
// Slovensky se zatím čte česky, ostatní anglicky.
func For(code string) *Lang {
	code, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(code)), ",")
	code, _, _ = strings.Cut(strings.ReplaceAll(code, "_", "-"), "-")
	switch code {
	case "", "cs", "sk":
		return nil
	}
	return English()
}

// Pack otevře stažený balíček: anglické znění a jeho překlad, společně pro stránku i hlášky jádra.
// Co v balíčku chybí, zůstane anglicky.
func Pack(code string, b []byte) (*Lang, error) {
	l := &Lang{Code: code}
	if err := json.Unmarshal(b, &l.Texts); err != nil {
		return nil, err
	}
	for _, x := range Core() {
		to := l.Texts[x.En]
		if to == "" {
			to = x.En
		}
		l.Core = append(l.Core, [2]string{x.Cs, to})
	}
	return l, nil
}

type pattern struct {
	re *regexp.Regexp
	to string
}

var compiled sync.Map // *Lang → []pattern

func (l *Lang) patterns() []pattern {
	if p, ok := compiled.Load(l); ok {
		return p.([]pattern)
	}
	out := []pattern{}
	for _, x := range l.Core {
		q := regexp.QuoteMeta(x[0])
		q = regexp.MustCompile(`\\\{\d\\\}`).ReplaceAllString(q, "(.*)")
		out = append(out, pattern{regexp.MustCompile("(?s)^" + q + "$"), x[1]})
	}
	compiled.Store(l, out)
	return out
}

// Say přeloží hlášku jádra stejně jako H() na stránce; neznámá zůstane, jak je.
func (l *Lang) Say(s string) string {
	if l == nil || s == "" {
		return s
	}
	for _, p := range l.patterns() {
		m := p.re.FindStringSubmatch(s)
		if m == nil {
			continue
		}
		return hole.ReplaceAllStringFunc(p.to, func(h string) string {
			i, _ := strconv.Atoi(strings.Trim(h, "{}"))
			if i+1 >= len(m) {
				return h
			}
			return l.Say(m[i+1])
		})
	}
	return s
}
