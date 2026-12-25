package discovery

import (
	"strconv"
	"strings"

	"golang.org/x/net/dns/dnsmessage"
)

const service = "_sync-otutom._tcp.local."

// mdnsAnnounce složí oznámení mDNS (PTR + TXT). Adresa se bere z odesílatele,
// takže není třeba záznam A, který by u více rozhraní stejně mohl lhát.
func mdnsAnnounce(p packet) ([]byte, error) {
	inst, err := dnsmessage.NewName(strings.ToLower(p.ID[:32]) + "." + service)
	if err != nil {
		return nil, err
	}
	svc := dnsmessage.MustNewName(service)
	h := func(n dnsmessage.Name, t dnsmessage.Type) dnsmessage.ResourceHeader {
		return dnsmessage.ResourceHeader{Name: n, Type: t, Class: dnsmessage.ClassINET, TTL: 120}
	}
	m := dnsmessage.Message{
		Header: dnsmessage.Header{Response: true, Authoritative: true},
		Answers: []dnsmessage.Resource{
			{Header: h(svc, dnsmessage.TypePTR), Body: &dnsmessage.PTRResource{PTR: inst}},
			{Header: h(inst, dnsmessage.TypeTXT), Body: &dnsmessage.TXTResource{
				TXT: []string{"id=" + p.ID, "n=" + p.Name, "p=" + strconv.Itoa(p.Port)}}},
		},
	}
	return m.Pack()
}

func mdnsParse(b []byte) (packet, bool) {
	var ps dnsmessage.Parser
	if _, err := ps.Start(b); err != nil || ps.SkipAllQuestions() != nil {
		return packet{}, false
	}
	for {
		h, err := ps.AnswerHeader()
		if err != nil {
			return packet{}, false
		}
		if h.Type != dnsmessage.TypeTXT || !strings.HasSuffix(strings.ToLower(h.Name.String()), service) {
			if ps.SkipAnswer() != nil {
				return packet{}, false
			}
			continue
		}
		r, err := ps.TXTResource()
		if err != nil {
			return packet{}, false
		}
		p := packet{M: magic, T: "a"}
		for _, s := range r.TXT {
			k, v, _ := strings.Cut(s, "=")
			switch k {
			case "id":
				p.ID = v
			case "n":
				p.Name = v
			case "p":
				p.Port, _ = strconv.Atoi(v)
			}
		}
		return p, p.valid()
	}
}
