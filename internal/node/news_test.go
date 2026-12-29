package node

import (
	"os"
	"strings"
	"testing"
)

const kanal = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>Sync OtuTom</title>
<item><title>Older &amp; good</title><link>https://sync.otutom.com/news/older/</link><pubDate>Fri, 26 Dec 2026 12:00:00 +0000</pubDate></item>
<item><title>Newer</title><link>https://sync.otutom.com/news/newer/</link><pubDate>Mon, 28 Dec 2026 12:00:00 +0000</pubDate></item>
<item><title>Cizi</title><link>https://example.com/news/x/</link><pubDate>Mon, 28 Dec 2026 12:00:00 +0000</pubDate></item>
<item><title>Spatna adresa</title><link>https://sync.otutom.com/news/../x/</link><pubDate>Mon, 28 Dec 2026 12:00:00 +0000</pubDate></item>
<item><title>Bez data</title><link>https://sync.otutom.com/news/y/</link></item>
</channel></rss>`

func TestReadNews(t *testing.T) {
	l, err := readNews([]byte(kanal))
	if err != nil || len(l) != 2 || l[0] != (NewsItem{"newer", "Newer", "2026-12-28"}) || l[1].Title != "Older & good" {
		t.Fatal(l, err)
	}
	for _, x := range []string{"", "<html>", "<rss><channel></channel></rss>", strings.Replace(kanal, "sync.otutom.com", "x", -1)} {
		if l, err := readNews([]byte(x)); err == nil {
			t.Errorf("%.20q prošlo: %v", x, l)
		}
	}
}

// Puntík svítí do otevření seznamu a znovu až s další aktualitou. Bez internetu zůstane poslední seznam.
func TestNovinky(t *testing.T) {
	_, serve, _ := vydavatel(t)
	serve(nil, nil)
	n := startVer(t, "A", true)
	if n.State().Update.Dot {
		t.Fatal("puntík bez novinek")
	}
	if err := n.newsRefresh(); err != nil || !n.State().Update.Dot {
		t.Fatal("puntík nesvítí", err)
	}
	if o := n.News(); len(o.Items) != 2 || o.Err != "" || n.State().Update.Dot {
		t.Fatal("puntík nezhasl", o)
	}
	n.mu.Lock()
	n.cfg.News = append([]NewsItem{{"next", "Next", "2026-12-28"}}, n.cfg.News...)
	n.upd.newsAt = n.upd.newsAt.Add(-2 * newsEvery)
	n.mu.Unlock()
	if !n.State().Update.Dot {
		t.Fatal("další aktualita ze stejného dne puntík nerozsvítila")
	}
	sw := n.State().Switches
	sw.Internet = false
	n.SetSwitches(sw)
	if o := n.News(); len(o.Items) != 3 || o.Err == "" {
		t.Fatal("bez internetu má zůstat poslední seznam", o)
	}
}

// Sestavený kanál webu musí aplikace přečíst celý: KANAL=<web>/news/feed.xml.
func TestKanalWebu(t *testing.T) {
	p := os.Getenv("KANAL")
	if p == "" {
		t.Skip("jen při vydání webu, KANAL=feed.xml")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	l, err := readNews(b)
	if err != nil || len(l) == 0 || len(l) != strings.Count(string(b), "<item>") {
		t.Fatalf("přečteno %d z %d: %v", len(l), strings.Count(string(b), "<item>"), err)
	}
	for _, x := range l {
		t.Log(x)
	}
}
