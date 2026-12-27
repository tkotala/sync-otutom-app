package api

import "time"

// Automatická výměna za novou verzi: jen kde to Host umí (služba na Linuxu) a uživatel to nevypnul.
// Instaluje se jen vydání s platným podpisem, které už je celé stažené, a pokud možno v klidu.

var (
	selfEvery = time.Minute
	selfWait  = 6 * time.Hour // déle na klid nečekat, restart rozdělané nezahodí
	selfRetry = 6 * time.Hour
)

func (s *Server) selfLoop() {
	t := time.NewTicker(selfEvery)
	defer t.Stop()
	var since, tried time.Time
	var ver string
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
		}
		u := s.n.State().Update
		if !u.Ready || !s.n.Self() {
			ver = ""
			continue
		}
		if u.New != ver {
			ver, since, tried = u.New, time.Now(), time.Time{}
		}
		if s.n.Busy() && time.Since(since) < selfWait || !tried.IsZero() && time.Since(tried) < selfRetry {
			continue
		}
		tried = time.Now()
		path, err := s.n.Installer()
		if err == nil {
			err = s.Host.Install(path)
		}
		if err != nil {
			s.n.Logf("nová verze %s se sama nenainstalovala: %v", ver, err)
		}
	}
}
