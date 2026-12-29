package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/tkotala/sync-otutom-app/internal/node"
	"golang.org/x/sys/windows"
)

// Běh bez přihlášení: úloha Plánovače se spustí se systémem pod účtem uživatele (S4U, bez uloženého hesla). V ní běží
// hlídač (-sluzba hlidat) a ten drží jádro (-jadro). Ikona u hodin je samostatný proces po přihlášení.
// Správce je potřeba jen jednou, k zápisu úlohy a pravidla brány firewall. Vypnutí jen přepíše soubor, který hlídač čte.

const (
	bootYes = "zapnuto"
	bootOff = "vypnuto" // úloha může v systému zůstat, jen nic nespustí
	bootNo  = "nechci"  // uživatel nabídku odmítl, víckrát se sama neukáže
)

func bootFile(r running) string { return filepath.Join(filepath.Dir(r.file), "pri-startu") }

func bootState(r running) string {
	b, _ := os.ReadFile(bootFile(r))
	return strings.TrimSpace(string(b))
}

func bootOn(r running) bool { return bootState(r) == bootYes }

func setBootState(r running, s string) error {
	if err := os.MkdirAll(filepath.Dir(r.file), 0o700); err != nil {
		return err
	}
	return os.WriteFile(bootFile(r), []byte(s), 0o600)
}

// keyVault: jádro spuštěné systémem nemá uživatelův klíč DPAPI, používá klíč počítače.
func keyVault(r running, core bool) node.Vault {
	if core {
		return node.MachineVault()
	}
	if bootState(r) == bootOff {
		node.Rewrap(filepath.Dir(r.file), nil)
	}
	return nil
}

// started: jádro běží. Když ho nespustil systém, patří k němu i ikona u hodin.
func started(p *program) {
	if p.core {
		return
	}
	i := &icon{r: p.r, quit: p.quit}
	i.once.Do(func() {}) // kanál zavírá program
	tray(i)
}

func (p *program) boot() *bool {
	if self, err := os.Executable(); err != nil || !strings.EqualFold(self, target()) {
		return nil
	}
	on := bootOn(p.r)
	return &on
}

func (p *program) setBoot(on bool) error {
	if !on {
		if err := setBootState(p.r, bootOff); err != nil {
			return err
		}
		if autostart() {
			return setRun(runCore)
		}
		return nil
	}
	if p.core { // jen se vrací zpátky, úloha je zapsaná
		return errors.Join(setBootState(p.r, bootYes), setRun(runIcon))
	}
	// O povolení správce si řekne samostatný proces, tenhle při tom skončí.
	return exec.Command(target(), "-sluzba", "zapnout", "-dir", filepath.Dir(p.r.file)).Start()
}

// offerBoot se po instalaci jednou zeptá, zda běžet i bez přihlášení.
func offerBoot(r running) bool {
	if bootState(r) != "" {
		return false
	}
	t, _ := windows.UTF16PtrFromString(say("Má Sync OtuTom synchronizovat hned po zapnutí počítače, i když se nikdo nepřihlásí?\n\n" +
		"Windows se jednou zeptají na povolení správce. Povolí se tím i příjem dat od tvých zařízení v bráně firewall. Změnit to jde v Nastavení aplikace."))
	c, _ := windows.UTF16PtrFromString("Sync OtuTom")
	if yes, _ := windows.MessageBox(0, t, c, windows.MB_YESNO|windows.MB_ICONQUESTION|windows.MB_SETFOREGROUND); yes != 6 {
		setBootState(r, bootNo)
		return false
	}
	if err := enableBoot(r); err != nil {
		alert(err.Error())
		return false
	}
	return true
}

// enableBoot běží u přihlášeného uživatele. Když se cokoli nepovede, vrátí původní stav.
func enableBoot(r running) error {
	was, dir := bootState(r), filepath.Dir(r.file)
	if err := node.Rewrap(dir, node.MachineVault()); err != nil {
		return fmt.Errorf("uložená hesla nejdou připravit pro běh bez přihlášení: %w", err)
	}
	if err := setBootState(r, bootYes); err != nil {
		return err
	}
	sid, err := userSID()
	if err == nil {
		err = elevated("-sluzba", "zapsat", "-uzivatel", sid, "-dir", dir)
	}
	if err != nil {
		setBootState(r, was)
		node.Rewrap(dir, nil)
		return fmt.Errorf("běh bez přihlášení se nepodařilo zapnout: %w", err)
	}
	return setRun(runIcon)
}

// removeBoot smaže úlohu a pravidlo brány, pokud kdy vznikly.
func removeBoot(r running) error {
	if s := bootState(r); s != bootYes && s != bootOff {
		return nil
	}
	sid, err := userSID()
	if err != nil {
		return err
	}
	if err := elevated("-sluzba", "zrusit", "-uzivatel", sid); err != nil {
		return fmt.Errorf("úlohu spouštěnou se systémem se nepodařilo odebrat: %w", err)
	}
	node.Rewrap(filepath.Dir(r.file), nil)
	return os.Remove(bootFile(r))
}

func service(r running, what, sid string) error {
	switch what {
	case "hlidat":
		silent = true
		return watchdog(r)
	case "zapnout":
		err := enableBoot(r)
		if err != nil {
			if !r.alive() { // jádro se kvůli výměně ukončilo
				exec.Command(target(), "-zde").Start()
			}
			return err
		}
		exec.Command(target(), "-ikona").Start()
		return r.show()
	case "zapsat", "zrusit":
		silent = true
		if !sidForm.MatchString(sid) {
			return errors.New("vadný uživatel")
		}
		if what == "zrusit" {
			return unregisterTask(sid)
		}
		self, err := os.Executable()
		if err != nil {
			return err
		}
		if err := registerTask(sid, self, filepath.Dir(r.file)); err != nil {
			return err
		}
		if r.call("quit", &struct{}{}) == nil {
			r.wait(false, 20*time.Second)
		}
		if err = runTask(sid); err == nil && !r.wait(true, 60*time.Second) {
			err = errors.New("jádro se v úloze nespustilo")
		}
		if err != nil {
			unregisterTask(sid)
		}
		return err
	}
	return errors.New("neznámý příkaz")
}

// ---- hlídač a jádro ----

// watchdog drží jádro: po pádu ho pustí znovu, po výměně programu hned. Ukončení uživatelem respektuje.
func watchdog(r running) error {
	profileEnv()
	self, err := os.Executable()
	if err != nil {
		return err
	}
	note, wait := filepath.Join(filepath.Dir(r.file), "spousteni.log"), 5*time.Second
	for bootOn(r) {
		begin := time.Now()
		var out tail
		c := exec.Command(self, "-jadro", "-zde", "-bez-okna", "-dir", filepath.Dir(r.file))
		c.Stderr = &out
		err := c.Run()
		if err == nil {
			return nil
		}
		if c.ProcessState != nil && c.ProcessState.ExitCode() == again {
			continue
		}
		if time.Since(begin) > 10*time.Minute {
			wait = 5 * time.Second
		}
		appendNote(note, fmt.Sprintf("%s jádro skončilo (%v), znovu za %v\n%s\n", begin.Format("2006-01-02 15:04:05"), err, wait, out.b))
		time.Sleep(wait)
		wait = min(2*wait, 5*time.Minute)
	}
	return nil
}

// tail si nechá jen konec výstupu.
type tail struct{ b []byte }

func (t *tail) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if x := len(t.b) - 4096; x > 0 {
		t.b = append([]byte(nil), t.b[x:]...)
	}
	return len(p), nil
}

func appendNote(file, text string) {
	mode := os.O_APPEND
	if st, err := os.Stat(file); err == nil && st.Size() > 64<<10 {
		mode = os.O_TRUNC
	}
	if f, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY|mode, 0o600); err == nil {
		io.WriteString(f, text)
		f.Close()
	}
}

// profileEnv: úloha před přihlášením nemusí mít v prostředí složky uživatele.
func profileEnv() {
	d, err := windows.GetCurrentProcessToken().GetUserProfileDirectory()
	if err != nil || d == "" || strings.EqualFold(d, os.Getenv("USERPROFILE")) {
		return
	}
	os.Setenv("USERPROFILE", d)
	os.Setenv("APPDATA", filepath.Join(d, "AppData", "Roaming"))
	os.Setenv("LOCALAPPDATA", filepath.Join(d, "AppData", "Local"))
}

// ---- Plánovač úloh ----

// Jen skuteční uživatelé (místní, doménoví, účet Microsoft), nikdy systémové účty.
var sidForm = regexp.MustCompile(`^S-1-(5-21|12-1)(-\d{1,10}){4}$`)

func userSID() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
}

func taskName(sid string) string { return "Sync OtuTom " + sid[strings.LastIndexByte(sid, '-')+1:] }

func startTask() error {
	sid, err := userSID()
	if err != nil {
		return err
	}
	return runTask(sid)
}

func startCore(r running) error {
	if bootOn(r) && startTask() == nil && r.wait(true, 20*time.Second) {
		return nil
	}
	return exec.Command(target(), "-zde", "-bez-okna").Start()
}

func runTask(sid string) error { return hidden("schtasks", nil, "/run", "/tn", taskName(sid)) }

func esc(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

func taskXML(sid, exe, dir string) string {
	args := "-sluzba hlidat -dir " + syscall.EscapeArg(dir)
	return `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Author>Sync OtuTom</Author><Description>Synchronizace složek od zapnutí počítače, i bez přihlášení. Vypíná se v Nastavení aplikace Sync OtuTom.</Description></RegistrationInfo>
  <Triggers><BootTrigger><Enabled>true</Enabled></BootTrigger></Triggers>
  <Principals><Principal id="Author"><UserId>` + sid + `</UserId><LogonType>S4U</LogonType><RunLevel>LeastPrivilege</RunLevel></Principal></Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <IdleSettings><StopOnIdleEnd>false</StopOnIdleEnd><RestartOnIdle>false</RestartOnIdle></IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>5</Priority>
  </Settings>
  <Actions Context="Author"><Exec><Command>` + esc(exe) + `</Command><Arguments>` + esc(args) + `</Arguments></Exec></Actions>
</Task>`
}

// Uživatel smí úlohu číst a spustit, měnit jen správce.
func taskACL(sid string) string { return "D:(A;;FA;;;BA)(A;;FA;;;SY)(A;;FRFX;;;" + sid + ")" }

// 6 = vytvořit nebo přepsat, 2 = S4U. Popis úlohy jde prostředím, ne souborem, který by šel cestou zaměnit.
const registerPS = `$ErrorActionPreference='Stop';$s=New-Object -ComObject Schedule.Service;$s.Connect();` +
	`[void]$s.GetFolder('\').RegisterTask($env:SYNC_ULOHA,$env:SYNC_XML,[int]$env:SYNC_JAK,$env:SYNC_SID,$null,2,$env:SYNC_ACL)`

func registerTask(sid, exe, dir string) error {
	if err := hidden("powershell", taskEnv(sid, exe, dir, 6), "-NoProfile", "-NonInteractive", "-Command", registerPS); err != nil {
		return fmt.Errorf("zápis úlohy: %w", err)
	}
	// Jen soukromé rozsahy a Tailscale; na hotspotu bývá síť označená jako veřejná, proto platí pro všechny profily.
	hidden("netsh", nil, "advfirewall", "firewall", "delete", "rule", "name="+taskName(sid))
	if err := hidden("netsh", nil, "advfirewall", "firewall", "add", "rule", "name="+taskName(sid), "dir=in", "action=allow", "program="+exe,
		"remoteip=LocalSubnet,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,100.64.0.0/10", "profile=any", "enable=yes"); err != nil {
		return fmt.Errorf("brána firewall: %w", err)
	}
	return nil
}

func taskEnv(sid, exe, dir string, how int) []string {
	return []string{"SYNC_ULOHA=" + taskName(sid), "SYNC_XML=" + taskXML(sid, exe, dir), "SYNC_SID=" + sid, "SYNC_ACL=" + taskACL(sid), fmt.Sprint("SYNC_JAK=", how)}
}

func unregisterTask(sid string) error {
	hidden("netsh", nil, "advfirewall", "firewall", "delete", "rule", "name="+taskName(sid))
	return hidden("schtasks", nil, "/delete", "/f", "/tn", taskName(sid))
}

func hidden(name string, env []string, args ...string) error {
	c := exec.Command(name, args...)
	c.Env = append(os.Environ(), env...)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if b, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("%w %s", err, strings.TrimSpace(string(b)))
	}
	return nil
}

// ---- povolení správce ----

type shellExecuteInfo struct {
	Size, Mask              uint32
	Wnd                     uintptr
	Verb, File, Params, Dir *uint16
	Show                    int32
	InstApp, IDList         uintptr
	Class                   *uint16
	ClassKey                uintptr
	HotKey                  uint32
	Icon                    uintptr
	Process                 windows.Handle
}

var pShellExecute = shell32.NewProc("ShellExecuteExW")

// elevated spustí tenhle program jako správce a počká, jak dopadl.
func elevated(args ...string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if t := target(); version != "vývoj" && t != "" {
		self = t
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	file, err := windows.UTF16PtrFromString(self)
	if err != nil {
		return err
	}
	params, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(args))
	if err != nil {
		return err
	}
	x := shellExecuteInfo{Mask: 0x40 | 0x100, Verb: verb, File: file, Params: params} // SEE_MASK_NOCLOSEPROCESS | NOASYNC
	x.Size = uint32(unsafe.Sizeof(x))
	if ok, _, err := pShellExecute.Call(uintptr(unsafe.Pointer(&x))); ok == 0 {
		if errors.Is(err, windows.ERROR_CANCELLED) {
			return errors.New("správce to nepovolil")
		}
		return err
	}
	defer windows.CloseHandle(x.Process)
	if _, err := windows.WaitForSingleObject(x.Process, 3*60*1000); err != nil {
		return err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(x.Process, &code); err != nil {
		return err
	}
	if code != 0 {
		return errors.New("Windows úlohu nepřijaly nebo se v ní aplikace nespustila")
	}
	return nil
}

// iconAlone je jen ikona k jádru, které spustil systém. Druhá se nespustí; po výměně verze počká, až ta stará skončí.
func iconAlone(r running) error {
	name, _ := windows.UTF16PtrFromString(`Local\SyncOtuTomIkona`)
	for i := 0; ; i++ {
		h, err := windows.CreateMutex(nil, false, name)
		if err == nil {
			defer windows.CloseHandle(h)
			break
		}
		if h != 0 {
			windows.CloseHandle(h)
		}
		if i == 25 {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	i := &icon{r: r, own: true, quit: make(chan struct{})}
	go func() { // úloha se mohla nespustit, po minutě to převezme přihlášený uživatel
		if !r.wait(true, time.Minute) {
			startCore(r)
		}
	}()
	tray(i)
	return nil
}
