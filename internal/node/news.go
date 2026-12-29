package node

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Co je nového: nadpisy aktualit z kanálu RSS na webu. Aplikace ukáže jen text a na web otevírá adresu, kterou si
// z označení aktuality složí sama. Nic se neoznamuje, v Nastavení jen svítí puntík, dokud si seznam nikdo neotevře.

const (
	newsMax   = 256 << 10
	newsCount = 30
	newsEvery = 10 * time.Minute // častěji se kanál nestahuje ani při otevírání seznamu
)

var newsLink = regexp.MustCompile(`^https://sync\.otutom\.com/news/([a-z0-9-]{1,80})/$`)

type NewsItem struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Day   string `json:"day"` // 2026-12-29
}

func (x NewsItem) key() string { return x.Day + " " + x.ID }

type News struct {
	Items []NewsItem `json:"items"`
	Err   string     `json:"err,omitempty"`
}

// readNews přečte kanál; co nemá správný tvar, vynechá. Nejnovější jsou první.
func readNews(b []byte) ([]NewsItem, error) {
	var x struct {
		Items []struct {
			Title string `xml:"title"`
			Link  string `xml:"link"`
			Date  string `xml:"pubDate"`
		} `xml:"channel>item"`
	}
	if err := xml.Unmarshal(b, &x); err != nil {
		return nil, errors.New("nečekaná odpověď")
	}
	var out []NewsItem
	for _, i := range x.Items {
		m, title := newsLink.FindStringSubmatch(strings.TrimSpace(i.Link)), strings.Join(strings.Fields(i.Title), " ")
		at, err := time.Parse(time.RFC1123Z, strings.TrimSpace(i.Date))
		if m == nil || title == "" || utf8.RuneCountInString(title) > 200 || err != nil {
			continue
		}
		out = append(out, NewsItem{m[1], title, at.Format(time.DateOnly)})
	}
	if len(out) == 0 {
		return nil, errors.New("nečekaná odpověď")
	}
	slices.SortStableFunc(out, func(a, b NewsItem) int { return strings.Compare(b.key(), a.key()) })
	return out[:min(len(out), newsCount)], nil
}

func (n *Node) newsRefresh() error {
	if !n.internetOK() {
		return errors.New("internet je vypnutý")
	}
	ctx, cancel := context.WithTimeout(n.ctx, 20*time.Second)
	defer cancel()
	r, err := n.webGet(ctx, strings.TrimSuffix(updateSites[0].url, "/verze.json")+"/news/feed.xml", 0)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, newsMax))
	if err != nil {
		return err
	}
	list, err := readNews(b)
	if err != nil {
		return err
	}
	n.mu.Lock()
	same := slices.Equal(n.cfg.News, list)
	n.cfg.News, n.upd.newsAt = list, time.Now()
	n.mu.Unlock()
	if !same {
		n.save()
	}
	return nil
}

// newsDot: je tu aktualita nebo nová verze, kterou v seznamu ještě nikdo neviděl. Volat s n.mu.
func (n *Node) newsDot(version string) bool {
	return len(n.cfg.News) > 0 && n.cfg.News[0].key() > n.cfg.NewsSeen || version > n.cfg.VersionSeen
}

// News vrátí seznam pro obrazovku Co je nového a tím ho označí za přečtený.
func (n *Node) News() News {
	n.mu.Lock()
	due := time.Since(n.upd.newsAt) > newsEvery
	n.mu.Unlock()
	var o News
	if due {
		if err := n.newsRefresh(); err != nil {
			n.log.Log("novinky: nejde stáhnout: %v", err)
			o.Err = human(err)
		}
	}
	n.mu.Lock()
	o.Items = append([]NewsItem{}, n.cfg.News...)
	if len(o.Items) > 0 {
		n.cfg.NewsSeen = max(n.cfg.NewsSeen, o.Items[0].key())
	}
	n.cfg.VersionSeen = max(n.cfg.VersionSeen, n.updateState().New)
	n.mu.Unlock()
	n.save()
	return o
}
