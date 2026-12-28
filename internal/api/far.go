package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/tkotala/sync-otutom-app/internal/node"
)

var farPath = regexp.MustCompile(`^[a-z]+(/[a-z]+)?$`)

// farCall vyřídí /api/far/…: set a remove spravují uložená zařízení, <id>/<příkaz> předá příkaz tomu zařízení.
// Sem se dostane jen požadavek z místní stránky s jejím tokenem.
func (s *Server) farCall(w http.ResponseWriter, r *http.Request) {
	id, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/far/"), "/")
	if path == "" {
		var in node.FarInput
		err := errors.New("neznámý příkaz")
		if r.Method == http.MethodPost && json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&in) == nil {
			switch id {
			case "set":
				err = s.n.SetFar(in)
			case "remove":
				err = s.n.RemoveFar(in.ID)
			}
		}
		reply(w, nil, err)
		return
	}
	if !farPath.MatchString(path) || path == "login" || path == "quit" || strings.HasPrefix(path, "far") || path == "access/off" ||
		r.Method != http.MethodGet && r.Method != http.MethodPost {
		reply(w, nil, errors.New("tohle na dálku nejde"))
		return
	}
	body := io.Reader(r.Body)
	var acc struct{ Password string }
	if path == "access" {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
		if err != nil {
			reply(w, nil, err)
			return
		}
		json.Unmarshal(raw, &acc)
		body = bytes.NewReader(raw)
	}
	code, b, err := s.n.AskFar(r.Context(), id, r.Method, path, r.URL.RawQuery, body, path == "upload")
	if err == nil && code == http.StatusOK && acc.Password != "" { // nové heslo platí i tady, jinak by odsud přestalo jít ovládat
		if e := s.n.FarPassword(id, acc.Password); e != nil {
			err = fmt.Errorf("heslo je změněné, ale přihlásit se s ním teď nešlo (%w). Zadej ho u uloženého zařízení přes Upravit", e)
		}
	}
	if err == nil && !json.Valid(b) {
		err = errors.New("zařízení odpovědělo nečekaně")
	}
	if err != nil {
		reply(w, nil, err)
		return
	}
	if code != http.StatusOK {
		code = http.StatusBadRequest
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	w.Write(b)
}
