package node

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// Logy podle společných pravidel všech aplikací: průběžný log je v soukromé složce aplikace, do zvolené složky
// (<Kam>/Sync OtuTom/<Zařízení> RRRR-MM-DD.log.txt) se připisuje nejvýš jednou za půl hodiny, po chybě a po pádu hned.

const (
	ringSize  = 600
	logMax    = 1900 << 10 // za den; s poslední dávkou řádků do 2 MB
	logBatch  = 64 << 10
	logDays   = 7 // kolik dnů, kdy aplikace běžela, výchozí
	logEvery  = 30 * time.Minute
	logUrgent = 5 * time.Minute // při opakovaných chybách nejvýš takhle často
	logEnd    = "konec"
	logExt    = ".log.txt"
	dayFmt    = "2006-01-02"
	appName   = "Sync OtuTom"
)

type LogConfig struct {
	Off  bool   `json:"off,omitempty"`
	Dir  string `json:"dir"`  // hlavní složka, podsložku s názvem aplikace si přidá sama
	Days int    `json:"days"` // kolik dnů provozu nechat
}

type LogState struct {
	LogConfig
	Path string    `json:"path"` // kam se opravdu píše
	Err  string    `json:"err,omitempty"`
	Sent time.Time `json:"sent,omitzero"`
}

type logger struct {
	mu     sync.Mutex
	ring   []string
	name   string
	c      LogConfig
	err    string
	drop   int
	last   string // poslední hláška a kolikrát se zopakovala
	same   int
	fresh  bool      // přibylo něco, co ve sdílené složce není
	urgent bool      // je mezi tím chyba
	at     time.Time // kdy se naposledy psalo do sdílené složky
	closed bool

	ver   string
	priv  string        // soukromá složka
	every time.Duration // jak často do sdílené složky
	ch    chan logLine
	done  chan struct{}
	wake  chan struct{}
	files sync.Mutex // soukromé soubory
	out   sync.Mutex // sdílená složka; nedostupná síťová smí stát
}

type logLine struct {
	at   time.Time
	text string
	ack  chan struct{}
}

// logSent je v soukromé složce: kolik z kterého dne už sdílená složka má.
type logSent struct {
	At   time.Time          `json:"at"`
	Days map[string]logPart `json:"days"`
}

type logPart struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

func newLogger(name, ver, priv string, c LogConfig, every time.Duration) *logger {
	l := &logger{name: name, ver: ver, c: c, priv: priv, every: every,
		ch: make(chan logLine, 2000), done: make(chan struct{}), wake: make(chan struct{}, 1)}
	if l.at = l.sent().At; !l.ended() {
		l.at, l.fresh = time.Time{}, true
	}
	go l.run()
	go l.publisher()
	return l
}

// ended: minulý běh skončil řádně, nebo žádný nebyl.
func (l *logger) ended() bool {
	days := logDates(l.priv, "")
	if len(days) == 0 {
		return true
	}
	b, err := os.ReadFile(l.own(days[0]))
	return err != nil || strings.HasSuffix(string(b), " "+logEnd+"\n")
}

func (l *logger) own(day string) string { return filepath.Join(l.priv, day+logExt) }

func shared(name string, c LogConfig, day string) string {
	return filepath.Join(logRoot(c.Dir), SafeName(name)+" "+day+logExt)
}

func (l *logger) sent() (s logSent) {
	if b, err := os.ReadFile(filepath.Join(l.priv, "odeslano.json")); err == nil {
		json.Unmarshal(b, &s)
	}
	if s.Days == nil {
		s.Days = map[string]logPart{}
	}
	return
}

func (l *logger) config() (string, LogConfig) { l.mu.Lock(); defer l.mu.Unlock(); return l.name, l.c }

// logRoot je složka aplikace v hlavní složce logů. Vybral-li uživatel rovnou ji, podruhé se nepřidává.
func logRoot(dir string) string {
	if strings.EqualFold(filepath.Base(dir), appName) {
		return dir
	}
	return filepath.Join(dir, appName)
}

func (l *logger) set(name string, c LogConfig) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.name, l.c, l.err, l.drop = name, c, "", 0
}

func (l *logger) state() LogState {
	name, c := l.config()
	l.mu.Lock()
	defer l.mu.Unlock()
	return LogState{c, filepath.Dir(shared(name, c, "")), l.err, l.at}
}

func (l *logger) Log(format string, a ...any)  { l.add(false, format, a...) }
func (l *logger) Fail(format string, a ...any) { l.add(true, format, a...) }

func (l *logger) add(urgent bool, format string, a ...any) {
	now := time.Now()
	text := strings.ReplaceAll(fmt.Sprintf(format, a...), "\n", " ")
	l.mu.Lock()
	defer l.mu.Unlock()
	if text == l.last {
		l.same++
		return
	}
	l.repeated(now)
	l.last = text
	l.put(now, text)
	if urgent {
		l.urgent = true
		poke(l.wake)
	}
}

// repeated zapíše, kolikrát se poslední hláška zopakovala. Volat se zámkem.
func (l *logger) repeated(now time.Time) {
	if n := l.same; n > 0 {
		l.same = 0
		l.put(now, fmt.Sprintf("předchozí řádek ještě %d×", n))
	}
}

func (l *logger) put(now time.Time, text string) {
	line := now.Format("2006-01-02 15:04:05.000 ") + text
	if l.ring = append(l.ring, line); len(l.ring) > ringSize {
		l.ring = append([]string(nil), l.ring[len(l.ring)-ringSize:]...)
	}
	if l.c.Off || l.closed {
		return
	}
	select {
	case l.ch <- logLine{at: now, text: line + "\n"}:
		l.fresh = true
	default:
		l.drop++
		l.err = fmt.Sprintf("log nejde zapisovat dost rychle, vynecháno řádků: %d", l.drop)
	}
}

func (l *logger) lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.ring...)
}

// run píše do soukromé složky; co je připravené do téhož dne, naráz.
func (l *logger) run() {
	defer close(l.done)
	day, text := "", ""
	flush := func() {
		if text == "" {
			return
		}
		if err := l.write(day, text); err != nil {
			l.fail("log nejde zapsat: ", err)
		}
		text = ""
	}
	for x := range l.ch {
		if x.ack != nil {
			flush()
			close(x.ack)
			continue
		}
		if d := x.at.Format(dayFmt); d != day || len(text) > logBatch {
			flush()
			day = d
		}
		if text += x.text; len(l.ch) == 0 {
			flush()
		}
	}
	flush()
}

func (l *logger) fail(what string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.err = what + err.Error()
}

func (l *logger) write(day, text string) error {
	l.files.Lock()
	defer l.files.Unlock()
	name, c := l.config()
	if err := os.MkdirAll(l.priv, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(l.own(day), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() >= logMax {
		return err
	}
	if st.Size() == 0 { // první řádek dne; starší dny v aplikaci už nejsou potřeba
		text = fmt.Sprintf("%s | %s | %s | %s/%s\n", appName, l.ver, name, runtime.GOOS, runtime.GOARCH) + text
		days := logDates(l.priv, "")
		for _, d := range days[min(c.Days, len(days)):] {
			os.Remove(l.own(d))
		}
	}
	if st.Size()+int64(len(text)) >= logMax {
		text += "(denní limit logu je vyčerpaný, další řádky dnes chybí)\n"
	}
	_, err = f.WriteString(text)
	return err
}

// logDates vrátí dny, ze kterých je ve složce log s danou předponou, od nejnovějšího. Jiné soubory nevidí.
func logDates(dir, prefix string) (days []string) {
	list, _ := os.ReadDir(dir)
	for _, e := range list {
		rest, ok := strings.CutPrefix(e.Name(), prefix)
		day, ok2 := strings.CutSuffix(rest, logExt)
		if t, err := time.Parse(dayFmt, day); ok && ok2 && err == nil && t.Format(dayFmt) == day && e.Type().IsRegular() {
			days = append(days, day)
		}
	}
	slices.Sort(days)
	slices.Reverse(days)
	return
}

// publisher připisuje do sdílené složky ve vlastním vlákně: nedostupná síťová složka nesmí nic zdržet.
func (l *logger) publisher() {
	tick := time.NewTicker(min(time.Minute, l.every/3))
	defer tick.Stop()
	for {
		select {
		case <-l.done:
			return
		case <-l.wake:
		case <-tick.C:
		}
		l.mu.Lock()
		wait := l.every
		if l.urgent {
			wait = min(wait, logUrgent)
		}
		now := l.fresh && time.Since(l.at) >= wait
		l.mu.Unlock()
		if now {
			l.publish()
		}
	}
}

// publish dopíše do sdílené složky všechno, co v ní chybí.
func (l *logger) publish() error {
	l.mu.Lock()
	if l.c.Off || l.closed {
		l.fresh = false
		l.mu.Unlock()
		return nil
	}
	l.repeated(time.Now())
	l.mu.Unlock()
	ack := make(chan struct{})
	if !l.ask(ack) {
		return nil
	}
	<-ack
	l.out.Lock()
	defer l.out.Unlock()
	l.mu.Lock()
	name, c := l.name, l.c
	l.fresh, l.urgent = false, false
	l.mu.Unlock()
	s := l.sent()
	days := logDates(l.priv, "")
	slices.Reverse(days)
	var err error
	for _, d := range days {
		if err = l.copyDay(name, c, d, &s); err != nil {
			break
		}
	}
	for d := range s.Days {
		if !slices.Contains(days, d) {
			delete(s.Days, d)
		}
	}
	s.At = time.Now()
	b, _ := json.Marshal(s)
	if e := os.WriteFile(filepath.Join(l.priv, "odeslano.json"), b, 0o600); err == nil {
		err = e
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.at = s.At
	if l.err = ""; err != nil {
		l.fresh = true
		l.err = "log nejde uložit do zvolené složky: " + err.Error()
	}
	return err
}

// ask zařadí značku za řádky, které už čekají na zápis. Při plné frontě počká, zámek přitom nedrží.
func (l *logger) ask(ack chan struct{}) bool {
	for {
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			return false
		}
		select {
		case l.ch <- logLine{ack: ack}:
			l.mu.Unlock()
			return true
		default:
		}
		l.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
}

func (l *logger) copyDay(name string, c LogConfig, day string, s *logSent) error {
	in, err := os.Open(l.own(day))
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	part, to := s.Days[day], shared(name, c, day)
	if part.Path != "" && part.Path != to && day != time.Now().Format(dayFmt) {
		return nil // starší dny zůstávají tam, kam se psaly
	}
	if part.Path == to && part.Size == st.Size() {
		return nil // hotovo; kdo si soubor smazal, tomu se nevrací
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	_, err = os.Stat(to)
	first := errors.Is(err, os.ErrNotExist)
	if first || part.Path != to {
		part = logPart{Path: to}
	}
	f, err := os.OpenFile(to, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err = in.Seek(part.Size, io.SeekStart); err == nil {
		var n int64
		n, err = io.Copy(f, io.LimitReader(in, st.Size()-part.Size))
		part.Size += n
		s.Days[day] = part
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil && first { // nový den: nechat posledních c.Days dnů, kdy tu aplikace běžela
		days := logDates(filepath.Dir(to), SafeName(name)+" ")
		for _, d := range days[min(c.Days, len(days)):] {
			os.Remove(shared(name, c, d))
		}
	}
	return err
}

// clean smaže logy tohoto zařízení ve zvolené složce i v aplikaci.
func (l *logger) clean() (n int, err error) {
	l.out.Lock()
	defer l.out.Unlock()
	l.files.Lock()
	defer l.files.Unlock()
	name, c := l.config()
	for _, d := range logDates(logRoot(c.Dir), SafeName(name)+" ") {
		if e := os.Remove(shared(name, c, d)); e != nil {
			err = e
		} else {
			n++
		}
	}
	for _, d := range logDates(l.priv, "") {
		os.Remove(l.own(d))
	}
	os.Remove(filepath.Join(l.priv, "odeslano.json"))
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ring, l.last, l.same, l.fresh, l.urgent, l.at = nil, "", 0, false, false, time.Now()
	return
}

// close dopíše zbytek do aplikace; do sdílené složky se dostane po příštím startu.
func (l *logger) close() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.repeated(time.Now())
	l.put(time.Now(), logEnd)
	l.closed = true
	close(l.ch)
	l.mu.Unlock()
	select {
	case <-l.done:
	case <-time.After(time.Second):
	}
}

func poke(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// SafeName vrátí název použitelný ve Windows, Linuxu i Androidu.
func SafeName(s string) string {
	s = strings.ReplaceAll(s, "\\", "/")
	s = s[strings.LastIndex(s, "/")+1:]
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, s)
	s = strings.TrimRight(strings.TrimSpace(s), ". ")
	for len(s) > 180 {
		r := []rune(s)
		s = string(r[1:]) // zachovat příponu
	}
	base, _, _ := strings.Cut(strings.ToUpper(s), ".")
	switch base {
	case "", "CON", "PRN", "AUX", "NUL", "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		s = "_" + s
	}
	return s
}
