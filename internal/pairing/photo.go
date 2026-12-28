package pairing

import (
	"bytes"
	"errors"
	"image"
	"image/draw"
	_ "image/jpeg"
	_ "image/png"
	"io"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode"
)

const (
	photoMax    = 16 << 20
	photoPixels = 24_000_000
)

var errPhoto = errors.New("na fotce jsem QR kód nenašel. Vyfoť ho zblízka, celý a ostrý")

// ReadPhoto přečte QR kód z fotky (JPEG nebo PNG). Webová správa běží na HTTP a tam prohlížeč živou kameru nepustí.
func ReadPhoto(r io.Reader) (text string, err error) {
	b, err := io.ReadAll(io.LimitReader(r, photoMax+1))
	if err != nil {
		return "", err
	}
	c, _, err := image.DecodeConfig(bytes.NewReader(b)) // rozměry napřed, ať malý soubor nezabere celou paměť
	if err != nil || len(b) > photoMax || c.Width < 1 || c.Height < 1 || c.Width > photoPixels/c.Height {
		return "", errors.New("tenhle obrázek přečíst neumím")
	}
	img, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return "", errors.New("tenhle obrázek přečíst neumím")
	}
	defer func() { // fotka je cizí vstup a knihovna na ní nesmí shodit celou aplikaci
		if recover() != nil {
			text, err = "", errPhoto
		}
	}()
	g := image.NewGray(image.Rect(0, 0, c.Width, c.Height))
	draw.Draw(g, g.Rect, img, img.Bounds().Min, draw.Src)
	for ; min(g.Rect.Dx(), g.Rect.Dy()) >= 60; g = half(g) { // zmenšení vyhladí mřížku displeje a šum
		src := gozxing.NewLuminanceSourceFromImage(g)
		for _, bin := range []gozxing.Binarizer{gozxing.NewHybridBinarizer(src), gozxing.NewGlobalHistgramBinarizer(src)} {
			m, err := gozxing.NewBinaryBitmap(bin)
			if err != nil {
				continue
			}
			res, err := qrcode.NewQRCodeReader().Decode(m, map[gozxing.DecodeHintType]any{
				gozxing.DecodeHintType_TRY_HARDER: true, gozxing.DecodeHintType_CHARACTER_SET: "UTF-8"})
			if err == nil {
				return res.GetText(), nil
			}
		}
	}
	return "", errPhoto
}

func half(g *image.Gray) *image.Gray {
	o := image.NewGray(image.Rect(0, 0, g.Rect.Dx()/2, g.Rect.Dy()/2))
	for y := range o.Rect.Dy() {
		a, b := g.Pix[2*y*g.Stride:], g.Pix[(2*y+1)*g.Stride:]
		for x := range o.Rect.Dx() {
			o.Pix[y*o.Stride+x] = byte((int(a[2*x]) + int(a[2*x+1]) + int(b[2*x]) + int(b[2*x+1])) / 4)
		}
	}
	return o
}
