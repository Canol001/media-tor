package main

// The icon near the clock, and message boxes, using Windows directly.

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"log"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"

	"mediator/internal/backupapp"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	registerClass       = user32.NewProc("RegisterClassExW")
	createWindow        = user32.NewProc("CreateWindowExW")
	destroyWindow       = user32.NewProc("DestroyWindow")
	defaultProc         = user32.NewProc("DefWindowProcW")
	getMessage          = user32.NewProc("GetMessageW")
	translateMessage    = user32.NewProc("TranslateMessage")
	dispatchMessage     = user32.NewProc("DispatchMessageW")
	postQuitMessage     = user32.NewProc("PostQuitMessage")
	postMessage         = user32.NewProc("PostMessageW")
	registerMessage     = user32.NewProc("RegisterWindowMessageW")
	createMenu          = user32.NewProc("CreatePopupMenu")
	appendMenu          = user32.NewProc("AppendMenuW")
	trackMenu           = user32.NewProc("TrackPopupMenu")
	destroyMenu         = user32.NewProc("DestroyMenu")
	cursorPosition      = user32.NewProc("GetCursorPos")
	setForegroundWindow = user32.NewProc("SetForegroundWindow")
	setTimer            = user32.NewProc("SetTimer")
	createIcon          = user32.NewProc("CreateIconFromResourceEx")
	destroyIcon         = user32.NewProc("DestroyIcon")
	messageBox          = user32.NewProc("MessageBoxW")
	notifyIcon          = shell32.NewProc("Shell_NotifyIconW")
	moduleHandle        = kernel32.NewProc("GetModuleHandleW")
)

const (
	wmDestroy       = 0x0002
	wmClose         = 0x0010
	wmEndSession    = 0x0016
	wmTimer         = 0x0113
	wmLeftUp        = 0x0202
	wmRightUp       = 0x0205
	wmApp           = 0x8000
	trayMessage     = wmApp + 1
	balloonClicked  = 0x0405
	notifyAdd       = 0
	notifyModify    = 1
	notifyDelete    = 2
	flagMessage     = 0x1
	flagIcon        = 0x2
	flagTip         = 0x4
	flagInfo        = 0x10
	menuText        = 0x0
	menuGrayed      = 0x1
	menuLine        = 0x800
	menuReturn      = 0x100
	menuRightButton = 0x2
	exTopmost       = 0x8
	exToolWindow    = 0x80
	popup           = 0x80000000
)

type windowClass struct {
	size       uint32
	style      uint32
	proc       uintptr
	classExtra int32
	winExtra   int32
	instance   uintptr
	icon       uintptr
	cursor     uintptr
	background uintptr
	menuName   *uint16
	className  *uint16
	smallIcon  uintptr
}

type point struct{ x, y int32 }

type message struct {
	window  uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	point   point
	private uint32
}

type notifyData struct {
	size        uint32
	window      uintptr
	id          uint32
	flags       uint32
	callback    uint32
	icon        uintptr
	tip         [128]uint16
	state       uint32
	stateMask   uint32
	info        [256]uint16
	version     uint32
	infoTitle   [64]uint16
	infoFlags   uint32
	guid        windows.GUID
	balloonIcon uintptr
}

func utf16(s string) *uint16 {
	p, err := windows.UTF16PtrFromString(s)
	if err != nil {
		p, _ = windows.UTF16PtrFromString("?")
	}
	return p
}

// fill copies as much of s as fits, ending with a zero.
func fill(into []uint16, s string) {
	encoded, err := windows.UTF16FromString(s)
	if err != nil {
		return
	}
	n := copy(into, encoded)
	into[min(n, len(into)-1)] = 0
}

func ask(question string) bool {
	const yesNo, questionIcon, front, yes = 0x4, 0x20, 0x10000, 6
	answer, _, _ := messageBox.Call(0, uintptr(unsafe.Pointer(utf16(question))), uintptr(unsafe.Pointer(utf16("MEDIA-TOR Backup"))), yesNo|questionIcon|front)
	return answer == yes
}

func tell(text string) {
	const warning, front = 0x30, 0x10000
	messageBox.Call(0, uintptr(unsafe.Pointer(utf16(text))), uintptr(unsafe.Pointer(utf16("MEDIA-TOR Backup"))), warning|front)
}

// topmostOwner makes an unseen window that other windows can sit on top of.
func topmostOwner() uintptr {
	window, _, _ := createWindow.Call(exTopmost|exToolWindow, uintptr(unsafe.Pointer(utf16("STATIC"))), 0, popup, 0, 0, 0, 0, 0, 0, 0, 0)
	return window
}

// picture draws the icon: a white folder on a blue square.
func picture(size int) ([]byte, error) {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	box := func(x0, y0, x1, y1 int, c color.NRGBA) { // in 32nds of the size
		for y := y0 * size / 32; y < y1*size/32; y++ {
			for x := x0 * size / 32; x < x1*size/32; x++ {
				img.SetNRGBA(x, y, c)
			}
		}
	}
	blue, white := color.NRGBA{26, 98, 205, 255}, color.NRGBA{255, 255, 255, 255}
	box(1, 0, 31, 32, blue)
	box(0, 1, 32, 31, blue)
	box(6, 8, 15, 12, white)
	box(6, 11, 26, 24, white)
	var out bytes.Buffer
	err := png.Encode(&out, img)
	return out.Bytes(), err
}

func loadIcon() uintptr {
	const size, version3 = 32, 0x00030000
	raw, err := picture(size)
	if err != nil {
		return 0
	}
	icon, _, _ := createIcon.Call(uintptr(unsafe.Pointer(&raw[0])), uintptr(len(raw)), 1, version3, size, size, 0)
	return icon
}

// Quit ends the program, from any thread.
func (s *system) Quit() {
	if window := s.window.Load(); window != 0 {
		postMessage.Call(window, wmClose, 0, 0)
	}
}

// runTray shows the icon until the person quits.
func (s *system) runTray(app *backupapp.App, settings string) error {
	// A window's messages arrive on the thread that made it.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	icon := loadIcon()
	if icon != 0 {
		defer destroyIcon.Call(icon)
	}
	instance, _, _ := moduleHandle.Call(0)
	// Sent when the taskbar restarts, which forgets every icon.
	taskbarCreated, _, _ := registerMessage.Call(uintptr(unsafe.Pointer(utf16("TaskbarCreated"))))

	data := notifyData{id: 1, flags: flagMessage | flagIcon | flagTip, callback: trayMessage, icon: icon}
	data.size = uint32(unsafe.Sizeof(data))
	update := func(action uintptr) bool {
		fill(data.tip[:], "MEDIA-TOR Backup: "+app.Summary())
		ok, _, _ := notifyIcon.Call(action, uintptr(unsafe.Pointer(&data)))
		return ok != 0
	}
	menu := func(window uintptr) {
		handle, _, _ := createMenu.Call()
		if handle == 0 {
			return
		}
		defer destroyMenu.Call(handle)
		add := func(flags, id uintptr, text string) {
			appendMenu.Call(handle, flags, id, uintptr(unsafe.Pointer(utf16(text))))
		}
		const open, now, pause, quit = 1, 2, 3, 4
		add(menuText|menuGrayed, 0, app.Summary())
		add(menuLine, 0, "")
		add(menuText, open, "Open settings")
		add(menuText, now, "Back up now")
		if app.Paused() {
			add(menuText, pause, "Continue backing up")
		} else {
			add(menuText, pause, "Pause backing up")
		}
		add(menuLine, 0, "")
		add(menuText, quit, "Quit")
		var at point
		cursorPosition.Call(uintptr(unsafe.Pointer(&at)))
		// Without this the menu stays open when clicking elsewhere.
		setForegroundWindow.Call(window)
		chosen, _, _ := trackMenu.Call(handle, menuReturn|menuRightButton, uintptr(at.x), uintptr(at.y), 0, window, 0)
		switch chosen {
		case open:
			openBrowser(settings)
		case now:
			app.Now()
		case pause:
			if err := app.SetPaused(!app.Paused()); err != nil {
				log.Print(err)
			}
		case quit:
			destroyWindow.Call(window)
		}
	}

	proc := windows.NewCallback(func(window, msg, wParam, lParam uintptr) uintptr {
		switch {
		case msg == trayMessage:
			switch lParam & 0xffff {
			case wmLeftUp, balloonClicked:
				openBrowser(settings)
			case wmRightUp:
				menu(window)
			}
			return 0
		case msg == wmTimer:
			data.flags = flagMessage | flagIcon | flagTip
			if !update(notifyModify) {
				update(notifyAdd) // the taskbar was not ready before
			}
			return 0
		case taskbarCreated != 0 && msg == taskbarCreated:
			update(notifyAdd)
			return 0
		case msg == wmClose, msg == wmEndSession && wParam != 0:
			destroyWindow.Call(window)
			return 0
		case msg == wmDestroy:
			notifyIcon.Call(notifyDelete, uintptr(unsafe.Pointer(&data)))
			postQuitMessage.Call(0)
			return 0
		}
		result, _, _ := defaultProc.Call(window, msg, wParam, lParam)
		return result
	})

	class := windowClass{proc: proc, instance: instance, className: utf16("MediatorBackup")}
	class.size = uint32(unsafe.Sizeof(class))
	if atom, _, err := registerClass.Call(uintptr(unsafe.Pointer(&class))); atom == 0 {
		return err
	}
	window, _, err := createWindow.Call(0, uintptr(unsafe.Pointer(class.className)), uintptr(unsafe.Pointer(utf16(s.name))),
		0, 0, 0, 0, 0, 0, 0, instance, 0)
	if window == 0 {
		return err
	}
	s.window.Store(window)
	defer s.window.Store(0)
	data.window = window
	if !update(notifyAdd) {
		// Tried again by the timer, for example when the taskbar is not ready.
		log.Print("the icon near the clock could not be shown yet")
	} else {
		log.Print("the icon is shown near the clock")
		// Says where the program went, the first time.
		if app.Status().Paired == nil {
			data.flags = flagInfo
			fill(data.infoTitle[:], "MEDIA-TOR Backup is running")
			fill(data.info[:], "Click this icon to connect it to your server.")
			notifyIcon.Call(notifyModify, uintptr(unsafe.Pointer(&data)))
		}
	}
	setTimer.Call(window, 1, 2000, 0)

	var m message
	for {
		result, _, err := getMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		switch int32(result) {
		case 0:
			return nil
		case -1:
			return errors.Join(errors.New("the window stopped working"), err)
		}
		translateMessage.Call(uintptr(unsafe.Pointer(&m)))
		dispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}
