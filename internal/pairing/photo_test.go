package pairing

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"math/rand"
	"os"
	"strings"
	"testing"

	"github.com/tkotala/sync-otutom-app/internal/identity"
	"rsc.io/qr"
)

func sampleQR() QR {
	return QR{V: 1, ID: identity.ID(strings.Repeat("ABCD", 13)), Name: "Tablet kuchyň", Code: "ABC234", Port: 28480,
		Addrs: []string{"192.168.1.10", "192.168.43.1", "100.100.1.2", "10.0.0.5"}}
}

// photo napodobí snímek displeje: natočení, zkosení, nerovné světlo, šum a uložení do JPEG.
func photo(t *testing.T, text string, angle, skew, noise float64) []byte {
	t.Helper()
	c, err := qr.Encode(text, qr.M)
	if err != nil {
		t.Fatal(err)
	}
	const w, h, side = 1200, 1600, 620.0
	rnd := rand.New(rand.NewSource(1))
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	n := float64(c.Size + 8)
	sin, cos := math.Sincos(angle)
	at := func(px, py float64) float64 {
		dx, dy := px-w/2, py-h/2
		k := 1 + skew*dy/h
		x, y := (dx*cos+dy*sin)*k/side*n+n/2, (dy*cos-dx*sin)*k/side*n+n/2
		switch {
		case x < 0 || y < 0 || x >= n || y >= n:
			return 25
		case c.Black(int(math.Floor(x))-4, int(math.Floor(y))-4):
			return 40
		}
		return 225
	}
	for y := range h {
		for x := range w {
			v := (at(float64(x), float64(y)) + at(float64(x)+.5, float64(y)+.5)) / 2
			v = v*(0.6+0.4*float64(x)/w) + rnd.NormFloat64()*noise
			g := uint8(max(0, min(255, v)))
			m.Set(x, y, color.RGBA{g, g, uint8(float64(g) * .9), 255})
		}
	}
	var b bytes.Buffer
	jpeg.Encode(&b, m, &jpeg.Options{Quality: 80})
	return b.Bytes()
}

func TestReadPhoto(t *testing.T) {
	want := sampleQR().Encode()
	for _, c := range []struct{ angle, skew, noise float64 }{{0, 0, 0}, {.12, .15, 12}, {-.3, .2, 20}, {1.6, .1, 10}, {3.1, 0, 15}} {
		got, err := ReadPhoto(bytes.NewReader(photo(t, want, c.angle, c.skew, c.noise)))
		if err != nil || got != want {
			t.Errorf("%+v: %q %v", c, got, err)
		}
	}
}

func TestReadPhotoBad(t *testing.T) {
	var empty, huge bytes.Buffer
	png.Encode(&empty, image.NewGray(image.Rect(0, 0, 300, 300)))
	png.Encode(&huge, image.NewPaletted(image.Rect(0, 0, 6000, 6000), color.Palette{color.Black}))
	for name, b := range map[string][]byte{"prázdná": empty.Bytes(), "obrovská": huge.Bytes(), "není obrázek": []byte("ahoj"), "nic": nil} {
		if s, err := ReadPhoto(bytes.NewReader(b)); err == nil {
			t.Errorf("%s: přečteno %q", name, s)
		}
	}
}

// Skutečný snímek z telefonu se do repa nedává, je v něm párovací kód: SNIMEK=cesta go test -run Skutecny
func TestReadPhotoSkutecny(t *testing.T) {
	p := os.Getenv("SNIMEK")
	if p == "" {
		t.Skip("bez snímku")
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s, err := ReadPhoto(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeQR(s); err != nil {
		t.Fatal(err)
	}
}

// Foťák smí schéma odkazu převést na malá písmena; staré kódy platí dál.
func TestDecodeQRPrefix(t *testing.T) {
	s := sampleQR().Encode()
	for _, x := range []string{s, "syncotutom:" + s[len(qrPrefix):], " " + s + "\n"} {
		if q, err := DecodeQR(x); err != nil || q.Code != "ABC234" || q.Name != "Tablet kuchyň" {
			t.Errorf("%q: %+v %v", x, q, err)
		}
	}
	for _, x := range []string{"", "SYNC", "https://x/" + s, s[len(qrPrefix):]} {
		if _, err := DecodeQR(x); err == nil {
			t.Errorf("%q prošlo", x)
		}
	}
}
