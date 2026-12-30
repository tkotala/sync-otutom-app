package main

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/tkotala/sync-otutom-app/internal/texts"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

//go:embed ikona.png
var iconPNG []byte

const (
	runKey  = `Software\Microsoft\Windows\CurrentVersion\Run`
	runName = "Sync OtuTom"
	appKey  = `Software\Microsoft\Windows\CurrentVersion\Uninstall\Sync OtuTom`
)

func alert(text string) {
	fmt.Fprintln(os.Stderr, "Sync OtuTom:", text)
	if silent {
		return
	}
	t, _ := windows.UTF16PtrFromString(say(text))
	c, _ := windows.UTF16PtrFromString("Sync OtuTom")
	windows.MessageBox(0, t, c, windows.MB_OK|windows.MB_ICONERROR)
}

func installApp() error { return errors.New("ve Windows stačí program spustit") }

// removeApp spouští seznam aplikací ve Windows. Nastavení, složky a přijaté soubory nechá být.
func removeApp(r running) error {
	to := target()
	t, _ := windows.UTF16PtrFromString(say("Odebrat Sync OtuTom z tohoto počítače?\n\nNastavení, synchronizované složky a přijaté soubory zůstanou."))
	c, _ := windows.UTF16PtrFromString("Sync OtuTom")
	if yes, _ := windows.MessageBox(0, t, c, windows.MB_YESNO|windows.MB_ICONQUESTION); yes != 6 { // IDYES
		return nil
	}
	if r.call("quit", &struct{}{}) == nil {
		r.wait(false, 10*time.Second)
	}
	if err := removeBoot(r); err != nil {
		return err
	}
	setRun("")
	if d, err := windows.KnownFolderPath(windows.FOLDERID_Programs, 0); err == nil {
		os.Remove(filepath.Join(d, "Sync OtuTom.lnk"))
	}
	registry.DeleteKey(registry.CURRENT_USER, appKey)
	// Běžící program se sám smazat nemůže, udělá to za chvíli příkazový řádek. Maže jen program a prázdnou složku.
	del := exec.Command("cmd")
	del.SysProcAttr = &syscall.SysProcAttr{HideWindow: true,
		CmdLine: `cmd /d /c "ping -n 4 127.0.0.1 >nul & del /q "%SYNC_CIL%" & rmdir "%SYNC_SLOZKA%""`}
	del.Env = append(os.Environ(), "SYNC_CIL="+to, "SYNC_SLOZKA="+filepath.Dir(to))
	del.Dir = os.TempDir()
	return del.Start()
}

// register zapíše aplikaci do seznamu nainstalovaných aplikací přihlášeného uživatele.
func register(to string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, appKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	for _, v := range [][2]string{{"DisplayName", "Sync OtuTom"}, {"DisplayVersion", version}, {"DisplayIcon", to}, {"Publisher", "OtuTom"},
		{"InstallLocation", filepath.Dir(to)}, {"UninstallString", `"` + to + `" -odinstalovat`}} {
		err = errors.Join(err, k.SetStringValue(v[0], v[1]))
	}
	return errors.Join(err, k.SetDWordValue("NoModify", 1), k.SetDWordValue("NoRepair", 1))
}

func target() string {
	d, err := os.UserCacheDir() // %LOCALAPPDATA%
	if err != nil {
		return ""
	}
	return filepath.Join(d, "Programs", "Sync OtuTom", "Sync OtuTom.exe")
}

// setup: stažený program se zkopíruje na stálé místo, vymění běžící verzi a pustí se odtud.
func setup(r running, here bool) (bool, error) {
	self, err := os.Executable()
	to := target()
	if !here && err == nil && strings.EqualFold(self, to) && bootOn(r) { // z nabídky Start: jádro má na starosti systém
		exec.Command(to, "-ikona").Start() // druhá se sama nespustí
		return true, r.show()
	}
	if here || err != nil || to == "" || version == "vývoj" || strings.EqualFold(self, to) {
		return false, nil
	}
	now, e := os.Stat(to)
	fresh := e != nil
	if me, err := os.Stat(self); err == nil && !fresh && os.SameFile(me, now) {
		return false, nil
	}
	if r.call("quit", &struct{}{}) == nil {
		r.wait(false, 10*time.Second)
	} else if r.call("rescan", &struct{}{}) == nil { // verze do 24. 12. 2026 se na dálku ukončit neumí
		return true, errors.New("Běží starší verze. Zavři její černé okno a spusť tenhle program znovu.")
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return true, err
	}
	if err := replace(self, to, 10*time.Second); err != nil {
		return true, err
	}
	if fresh {
		setRun(runCore) // jde vypnout v Nastavení i u hodin
		shortcut(to)
	}
	register(to)
	if bootOn(r) || autostart() && offerBoot(r) {
		if err := startTask(); err == nil && r.wait(true, 40*time.Second) {
			exec.Command(to, "-ikona").Start()
			return true, r.show()
		}
	}
	return true, exec.Command(to, "-zde").Start()
}

// replace vymění program i za běhu: běžící soubor smazat nejde, přejmenovat ano. Odložené kopie uklidí příští výměna.
func replace(from, to string, wait time.Duration) error {
	if err := copyFile(from, to+".nova"); err != nil {
		return err
	}
	old, _ := filepath.Glob(to + ".stara*")
	for _, f := range old {
		os.Remove(f)
	}
	for end := time.Now().Add(wait); ; time.Sleep(100 * time.Millisecond) {
		err := os.Rename(to+".nova", to)
		if err == nil {
			return nil
		}
		away := fmt.Sprintf("%s.stara%d", to, time.Now().UnixNano())
		if os.Rename(to, away) == nil {
			if err = os.Rename(to+".nova", to); err == nil {
				return nil
			}
			os.Rename(away, to)
		}
		if time.Now().After(end) {
			return errors.New("nová verze nejde uložit, ukonči běžící Sync OtuTom ikonou u hodin a zkus to znovu")
		}
	}
}

// Ve Windows se instaluje po klepnutí.
func selfUpdate() bool    { return false }
func trial(running) error { return nil }

// installNew spustí staženou verzi; ta se stejně jako po ručním otevření sama nainstaluje a tuhle ukončí.
// Jádro spuštěné systémem vymění program samo a hlídač pustí novou verzi, i když nikdo není přihlášený.
func (p *program) installNew(path string) error {
	if p.core {
		if err := replace(path, target(), time.Second); err != nil {
			return err
		}
		register(target())
		go p.restart()
		return nil
	}
	if self, err := os.Executable(); err != nil || !strings.EqualFold(self, target()) {
		return errors.New("tahle kopie není nainstalovaná, novou verzi stáhni z webu")
	}
	return exec.Command(path).Start()
}

// respawn pustí program znovu se stejnými parametry; tenhle hned skončí.
func respawn() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	return exec.Command(self, os.Args[1:]...).Start()
}

func copyFile(from, to string) error {
	a, err := os.Open(from)
	if err != nil {
		return err
	}
	defer a.Close()
	b, err := os.Create(to)
	if err != nil {
		return err
	}
	_, err = io.Copy(b, a)
	return errors.Join(err, b.Sync(), b.Close())
}

// shortcut přidá aplikaci do nabídky Start.
func shortcut(to string) {
	c := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command",
		`$s=(New-Object -ComObject WScript.Shell).CreateShortcut([Environment]::GetFolderPath('Programs')+'\Sync OtuTom.lnk');$s.TargetPath=$env:SYNC_CIL;$s.Save()`)
	c.Env = append(os.Environ(), "SYNC_CIL="+to)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	c.Run()
}

func autostart() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	_, _, err = k.GetStringValue(runName)
	return err == nil
}

// Co se spustí po přihlášení: celá aplikace, nebo jen ikona k jádru, které už běží od zapnutí počítače.
const (
	runCore = "-bez-okna"
	runIcon = "-ikona"
)

// setRun zapíše spuštění po přihlášení, prázdné ho zruší.
func setRun(arg string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if arg == "" {
		if err = k.DeleteValue(runName); errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	return k.SetStringValue(runName, `"`+target()+`" `+arg)
}

func setAutostart(r running, on bool) error {
	if on {
		return setRun(runCore)
	}
	if bootOn(r) {
		if err := os.WriteFile(bootFile(r), []byte(bootOff), 0o600); err != nil {
			return err
		}
	}
	return setRun("")
}

// ---- ikona u hodin ----

var (
	user32  = windows.NewLazySystemDLL("user32.dll")
	shell32 = windows.NewLazySystemDLL("shell32.dll")

	pRegisterClass = user32.NewProc("RegisterClassExW")
	pCreateWindow  = user32.NewProc("CreateWindowExW")
	pDefWindowProc = user32.NewProc("DefWindowProcW")
	pGetMessage    = user32.NewProc("GetMessageW")
	pDispatch      = user32.NewProc("DispatchMessageW")
	pPostMessage   = user32.NewProc("PostMessageW")
	pRegisterMsg   = user32.NewProc("RegisterWindowMessageW")
	pCreateIcon    = user32.NewProc("CreateIconFromResourceEx")
	pCreateMenu    = user32.NewProc("CreatePopupMenu")
	pAppendMenu    = user32.NewProc("AppendMenuW")
	pDestroyMenu   = user32.NewProc("DestroyMenu")
	pTrackMenu     = user32.NewProc("TrackPopupMenu")
	pForeground    = user32.NewProc("SetForegroundWindow")
	pCursorPos     = user32.NewProc("GetCursorPos")
	pNotifyIcon    = shell32.NewProc("Shell_NotifyIconW")
)

const (
	wmNull      = 0x0000
	wmClose     = 0x0010
	wmLButtonUp = 0x0202
	wmRButtonUp = 0x0205
	wmTray      = 0x8001
	wmQuit      = 0x8002
	wmTip       = 0x8003
)

type wndClass struct {
	Size, Style                        uint32
	Proc                               uintptr
	ClsExtra, WndExtra                 int32
	Instance, Icon, Cursor, Background uintptr
	Menu, Class                        *uint16
	IconSm                             uintptr
}

type point struct{ X, Y int32 }

type message struct {
	Wnd     uintptr
	Msg     uint32
	W, L    uintptr
	Time    uint32
	Pt      point
	Private uint32
}

type notifyIcon struct {
	Size            uint32
	Wnd             uintptr
	ID, Flags, Msg  uint32
	Icon            uintptr
	Tip             [128]uint16
	State, StateMsk uint32
	Info            [256]uint16
	Version         uint32
	InfoTitle       [64]uint16
	InfoFlags       uint32
	Guid            windows.GUID
	Balloon         uintptr
}

// say přeloží text do jazyka Windows.
var say = func() func(string) string {
	code := "cs"
	if l, err := windows.GetUserPreferredUILanguages(windows.MUI_LANGUAGE_NAME); err == nil && len(l) > 0 {
		code = l[0]
	}
	return texts.For(code).Say
}()

// tray drží ikonu u hodin, dokud se nezavře quit.
func tray(i *icon) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	d := notifyIcon{ID: 1, Flags: 1 | 2 | 4, Msg: wmTray}
	d.Size = uint32(unsafe.Sizeof(d))
	d.Icon, _, _ = pCreateIcon.Call(uintptr(unsafe.Pointer(&iconPNG[0])), uintptr(len(iconPNG)), 1, 0x00030000, 32, 32, 0)
	var text atomic.Value
	text.Store("spouští se")
	tip := func() {
		clear(d.Tip[:])
		t, _ := windows.UTF16FromString("Sync OtuTom · " + say(text.Load().(string)))
		copy(d.Tip[:len(d.Tip)-1], t)
	}
	name, _ := windows.UTF16PtrFromString("SyncOtuTomIkona")
	created, _ := windows.UTF16PtrFromString("TaskbarCreated")
	again, _, _ := pRegisterMsg.Call(uintptr(unsafe.Pointer(created)))
	done := false
	proc := windows.NewCallback(func(w, msg, wp, lp uintptr) uintptr {
		switch {
		case msg == wmTray && lp == wmLButtonUp:
			go i.open()
		case msg == wmTray && lp == wmRButtonUp:
			menu(i, w)
		case msg == wmTip:
			tip()
			pNotifyIcon.Call(1, uintptr(unsafe.Pointer(&d)))
		case msg == again: // Průzkumník se restartoval
			pNotifyIcon.Call(0, uintptr(unsafe.Pointer(&d)))
		case msg == wmQuit || msg == wmClose:
			done = true
		default:
			r, _, _ := pDefWindowProc.Call(w, msg, wp, lp)
			return r
		}
		return 0
	})
	c := wndClass{Proc: proc, Class: name}
	c.Size = uint32(unsafe.Sizeof(c))
	pRegisterClass.Call(uintptr(unsafe.Pointer(&c)))
	w, _, _ := pCreateWindow.Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(name)), 0, 0, 0, 0, 0, 0, 0, 0, 0)
	if w == 0 {
		<-i.quit
		return
	}
	d.Wnd = w
	tip()
	pNotifyIcon.Call(0, uintptr(unsafe.Pointer(&d)))
	defer pNotifyIcon.Call(2, uintptr(unsafe.Pointer(&d)))
	go func() {
		for {
			l := i.r.look()
			if i.stale(l) && exec.Command(target(), "-ikona").Start() == nil {
				i.close()
			}
			if l.text != text.Load() {
				text.Store(l.text)
				pPostMessage.Call(w, wmTip, 0, 0)
			}
			select {
			case <-i.quit:
				pPostMessage.Call(w, wmQuit, 0, 0)
				return
			case <-time.After(3 * time.Second):
			}
		}
	}()
	var m message
	for !done {
		if r, _, _ := pGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 {
			break
		}
		pDispatch.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func (i *icon) open() {
	if err := i.r.show(); err != nil {
		alert(err.Error())
	}
}

func menu(i *icon, w uintptr) {
	m, _, _ := pCreateMenu.Call()
	defer pDestroyMenu.Call(m)
	add := func(id, flags uintptr, text string) {
		t, _ := windows.UTF16PtrFromString(say(text))
		pAppendMenu.Call(m, flags, id, uintptr(unsafe.Pointer(t)))
	}
	l := i.r.look()
	pause, check, live := "Pozastavit složky", uintptr(0), uintptr(1) // 1 = šedá
	if l.ok {
		live = 0
	}
	if l.paused {
		pause = "Pokračovat"
	}
	if autostart() {
		check = 8
	}
	add(1, 0, "Otevřít")
	add(2, live, pause)
	add(3, check, "Spouštět automaticky")
	add(0, 0x800, "")
	add(4, 0, "Ukončit")
	var pt point
	pCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	pForeground.Call(w) // jinak se nabídka kliknutím vedle nezavře
	id, _, _ := pTrackMenu.Call(m, 0x0100|0x0002, uintptr(pt.X), uintptr(pt.Y), 0, w, 0)
	pPostMessage.Call(w, wmNull, 0, 0)
	switch id {
	case 1:
		go i.open()
	case 2:
		if err := i.r.pause(!l.paused); err != nil {
			alert(err.Error())
		}
	case 3:
		if err := setAutostart(i.r, check == 0); err != nil {
			alert(err.Error())
		}
	case 4:
		go i.end()
	}
}
