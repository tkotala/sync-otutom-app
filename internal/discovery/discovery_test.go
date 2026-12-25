package discovery

import (
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/netpath"
)

type noPlatform struct{}

func (noPlatform) Interfaces() ([]netpath.Iface, error) { return nil, nil }
func (noPlatform) Bind(uintptr, netpath.Iface) error    { return nil }

// Port obsazený při startu se musí otevřít, jakmile se uvolní, a odpovídat na dotazy.
func TestMainPortRetry(t *testing.T) {
	hold, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	port := hold.LocalAddr().(*net.UDPAddr).Port
	var mu sync.Mutex
	var log []string
	s := Start(Config{Name: func() string { return "A" }, Port: port, Platform: noPlatform{}, NoMDNS: true,
		Allowed: func(netip.Addr) bool { return true }, OnTip: func(Tip) {},
		OnExtra: func(b []byte, _ netip.AddrPort, reply func([]byte)) { reply(append([]byte("ano "), b...)) },
		Log:     func(l string) { mu.Lock(); log = append(log, l); mu.Unlock() }})
	defer s.Close()
	s.ReplyExtra(netip.MustParseAddrPort("127.0.0.1:9"), []byte("x")) // bez portu jen mlčí
	hold.Close()

	c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	buf := make([]byte, 100)
	for end := time.Now().Add(4 * mainRetry); ; {
		c.Write(append([]byte(extraMagic), "smím?"...))
		c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		if n, err := c.Read(buf); err == nil {
			if string(buf[:n]) != string(extraMagic)+"ano smím?" {
				t.Fatalf("odpověď %q", buf[:n])
			}
			break
		}
		if time.Now().After(end) {
			t.Fatal("po uvolnění portu nikdo neodpovídá")
		}
		time.Sleep(100 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if l := strings.Join(log, "\n"); !strings.Contains(l, "obsazený") || !strings.Contains(l, "uvolnil") {
		t.Error("log: " + l)
	}
}

// Ukončení nesmí čekat na obsazený port.
func TestCloseWhileBusy(t *testing.T) {
	hold, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	s := Start(Config{Port: hold.LocalAddr().(*net.UDPAddr).Port, Platform: noPlatform{}, NoMDNS: true, Log: func(string) {}})
	start := time.Now()
	s.Close()
	if time.Since(start) > time.Second {
		t.Fatal("ukončení trvalo", time.Since(start))
	}
}
