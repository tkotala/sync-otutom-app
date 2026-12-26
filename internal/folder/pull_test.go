package folder

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// before udělá něco před prvním vyžádaným blokem.
type before struct {
	*direct
	once sync.Once
	do   func()
}

func (b *before) Block(ctx context.Context, peer string, q BlockReq) ([]byte, error) {
	b.once.Do(b.do)
	return b.direct.Block(ctx, peer, q)
}

// Soubor se změní uprostřed stahování: nová podoba přijde hned, na starou se nečeká.
func TestZmenaPriStahovani(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	next := strings.Repeat("nová ", 1000)
	var since time.Time
	g.f["B"].o.Net = &before{direct: g.net["B"], do: func() {
		g.write("A/a.txt", next)
		since = time.Now()
		time.Sleep(calm + time.Second)
	}}
	g.write("A/a.txt", strings.Repeat("stará ", 1000))
	g.start()
	g.until("nová podoba", func() bool { return g.has("B/a.txt", next) })
	if d := time.Since(since); d > 10*time.Second {
		t.Fatalf("nová podoba přišla až po %v", d)
	}
}
