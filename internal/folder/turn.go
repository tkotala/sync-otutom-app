package folder

import (
	"sync"
	"time"
)

// První porovnání čte celý obsah složky, třeba stovky GB. Kdyby takhle četlo víc složek z jednoho disku naráz, točivý
// disk by mezi nimi jen přeskakoval a všem by to trvalo několikrát déle. Proto se na disku střídají: čte vždy jen
// jedna a po chvíli pustí další, aby malá složka nečekala hodiny na velkou. Běžné změny na řadu nečekají.
const turnTime = 5 * time.Second

// turns jsou pořadníky disků; čekající přicházejí na řadu postupně.
type turns struct {
	mu sync.Mutex
	m  map[string]chan struct{}
}

func (t *turns) of(disk string) chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil {
		t.m = map[string]chan struct{}{}
	}
	if t.m[disk] == nil {
		t.m[disk] = make(chan struct{}, 1)
	}
	return t.m[disk]
}

// turn je místo jednoho procházení v pořadníku. Nikdo s ním nesmí čekat na jiné porovnávání, a kdo na něj čeká,
// nesmí držet žádný zámek.
type turn struct {
	f     *Folder
	line  chan struct{} // nil = na řadu se nečeká
	since time.Time     // odkdy je na řadě; nula = není
}

func (t *turn) take() error {
	if t.line == nil || !t.since.IsZero() {
		return nil
	}
	select {
	case t.line <- struct{}{}:
		t.since = time.Now()
		return nil
	case <-t.f.ctx.Done():
		return errDead
	}
}

// pass pustí dalšího, když už je na řadě dost dlouho.
func (t *turn) pass(after time.Duration) {
	if !t.since.IsZero() && time.Since(t.since) >= after {
		t.since = time.Time{}
		<-t.line
	}
}
