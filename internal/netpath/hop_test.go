//go:build !android

package netpath

import (
	"context"
	"testing"
	"time"
)

func TestHop(t *testing.T) {
	ifs, err := System{}.Interfaces()
	if err != nil {
		t.Skip(err)
	}
	for _, i := range ifs {
		if !i.Local() || i.Virtual || !i.Gateway.IsValid() {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
		defer cancel()
		start := time.Now()
		a, err := Hop(ctx, System{}, i, 1)
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("%s: trvalo %v", i.Name, d)
		}
		if err != nil {
			t.Skipf("%s: síť neodpověděla: %v", i.Name, err)
		}
		t.Logf("%s: skok 1 = %v, brána %v, za %v", i.Name, a, i.Gateway, time.Since(start))
		return
	}
	t.Skip("žádné rozhraní s bránou")
}
