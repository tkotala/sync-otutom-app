package api

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/tkotala/sync-otutom-app/internal/texts"
)

// Texty stránky jsou v ní česky a anglicky. Jazyk se vkládá mezi značky JAZYK a KONEC při každém načtení;
// je to texts.Lang {code, texts, core}, viz index.html.
var pageHead, pageTail = func() ([]byte, []byte) {
	a, rest, ok := bytes.Cut(page, []byte("/*JAZYK*/"))
	_, b, ok2 := bytes.Cut(rest, []byte("/*KONEC*/"))
	if !ok || !ok2 {
		panic("stránka nemá značky jazyka")
	}
	return a, b
}()

func (s *Server) writePage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	l := s.n.Lang(r.Header.Get("Accept-Language"))
	if l == nil {
		l = &texts.Lang{Code: "cs"}
	}
	b, _ := json.Marshal(l) // < a > zapisuje jako \u003c, značku script v něm nic neukončí
	w.Write(pageHead)
	w.Write(b)
	w.Write(pageTail)
}
