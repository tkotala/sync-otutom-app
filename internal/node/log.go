package node

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	logKeep  = 14 * 24 * time.Hour
	ringSize = 600
)

// logger drží poslední řádky v paměti a píše je do zvolené složky. Zápis má
// vlastní vlákno: nedostupná síťová složka nesmí zastavit synchronizaci.
type logger struct {
	mu     sync.Mutex
	ring   []string
	name   string
	dir    string
	err    string
	drop   int
	ch     chan logLine
	done   chan struct{}
	closed bool
}

type logLine struct {
	dir, file, text string
	from, prefix    string // from: jen zkopírovat dosavadní logy z předchozí složky
}

func newLogger(name, dir string) *logger {
	l := &logger{name: name, dir: dir, ch: make(chan logLine, 2000), done: make(chan struct{})}
	go l.run()
	return l
}

func (l *logger) set(name, dir string) {
	l.mu.Lock()
	if l.dir != "" && dir != "" && dir != l.dir && !l.closed {
		select {
		case l.ch <- logLine{dir: dir, from: l.dir, prefix: l.prefix()}:
		default:
		}
	}
	l.name, l.dir, l.err = name, dir, ""
	l.mu.Unlock()
}

func (l *logger) Log(format string, a ...any) {
	now := time.Now()
	line := now.Format("2006-01-02 15:04:05.000 ") + strings.ReplaceAll(fmt.Sprintf(format, a...), "\n", " ")
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ring = append(l.ring, line); len(l.ring) > ringSize {
		l.ring = append([]string(nil), l.ring[len(l.ring)-ringSize:]...)
	}
	if l.dir == "" || l.closed {
		return
	}
	select {
	case l.ch <- logLine{dir: l.dir, file: l.prefix() + now.Format("2006-01-02") + ".log", text: line + "\n"}:
	default:
		l.drop++
		l.err = fmt.Sprintf("složka pro logy neodpovídá, vynecháno řádků: %d", l.drop)
	}
}

// prefix volat se zámkem.
func (l *logger) prefix() string { return SafeName(l.name) + " " }

func (l *logger) lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.ring...)
}

func (l *logger) status() string { l.mu.Lock(); defer l.mu.Unlock(); return l.err }

func (l *logger) run() {
	defer close(l.done)
	cleaned := ""
	x, ok := <-l.ch
	for ok {
		if x.from != "" {
			copyLogs(x.from, x.dir, x.prefix)
			x, ok = <-l.ch
			continue
		}
		dir, file := x.dir, x.file
		var f *os.File
		err := os.MkdirAll(dir, 0o755)
		if err == nil {
			f, err = os.OpenFile(filepath.Join(dir, file), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		}
		// Co je připravené do téhož souboru, zapsat naráz.
		for more := true; more; {
			if err == nil {
				_, err = f.WriteString(x.text)
			}
			select {
			case x, ok = <-l.ch:
				more = ok && x.dir == dir && x.file == file
			default:
				more = false
				x = logLine{}
			}
		}
		if f != nil {
			f.Close()
		}
		l.mu.Lock()
		if err != nil {
			l.err = "log nejde zapsat: " + err.Error()
		} else if l.drop == 0 {
			l.err = ""
		}
		prefix := l.prefix()
		l.mu.Unlock()
		if key := dir + file; err == nil && key != cleaned {
			cleaned = key
			cleanLogs(dir, prefix)
		}
		if ok && x.dir == "" {
			x, ok = <-l.ch
		}
	}
}

// copyLogs zkopíruje vlastní logy do nové složky; co tam už je, nechá být.
func copyLogs(from, to, prefix string) {
	list, _ := os.ReadDir(from)
	for _, e := range list {
		if !e.Type().IsRegular() || !strings.HasPrefix(e.Name(), prefix) || !strings.HasSuffix(e.Name(), ".log") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(from, e.Name()))
		if err != nil || os.MkdirAll(to, 0o755) != nil {
			continue
		}
		f, err := os.OpenFile(filepath.Join(to, e.Name()), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			continue
		}
		f.Write(b)
		f.Close()
	}
}

// close dopíše zbytek; na nedostupnou složku nečeká déle než vteřinu.
func (l *logger) close() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	close(l.ch)
	l.mu.Unlock()
	select {
	case <-l.done:
	case <-time.After(time.Second):
	}
}

// cleanLogs maže jen vlastní staré logy: přesný název zařízení a datum.
func cleanLogs(dir, prefix string) {
	list, _ := os.ReadDir(dir)
	for _, e := range list {
		rest, ok := strings.CutPrefix(e.Name(), prefix)
		day, ok2 := strings.CutSuffix(rest, ".log")
		if t, err := time.Parse("2006-01-02", day); ok && ok2 && err == nil && time.Since(t) > logKeep {
			os.Remove(filepath.Join(dir, e.Name()))
		}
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
