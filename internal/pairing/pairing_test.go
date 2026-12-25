package pairing

import (
	"net"
	"testing"

	"github.com/tkotala/sync-otutom-app/internal/identity"
	"github.com/tkotala/sync-otutom-app/internal/wire"
)

func run(t *testing.T, o *Offer, code string, joinSees, acceptSees identity.ID) (error, error) {
	t.Helper()
	a, b := net.Pipe()
	res := make(chan error, 1)
	go func() {
		err := Accept(b, "CIL", acceptSees, o)
		if err == nil {
			err = wire.WriteMsg(b, wire.Msg{T: "paired"})
		}
		b.Close()
		res <- err
	}()
	err := Join(a, "ZADAVATEL", joinSees, code)
	a.Close()
	return err, <-res
}

func TestPairing(t *testing.T) {
	o, _ := NewOffer()
	c := o.Code()
	if e1, e2 := run(t, o, " "+c[:3]+"-"+c[3:], "CIL", "ZADAVATEL"); e1 != nil || e2 != nil {
		t.Fatal(e1, e2)
	}
	if e1, _ := run(t, o, c, "CIL", "ZADAVATEL"); e1 == nil {
		t.Fatal("kód má platit jen jednou")
	}
}

func TestMITM(t *testing.T) {
	o, _ := NewOffer()
	if e1, e2 := run(t, o, o.Code(), "UTOCNIK", "UTOCNIK"); e1 == nil || e2 == nil {
		t.Fatal("jiné otisky nesmějí projít ani se správným kódem")
	}
}

func TestAttempts(t *testing.T) {
	o, _ := NewOffer()
	for range Attempts {
		if e1, e2 := run(t, o, "222222", "CIL", "ZADAVATEL"); e1 == nil || e2 == nil {
			t.Fatal("špatný kód prošel")
		}
	}
	if e1, _ := run(t, o, o.Code(), "CIL", "ZADAVATEL"); e1 == nil {
		t.Fatal("po třech pokusech má být konec")
	}
}
