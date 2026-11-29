package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	programName = "MediatorBackup.exe"
	runKey      = `Software\Microsoft\Windows\CurrentVersion\Run`
	uninstalls  = `Software\Microsoft\Windows\CurrentVersion\Uninstall\`
)

// system is what Windows does for the program.
type system struct {
	name       string // of the program, in menus and the registry
	home       string // settings
	programDir string // where it is installed
	startMenu  string
	removed    bool // uninstalled while running

	window atomic.Uintptr // of the icon near the clock
}

func newSystem() (*system, error) {
	local, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
	if err != nil {
		return nil, err
	}
	roaming, err := windows.KnownFolderPath(windows.FOLDERID_RoamingAppData, 0)
	if err != nil {
		return nil, err
	}
	// Tests give their own name and places, to leave the real ones alone.
	or := func(variable, otherwise string) string {
		if v := os.Getenv(variable); v != "" {
			return v
		}
		return otherwise
	}
	name := or("MEDIATOR_BACKUP_NAME", "MEDIA-TOR Backup")
	return &system{
		name:       name,
		home:       or("MEDIATOR_BACKUP_HOME", filepath.Join(roaming, name)),
		programDir: or("MEDIATOR_BACKUP_INSTALL", filepath.Join(local, "Programs", name)),
		startMenu:  filepath.Join(roaming, `Microsoft\Windows\Start Menu\Programs`, name+".lnk"),
	}, nil
}

func (s *system) program() string { return filepath.Join(s.programDir, programName) }

// ComputerName is the name this computer goes by.
func (s *system) ComputerName() string {
	name, err := os.Hostname()
	if err != nil {
		return "Computer"
	}
	return name
}

// DeviceID is made from Windows' own number for this installation and the
// account's, scrambled so that neither can be read from it.
func (s *system) DeviceID() string {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Cryptography`, registry.QUERY_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return ""
	}
	defer key.Close()
	machine, _, err := key.GetStringValue("MachineGuid")
	if err != nil || machine == "" {
		return ""
	}
	account, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte("MEDIA-TOR\x00" + machine + "\x00" + account.User.Sid.String()))
	return hex.EncodeToString(sum[:])
}

// Suggested lists the folders most worth keeping.
func (s *system) Suggested() []string {
	var out []string
	for _, id := range []*windows.KNOWNFOLDERID{windows.FOLDERID_Documents, windows.FOLDERID_Pictures, windows.FOLDERID_Desktop} {
		if path, err := windows.KnownFolderPath(id, 0); err == nil {
			if info, err := os.Stat(path); err == nil && info.IsDir() {
				out = append(out, path)
			}
		}
	}
	return out
}

// Downloads is the person's Downloads folder.
func (s *system) Downloads() string {
	if v := os.Getenv("MEDIATOR_BACKUP_DOWNLOADS"); v != "" {
		return v // set by tests
	}
	path, err := windows.KnownFolderPath(windows.FOLDERID_Downloads, 0)
	if err != nil {
		return ""
	}
	return path
}

// OpenFolder shows a folder in Explorer. "explore" only ever opens folders, so
// nothing downloaded can be started this way.
func (s *system) OpenFolder(path string) error {
	if os.Getenv("MEDIATOR_BACKUP_NO_BROWSER") != "" {
		return nil // set by tests
	}
	verb, err := windows.UTF16PtrFromString("explore")
	if err != nil {
		return err
	}
	target, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, verb, target, nil, nil, windows.SW_SHOWNORMAL)
}

// Forbidden lists Windows' own folders and installed programs.
func (s *system) Forbidden() []string {
	out := []string{s.programDir}
	for _, variable := range []string{"WINDIR", "ProgramFiles", "ProgramFiles(x86)", "ProgramData"} {
		out = append(out, os.Getenv(variable))
	}
	return out
}

// Protect encrypts a secret so that only this Windows account can read it.
func (s *system) Protect(plain []byte) ([]byte, error) { return crypt(plain, true) }

// Unprotect reverses Protect.
func (s *system) Unprotect(sealed []byte) ([]byte, error) { return crypt(sealed, false) }

func crypt(data []byte, protect bool) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("nothing to protect")
	}
	in := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var out windows.DataBlob
	var err error
	if protect {
		err = windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return bytes.Clone(unsafe.Slice(out.Data, out.Size)), nil
}

// --- The folder chooser ---

var (
	shell32 = windows.NewLazySystemDLL("shell32.dll")
	ole32   = windows.NewLazySystemDLL("ole32.dll")

	browseForFolder   = shell32.NewProc("SHBrowseForFolderW")
	pathFromIDList    = shell32.NewProc("SHGetPathFromIDListEx")
	coInitializeEx    = ole32.NewProc("CoInitializeEx")
	coUninitialize    = ole32.NewProc("CoUninitialize")
	coTaskMemFree     = ole32.NewProc("CoTaskMemFree")
	picking           atomic.Bool
	errPickerIsOpened = errors.New("the folder window is already open: look behind the browser")
)

type browseInfo struct {
	owner       uintptr
	root        uintptr
	displayName *uint16
	title       *uint16
	flags       uint32
	callback    uintptr
	param       uintptr
	image       int32
}

// PickFolder shows Windows' window for choosing a folder.
func (s *system) PickFolder() (string, error) {
	if !picking.CompareAndSwap(false, true) {
		return "", errPickerIsOpened
	}
	defer picking.Store(false)
	// The window belongs to the thread that made it.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const apartmentThreaded = 0x2
	if result, _, _ := coInitializeEx.Call(0, apartmentThreaded); int32(result) >= 0 {
		defer coUninitialize.Call()
	}
	// An unseen owner that stays on top keeps the window above the browser.
	owner := topmostOwner()
	if owner != 0 {
		defer destroyWindow.Call(owner)
		setForegroundWindow.Call(owner)
	}
	title, err := windows.UTF16PtrFromString("Choose a folder to back up")
	if err != nil {
		return "", err
	}
	var display [windows.MAX_PATH]uint16
	const onlyFolders, newStyle = 0x1, 0x40
	info := browseInfo{owner: owner, displayName: &display[0], title: title, flags: onlyFolders | newStyle}
	list, _, _ := browseForFolder.Call(uintptr(unsafe.Pointer(&info)))
	if list == 0 {
		return "", nil // cancelled
	}
	defer coTaskMemFree.Call(list)
	path := make([]uint16, 4096)
	if ok, _, _ := pathFromIDList.Call(list, uintptr(unsafe.Pointer(&path[0])), uintptr(len(path)), 0); ok == 0 {
		return "", errors.New("that is not a folder on this computer")
	}
	return windows.UTF16ToString(path), nil
}

// --- Starting with Windows ---

// Installed reports whether this is the installed copy.
func (s *system) Installed() bool {
	self, err := os.Executable()
	return err == nil && strings.EqualFold(filepath.Clean(self), filepath.Clean(s.program()))
}

// Autostart reports whether the program starts when the person signs in.
func (s *system) Autostart() bool {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer key.Close()
	_, _, err = key.GetStringValue(s.name)
	return err == nil
}

// SetAutostart switches starting at sign-in on or off.
func (s *system) SetAutostart(on bool) error {
	key, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	if on {
		return key.SetStringValue(s.name, `"`+s.program()+`" --background`)
	}
	if err := key.DeleteValue(s.name); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}

// --- Installing and removing ---

func (s *system) install() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	s.stopRunning() // an earlier version
	if err := os.MkdirAll(s.programDir, 0o755); err != nil {
		return err
	}
	if err := copyFile(self, s.program()); err != nil {
		return fmt.Errorf("could not copy the program (if it is running, quit it and try again): %w", err)
	}
	if err := s.SetAutostart(true); err != nil {
		return err
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, uninstalls+s.name, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	for name, value := range map[string]string{
		"DisplayName": s.name, "DisplayVersion": version, "Publisher": "MEDIA-TOR",
		"DisplayIcon": s.program(), "InstallLocation": s.programDir,
		"UninstallString": `"` + s.program() + `" --uninstall`,
	} {
		if err := key.SetStringValue(name, value); err != nil {
			return err
		}
	}
	if err := errors.Join(key.SetDWordValue("NoModify", 1), key.SetDWordValue("NoRepair", 1)); err != nil {
		return err
	}
	// The Start menu entry is a convenience: without it the rest still works.
	_ = s.shortcut()
	return exec.Command(s.program()).Start()
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	var out *os.File
	// A program that has just stopped is released a moment later.
	for range 20 {
		if out, err = os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755); err == nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

// shortcut puts the program in the Start menu.
func (s *system) shortcut() error {
	quote := func(v string) string { return "'" + strings.ReplaceAll(v, "'", "''") + "'" }
	script := "$s = (New-Object -ComObject WScript.Shell).CreateShortcut(" + quote(s.startMenu) + "); " +
		"$s.TargetPath = " + quote(s.program()) + "; $s.Description = 'Back up this computer to MEDIA-TOR'; $s.Save()"
	powershell := filepath.Join(os.Getenv("WINDIR"), `System32\WindowsPowerShell\v1.0\powershell.exe`)
	command := exec.Command(powershell, "-NoProfile", "-NonInteractive", "-Command", script)
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	return command.Run()
}

// Uninstall removes everything the program added, except itself, which is
// removed once it has stopped. Backed-up files are not touched.
func (s *system) Uninstall() error {
	if err := s.SetAutostart(false); err != nil {
		return err
	}
	var problems []error
	if err := registry.DeleteKey(registry.CURRENT_USER, uninstalls+s.name); err != nil && !errors.Is(err, registry.ErrNotExist) {
		problems = append(problems, err)
	}
	// Only the program's own files, by name.
	for _, path := range []string{s.startMenu,
		filepath.Join(s.home, "config.json"), filepath.Join(s.home, "done.log"), filepath.Join(s.home, "ui.url"),
		filepath.Join(s.home, "app.log"), filepath.Join(s.home, "app.log.old")} {
		// The log of a running program cannot be removed yet.
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) && !strings.HasPrefix(filepath.Base(path), "app.log") {
			problems = append(problems, err)
		}
	}
	s.removed = true
	return errors.Join(problems...)
}

// removeProgramLater deletes the program file after this process has ended,
// which Windows does not allow before.
func (s *system) removeProgramLater() {
	command := exec.Command(filepath.Join(os.Getenv("WINDIR"), `System32\cmd.exe`))
	// Named files only; the folders go if they are then empty.
	line := fmt.Sprintf(`cmd /d /c ping -n 4 127.0.0.1 >nul & del /f /q "%s" "%s" "%s" & rmdir "%s" & rmdir "%s"`,
		s.program(), filepath.Join(s.home, "app.log"), filepath.Join(s.home, "app.log.old"), s.programDir, s.home)
	command.SysProcAttr = &syscall.SysProcAttr{CmdLine: line, HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	command.Dir = os.Getenv("WINDIR") // not inside the folder being removed
	_ = command.Start()
}

// --- One copy at a time ---

func (s *system) mutexName() (*uint16, error) {
	return windows.UTF16PtrFromString(`Local\` + s.name + " running")
}

// single reports whether this is the only copy running for this account.
func (s *system) single() (release func(), first bool, err error) {
	name, err := s.mutexName()
	if err != nil {
		return nil, false, err
	}
	handle, err := windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		_ = windows.CloseHandle(handle)
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return func() { _ = windows.CloseHandle(handle) }, true, nil
}

func (s *system) running() bool {
	release, first, err := s.single()
	if err != nil {
		return false
	}
	if first {
		release()
	}
	return !first
}

// runningURL is the settings page of the copy that is running.
func (s *system) runningURL() (*url.URL, error) {
	raw, err := os.ReadFile(filepath.Join(s.home, "ui.url"))
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(strings.TrimSpace(string(raw)))
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" {
		return nil, errors.New("the address of the settings page cannot be read")
	}
	return u, nil
}

func (s *system) openRunning() {
	// The first copy may still be starting.
	for range 20 {
		if u, err := s.runningURL(); err == nil {
			openBrowser(u.String())
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	tell("MEDIA-TOR Backup is already running: click its icon near the clock.")
}

// stopRunning asks a running copy to quit, and waits for it.
func (s *system) stopRunning() {
	if !s.running() {
		return
	}
	u, err := s.runningURL()
	if err != nil {
		return
	}
	request, err := http.NewRequest("POST", "http://"+u.Host+"/api/quit", strings.NewReader("{}"))
	if err != nil {
		return
	}
	request.Header.Set("X-Key", u.Fragment)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	if response, err := client.Do(request); err == nil {
		response.Body.Close()
	}
	for range 40 {
		if !s.running() {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// openBrowser opens an address in the person's browser.
func openBrowser(address string) {
	if os.Getenv("MEDIATOR_BACKUP_NO_BROWSER") != "" {
		return // set by tests
	}
	verb, err1 := windows.UTF16PtrFromString("open")
	target, err2 := windows.UTF16PtrFromString(address)
	if err1 == nil && err2 == nil {
		_ = windows.ShellExecute(0, verb, target, nil, nil, windows.SW_SHOWNORMAL)
	}
}
