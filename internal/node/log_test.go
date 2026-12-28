package node

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func testLogger(t *testing.T, every time.Duration) (*logger, string) {
	d := t.TempDir()
	l := newLogger("Telefon", "1.0", filepath.Join(d, "priv"), LogConfig{Dir: filepath.Join(d, "Logy"), Days: 7}, every)
	t.Cleanup(l.close)
	return l, filepath.Join(d, "Logy", appName)
}

func names(dir string) (out []string) {
	list, _ := os.ReadDir(dir)
	for _, e := range list {
		out = append(out, e.Name())
	}
	return
}

// Osm dnů provozu s mezerami: zůstane sedm, cizí soubory beze změny a každý den má celý obsah.
func TestLogDnyProvozu(t *testing.T) {
	l, dir := testLogger(t, time.Hour)
	os.MkdirAll(dir, 0o755)
	foreign := []string{"Tablet 2026-01-01.log.txt", "Telefon 2.txt", "Telefon 2026-01-01.log", "Telefon 2 2026-01-01.log.txt", "poznámka.txt"}
	for _, n := range foreign {
		os.WriteFile(filepath.Join(dir, n), []byte("cizí"), 0o644)
	}
	run := []string{"2026-03-02", "2026-03-03", "2026-03-06", "2026-03-20", "2026-05-01", "2026-05-02", "2026-08-09", "2026-08-10"}
	for _, d := range run {
		at, _ := time.ParseInLocation(dayFmt, d, time.Local)
		l.ch <- logLine{at: at, text: "řádek " + d + "\n"}
		if err := l.publish(); err != nil {
			t.Fatal(err)
		}
	}
	want := slices.Clone(foreign)
	for _, d := range run[1:] {
		want = append(want, "Telefon "+d+logExt)
		b, _ := os.ReadFile(filepath.Join(dir, "Telefon "+d+logExt))
		if s := string(b); !strings.HasPrefix(s, "Sync OtuTom | 1.0 | Telefon | ") || strings.Count(s, "řádek "+d) != 1 {
			t.Errorf("%s: %q", d, s)
		}
	}
	slices.Sort(want)
	if got := names(dir); !slices.Equal(got, want) {
		t.Fatalf("zůstalo %q\nčekám %q", got, want)
	}
	if n, err := l.clean(); n != 7 || err != nil {
		t.Fatalf("smazáno %d, %v", n, err)
	}
	slices.Sort(foreign)
	if got := names(dir); !slices.Equal(got, foreign) {
		t.Fatalf("po smazání zůstalo %q", got)
	}
}

// Bez chyb se soubor za jedno období změní nejvýš jednou, chyba se zapíše hned a nic se neztratí ani nezdvojí.
func TestLogZapisy(t *testing.T) {
	l, dir := testLogger(t, 1200*time.Millisecond)
	p := filepath.Join(dir, "Telefon "+time.Now().Format(dayFmt)+logExt)
	size, changes := int64(-1), 0
	look := func() {
		if st, err := os.Stat(p); err == nil && st.Size() != size {
			size = st.Size()
			changes++
		}
	}
	for i := range 60 {
		l.Log("krok %d.", i)
		time.Sleep(50 * time.Millisecond)
		look()
	}
	if changes < 2 || changes > 4 {
		t.Errorf("za 3 s se soubor změnil %d×, období je 1,2 s", changes)
	}
	l.Log("krok 59.")
	l.Log("krok 59.")
	if err := l.publish(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	s := string(b)
	for i := range 60 {
		if n := strings.Count(s, " krok "+itoa(i)+"."); n != 1 {
			t.Errorf("krok %d je v souboru %d×", i, n)
		}
	}
	if !strings.Contains(s, "předchozí řádek ještě 2×") {
		t.Error("opakované hlášky se neslučují")
	}
}

func itoa(i int) string {
	if i < 10 {
		return string(rune('0' + i))
	}
	return itoa(i/10) + itoa(i%10)
}

func TestLogChybaHned(t *testing.T) {
	l, dir := testLogger(t, time.Hour)
	l.publish()
	l.mu.Lock()
	l.at = time.Now().Add(-logUrgent - time.Second)
	l.mu.Unlock()
	has := func(x string) bool {
		b, _ := os.ReadFile(filepath.Join(dir, "Telefon "+time.Now().Format(dayFmt)+logExt))
		return strings.Contains(string(b), x)
	}
	l.Log("běžná")
	time.Sleep(300 * time.Millisecond)
	if has("běžná") {
		t.Error("běžný řádek má počkat")
	}
	l.Fail("vážná")
	until(t, "chyba ve složce", 3*time.Second, func() bool { return has("vážná") && has("běžná") })
	l.Fail("druhá")
	time.Sleep(300 * time.Millisecond)
	if has("druhá") {
		t.Error("opakované chyby smějí nejvýš jednou za pět minut")
	}
}

// Vypnuto: nic nepřibývá a nic nezmizí. Zapnutí jinam nechá staré soubory být.
func TestLogVypnuto(t *testing.T) {
	l, dir := testLogger(t, time.Hour)
	l.Log("před")
	l.publish()
	p := filepath.Join(dir, "Telefon "+time.Now().Format(dayFmt)+logExt)
	was, _ := os.ReadFile(p)
	_, c := l.config()
	c.Off = true
	l.set("Telefon", c)
	l.Log("během")
	l.publish()
	if now, _ := os.ReadFile(p); len(was) == 0 || string(now) != string(was) || len(names(dir)) != 1 {
		t.Errorf("vypnuté logy změnily složku: %q → %q", was, now)
	}
	c.Off, c.Dir = false, filepath.Join(filepath.Dir(filepath.Dir(dir)), "Jinam")
	l.set("Telefon", c)
	l.Log("po")
	l.publish()
	if now, _ := os.ReadFile(p); string(now) != string(was) {
		t.Error("starý soubor se změnil")
	}
	b, _ := os.ReadFile(filepath.Join(c.Dir, appName, filepath.Base(p)))
	if s := string(b); !strings.HasPrefix(s, appName) || !strings.Contains(s, " po\n") || strings.Contains(s, "během") {
		t.Errorf("nové místo: %q", s)
	}
}

// Po řádném konci se čeká, po pádu se zbytek zapíše hned po startu. Denní limit platí.
func TestLogStartALimit(t *testing.T) {
	d := t.TempDir()
	c := LogConfig{Dir: filepath.Join(d, "Logy"), Days: 7}
	start := func() *logger { return newLogger("T", "1", filepath.Join(d, "priv"), c, time.Hour) }
	l := start()
	l.Log("a")
	l.publish()
	l.close()
	l = start()
	if l.fresh || time.Since(l.at) > time.Minute {
		t.Error("po řádném konci se nemá spěchat")
	}
	l.Log("b")
	ack := make(chan struct{})
	l.ask(ack)
	<-ack // teď jako by aplikace spadla
	l2 := start()
	defer l2.close()
	if !l2.fresh || !l2.at.IsZero() {
		t.Error("po pádu se má zapsat hned")
	}
	line := strings.Repeat("x", 1000)
	for range 3000 {
		l2.ch <- logLine{at: time.Now(), text: line + "\n"}
	}
	l2.publish()
	st, err := os.Stat(shared("T", c, time.Now().Format(dayFmt)))
	if err != nil || st.Size() > 2<<20 || st.Size() < logMax {
		t.Errorf("velikost %v, %v", st, err)
	}
	l.close()
}

func TestLogStareNastaveni(t *testing.T) {
	for old, want := range map[string]LogConfig{
		`"/z/Sync OtuTom/Logy"`: {Dir: "/nove", Days: 7},
		`"/jinde/moje"`:         {Dir: "/jinde/moje", Days: 7},
		`""`:                    {Dir: "/nove", Days: 7, Off: true},
	} {
		d := t.TempDir()
		os.WriteFile(filepath.Join(d, "nastaveni.json"), []byte(`{"name":"A","received":"/z/Sync OtuTom/Přijaté","logDir":`+old+`}`), 0o600)
		c, err := loadConfig(d, Config{Log: LogConfig{Dir: "/nove", Days: 7}})
		if err != nil || c.Log != want {
			t.Errorf("%s → %+v, %v", old, c.Log, err)
		}
		if err := saveConfig(d, c); err != nil {
			t.Fatal(err)
		}
		if c, _ = loadConfig(d, Config{}); c.Log != want || c.LogDir != nil {
			t.Errorf("%s po uložení → %+v", old, c.Log)
		}
	}
}

// Kdo vybere přímo složku pojmenovanou jako aplikace, nemá v ní dostat druhou stejnou.
func TestLogBezZdvojeni(t *testing.T) {
	d := t.TempDir()
	for in, want := range map[string]string{filepath.Join(d, "Logy"): filepath.Join(d, "Logy", appName),
		filepath.Join(d, "Logy", appName):                            filepath.Join(d, "Logy", appName),
		filepath.Join(d, "sync otutom") + string(filepath.Separator): filepath.Join(d, "sync otutom")} {
		if got := filepath.Clean(logRoot(in)); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
	l, _ := testLogger(t, time.Hour)
	l.set("A", LogConfig{Dir: filepath.Join(d, appName), Days: 7})
	l.Log("řádek")
	l.publish()
	if m, _ := filepath.Glob(filepath.Join(d, appName, "A *"+logExt)); len(m) != 1 {
		t.Errorf("log není přímo ve vybrané složce: %v", m)
	}
	if _, err := os.Stat(filepath.Join(d, appName, appName)); err == nil {
		t.Error("vznikla zdvojená složka")
	}
}
