package node

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/tkotala/sync-otutom-app/internal/folder"
	"github.com/tkotala/sync-otutom-app/internal/identity"
	"github.com/tkotala/sync-otutom-app/internal/netpath"
)

const DefaultPort = 28480

type Addr struct {
	Host      string    `json:"host"` // IP nebo název (MagicDNS)
	Port      int       `json:"port"`
	Source    string    `json:"source"`
	Preferred bool      `json:"preferred,omitempty"`
	Manual    bool      `json:"manual,omitempty"`
	Verified  time.Time `json:"verified,omitzero"` // naposledy tu klíč souhlasil
	Seen      time.Time `json:"seen,omitzero"`
}

type PeerConfig struct {
	ID    identity.ID `json:"id"`
	Name  string      `json:"name"`
	Addrs []Addr      `json:"addrs"`
	Ver   string      `json:"ver,omitempty"`  // verze aplikace z posledního pozdravu
	Plat  string      `json:"plat,omitempty"` // druh instalačky, viz relExt
	Gen   int64       `json:"gen,omitempty"`  // nejvyšší pořadí obnovy, se kterým se zařízení ohlásilo, viz backup.go
}

type Config struct {
	Name        string            `json:"name"`
	Port        int               `json:"port"`
	Switches    netpath.Switches  `json:"switches"`
	Received    string            `json:"received"`
	Log         LogConfig         `json:"log"`
	LogDir      *string           `json:"logDir,omitempty"` // do 26. 12. 2026, prázdné = neukládat
	Peers       []PeerConfig      `json:"peers"`
	Folders     []folder.Config   `json:"folders,omitempty"`
	Servers     []ServerConfig    `json:"servers,omitempty"`
	Far         []FarConfig       `json:"far,omitempty"`    // zařízení ovládaná odsud, viz far.go
	NoSelf      bool              `json:"noSelf,omitempty"` // novou verzi sám neinstalovat (jen Linux)
	BTMax       int               `json:"btMax,omitempty"`  // největší soubor přes Bluetooth v MB, 0 = výchozí
	Limits      Limits            `json:"limits"`
	Keep        int               `json:"keep,omitempty"`  // výchozí počet dní v archivu složek
	NoWeb       bool              `json:"noWeb,omitempty"` // nehlídat na webu nové verze
	Checked     time.Time         `json:"checked,omitzero"`
	SkipVersion string            `json:"skipVersion,omitempty"` // na tuhle verzi už neupozorňovat
	News        []NewsItem        `json:"news,omitempty"`        // aktuality z webu, viz news.go
	NewsSeen    string            `json:"newsSeen,omitempty"`    // nejnovější aktualita, kterou už uživatel viděl
	VersionSeen string            `json:"versionSeen,omitempty"` // nová verze, kterou v Co je nového už viděl
	Bans        map[string]Ban    `json:"bans,omitempty"`        // zákazy internetu od hotspotů: místní síť -> zákaz
	Lang        string            `json:"lang,omitempty"`        // jazyk rozhraní, prázdný = podle systému
	Finished    map[string]string `json:"finished,omitempty"`    // dokončené příjmy: klíč přenosu -> soubor
	Gen         int64             `json:"gen,omitempty"`         // pořadí obnovy ze zálohy, viz backup.go
	GenNew      bool              `json:"genNew,omitempty"`      // obnoveno a ještě nás nikdo nepřijal
	Unplaced    []string          `json:"unplaced,omitempty"`    // obnovené složky, které tu ještě nemají místo
	BackupAt    time.Time         `json:"backupAt,omitzero"`     // poslední uložená záloha nastavení
}

func loadConfig(dir string, def Config) (Config, error) {
	data, err := os.ReadFile(filepath.Join(dir, "nastaveni.json"))
	if errors.Is(err, os.ErrNotExist) {
		return def, nil
	}
	if err != nil {
		return def, err
	}
	c := def
	err = json.Unmarshal(data, &c)
	if c.Keep <= 0 { // starší verze ukládala 30 ke každé složce, i když si ho nikdo nevybral
		c.Keep = folder.DefaultKeep
		for i := range c.Folders {
			if c.Folders[i].Keep == folder.DefaultKeep {
				c.Folders[i].Keep = 0
			}
		}
	}
	if c.LogDir != nil { // dřívější nastavení; vlastní složku nechat, výchozí se přesunula, staré soubory zůstávají
		if old := *c.LogDir; old == "" {
			c.Log.Off = true
		} else if filepath.Dir(old) != filepath.Dir(c.Received) {
			c.Log.Dir = old
		}
		c.LogDir = nil
	}
	c.Log.Days = max(c.Log.Days, 1)
	return c, err
}

func saveConfig(dir string, c Config) error {
	data, err := json.MarshalIndent(c, "", " ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "nastaveni.json")
	f, err := os.OpenFile(path+".tmp", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if e := f.Sync(); err == nil {
		err = e
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return rename(path+".tmp", path)
}

const maxAddrs = 12

// addAddr doplní nebo osvěží adresu. Při přeplnění vypadne nejstarší tip,
// ruční, preferované a ověřené adresy zůstávají déle.
func addAddr(list []Addr, a Addr) ([]Addr, bool) {
	for i := range list {
		if list[i].Host == a.Host && list[i].Port == a.Port {
			list[i].Seen = a.Seen
			if !a.Verified.IsZero() {
				list[i].Verified = a.Verified
			}
			list[i].Manual = list[i].Manual || a.Manual
			return list, false
		}
	}
	list = append(list, a)
	if len(list) > maxAddrs {
		worst, wi := 1<<62, -1
		for i, x := range list {
			if x.Manual || x.Preferred {
				continue
			}
			score := int(x.Seen.Unix())
			if !x.Verified.IsZero() {
				score += 30 * 24 * 3600
			}
			if score < worst {
				worst, wi = score, i
			}
		}
		if wi >= 0 {
			list = append(list[:wi], list[wi+1:]...)
		}
	}
	return list, true
}
