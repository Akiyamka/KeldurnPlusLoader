package main

// Windows front end: one small window (status line, progress bar, detail line, Cancel button),
// plain Win32 through syscall so the .exe needs nothing installed. Visual styles and DPI awareness
// come from the embedded application manifest (winres/winres.json).

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"keldurn-plus-loader/internal/update"
)

func init() { runtime.LockOSThread() } // all window calls stay on the main thread

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	comctl32 = syscall.NewLazyDLL("comctl32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	ole32    = syscall.NewLazyDLL("ole32.dll")

	pRegisterClassExW   = user32.NewProc("RegisterClassExW")
	pCreateWindowExW    = user32.NewProc("CreateWindowExW")
	pDefWindowProcW     = user32.NewProc("DefWindowProcW")
	pDestroyWindow      = user32.NewProc("DestroyWindow")
	pShowWindow         = user32.NewProc("ShowWindow")
	pUpdateWindow       = user32.NewProc("UpdateWindow")
	pGetMessageW        = user32.NewProc("GetMessageW")
	pIsDialogMessageW   = user32.NewProc("IsDialogMessageW")
	pTranslateMessage   = user32.NewProc("TranslateMessage")
	pDispatchMessageW   = user32.NewProc("DispatchMessageW")
	pPostMessageW       = user32.NewProc("PostMessageW")
	pSendMessageW       = user32.NewProc("SendMessageW")
	pPostQuitMessage    = user32.NewProc("PostQuitMessage")
	pSetWindowTextW     = user32.NewProc("SetWindowTextW")
	pMessageBoxW        = user32.NewProc("MessageBoxW")
	pLoadCursorW        = user32.NewProc("LoadCursorW")
	pLoadImageW         = user32.NewProc("LoadImageW")
	pGetSystemMetrics   = user32.NewProc("GetSystemMetrics")
	pAdjustWindowRectEx = user32.NewProc("AdjustWindowRectEx")
	pGetDC              = user32.NewProc("GetDC")
	pReleaseDC          = user32.NewProc("ReleaseDC")
	pGetSysColorBrush   = user32.NewProc("GetSysColorBrush")
	pGetSysColor        = user32.NewProc("GetSysColor")
	pSetWindowLongPtrW  = user32.NewProc("SetWindowLongPtrW")
	pGetWindowLongPtrW  = user32.NewProc("GetWindowLongPtrW")
	pEnableWindow       = user32.NewProc("EnableWindow")
	pSetForegroundWin   = user32.NewProc("SetForegroundWindow")

	pGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")
	pCreateMutexW     = kernel32.NewProc("CreateMutexW")

	pCreateFontW    = gdi32.NewProc("CreateFontW")
	pGetDeviceCaps  = gdi32.NewProc("GetDeviceCaps")
	pSetTextColor   = gdi32.NewProc("SetTextColor")
	pSetBkMode      = gdi32.NewProc("SetBkMode")
	pDeleteObject   = gdi32.NewProc("DeleteObject")
	pInitCommonCtls = comctl32.NewProc("InitCommonControlsEx")

	pSHBrowseForFolderW   = shell32.NewProc("SHBrowseForFolderW")
	pSHGetPathFromIDListW = shell32.NewProc("SHGetPathFromIDListW")
	pCoInitializeEx       = ole32.NewProc("CoInitializeEx")
	pCoTaskMemFree        = ole32.NewProc("CoTaskMemFree")
)

const (
	wsOverlapped  = 0x00000000
	wsCaption     = 0x00C00000
	wsSysMenu     = 0x00080000
	wsMinimizeBox = 0x00020000
	wsVisible     = 0x10000000
	wsChild       = 0x40000000
	wsTabStop     = 0x00010000

	ssEndEllipsis  = 0x4000
	ssPathEllipsis = 0x8000
	pbsSmooth      = 0x01
	pbsMarquee     = 0x08
	bsDefPushBtn   = 0x01

	wmDestroy         = 0x0002
	wmClose           = 0x0010
	wmSetFont         = 0x0030
	wmCommand         = 0x0111
	wmCtlColorStatic  = 0x0138
	wmApp             = 0x8000
	msgProgress       = wmApp + 1
	msgDone           = wmApp + 2
	pbmSetPos         = 0x0402
	pbmSetRange32     = 0x0406
	pbmSetMarquee     = 0x040A
	gwlStyle          = ^uintptr(15) // GWL_STYLE (-16)
	idCancel          = 2
	colorWindow       = 5
	colorGrayText     = 17
	logPixelsY        = 90
	smCxScreen        = 0
	smCyScreen        = 1
	imageIcon         = 1
	lrDefaultSize     = 0x40
	lrShared          = 0x8000
	mbOK              = 0x00
	mbYesNo           = 0x04
	mbIconError       = 0x10
	mbIconWarning     = 0x30
	mbIconInformation = 0x40
	mbSetForeground   = 0x10000
	idYes             = 6
	errorAlreadyExist = 183
)

const appTitle = "Keldurn Plus"

type wndClassEx struct {
	size       uint32
	style      uint32
	wndProc    uintptr
	clsExtra   int32
	wndExtra   int32
	instance   uintptr
	icon       uintptr
	cursor     uintptr
	background uintptr
	menuName   *uint16
	className  *uint16
	iconSm     uintptr
}

type point struct{ x, y int32 }

type msg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
	private uint32
}

type rect struct{ left, top, right, bottom int32 }

type browseInfo struct {
	owner       uintptr
	root        uintptr
	displayName *uint16
	title       *uint16
	flags       uint32
	callback    uintptr
	lParam      uintptr
	image       int32
}

func u16(s string) *uint16 { p, _ := syscall.UTF16PtrFromString(s); return p }

type ui struct {
	hwnd, status, bar, detail, cancel uintptr
	font, bold                        uintptr
	dpi                               int

	mu       sync.Mutex
	progress update.Progress
	marquee  bool
	result   *update.Result
	err      error

	root, self string
	cancelRun  context.CancelFunc
}

var app ui

func (u *ui) px(v int) int32 { return int32(v * u.dpi / 96) }

func main() {
	// One loader at a time: a second double-click just exits.
	_, _, lastErr := pCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(u16(`Local\KeldurnPlusLoader`))))
	if errno, ok := lastErr.(syscall.Errno); ok && errno == errorAlreadyExist {
		return
	}
	pCoInitializeEx.Call(0, 2) // apartment-threaded, for the folder picker

	self, err := selfPath()
	if err != nil {
		msgBox(0, "Не удалось определить папку загрузчика: "+err.Error(), mbIconError)
		return
	}
	update.CleanupOldSelf(self)
	app.root, app.self = filepath.Dir(self), self

	if err := app.createWindow(); err != nil {
		msgBox(0, "Не удалось открыть окно: "+err.Error(), mbIconError)
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	app.cancelRun = cancel
	opt, err := syncOptions(app.root, app.self, func(p update.Progress) {
		app.mu.Lock()
		app.progress = p
		app.mu.Unlock()
		pPostMessageW.Call(app.hwnd, msgProgress, 0, 0)
	})
	if err != nil {
		app.finish(nil, err)
	} else {
		go func() {
			res, err := update.Sync(ctx, opt)
			app.finish(res, err)
		}()
	}

	var m msg
	for {
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		if r, _, _ := pIsDialogMessageW.Call(app.hwnd, uintptr(unsafe.Pointer(&m))); r != 0 {
			continue
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		pDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	os.Exit(0)
}

func (u *ui) finish(res *update.Result, err error) {
	u.mu.Lock()
	u.result, u.err = res, err
	u.mu.Unlock()
	pPostMessageW.Call(u.hwnd, msgDone, 0, 0)
}

func (u *ui) createWindow() error {
	inst, _, _ := pGetModuleHandleW.Call(0)
	icc := [2]uint32{8, 0x20 /* ICC_PROGRESS_CLASS */}
	pInitCommonCtls.Call(uintptr(unsafe.Pointer(&icc)))

	dc, _, _ := pGetDC.Call(0)
	dpi, _, _ := pGetDeviceCaps.Call(dc, logPixelsY)
	pReleaseDC.Call(0, dc)
	u.dpi = int(dpi)
	if u.dpi < 96 {
		u.dpi = 96
	}
	mkFont := func(pt, weight int) uintptr {
		f, _, _ := pCreateFontW.Call(uintptr(int32(-pt*u.dpi/72)), 0, 0, 0, uintptr(weight), 0, 0, 0,
			1 /* DEFAULT_CHARSET */, 0, 0, 5 /* CLEARTYPE_QUALITY */, 0, uintptr(unsafe.Pointer(u16("Segoe UI"))))
		return f
	}
	u.font, u.bold = mkFont(9, 400), mkFont(11, 600)

	icon, _, _ := pLoadImageW.Call(inst, uintptr(unsafe.Pointer(u16("APP"))), imageIcon, 0, 0, lrDefaultSize|lrShared)
	cursor, _, _ := pLoadCursorW.Call(0, 32512 /* IDC_ARROW */)
	brush, _, _ := pGetSysColorBrush.Call(colorWindow)
	class := u16("KeldurnPlusLoaderWindow")
	wc := wndClassEx{
		wndProc:    syscall.NewCallback(wndProc),
		instance:   inst,
		icon:       icon,
		cursor:     cursor,
		background: brush,
		className:  class,
		iconSm:     icon,
	}
	wc.size = uint32(unsafe.Sizeof(wc))
	if r, _, err := pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return err
	}

	const clientW, clientH = 460, 150
	style := uintptr(wsOverlapped | wsCaption | wsSysMenu | wsMinimizeBox)
	rc := rect{0, 0, u.px(clientW), u.px(clientH)}
	pAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(&rc)), style, 0, 0)
	w, h := rc.right-rc.left, rc.bottom-rc.top
	sw, _, _ := pGetSystemMetrics.Call(smCxScreen)
	sh, _, _ := pGetSystemMetrics.Call(smCyScreen)
	x, y := (int32(sw)-w)/2, (int32(sh)-h)/2

	hwnd, _, err := pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(class)),
		uintptr(unsafe.Pointer(u16(appTitle))), style,
		uintptr(x), uintptr(y), uintptr(w), uintptr(h), 0, 0, inst, 0)
	if hwnd == 0 {
		return err
	}
	u.hwnd = hwnd

	child := func(class, text string, style uintptr, x, y, w, h int, id uintptr, font uintptr) uintptr {
		c, _, _ := pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16(class))), uintptr(unsafe.Pointer(u16(text))),
			wsChild|wsVisible|style, uintptr(u.px(x)), uintptr(u.px(y)), uintptr(u.px(w)), uintptr(u.px(h)), hwnd, id, inst, 0)
		pSendMessageW.Call(c, wmSetFont, font, 1)
		return c
	}
	u.status = child("STATIC", "Проверяю обновления…", ssEndEllipsis, 20, 18, 420, 24, 0, u.bold)
	u.bar = child("msctls_progress32", "", pbsSmooth|pbsMarquee, 20, 52, 420, 16, 0, u.font)
	u.detail = child("STATIC", "", ssPathEllipsis, 20, 76, 420, 20, 0, u.font)
	child("STATIC", "версия загрузчика "+version, 0, 20, 116, 260, 20, 0, u.font)
	u.cancel = child("BUTTON", "Отмена", wsTabStop|bsDefPushBtn, 340, 108, 100, 30, idCancel, u.font)
	pSendMessageW.Call(u.bar, pbmSetRange32, 0, 1000)
	pSendMessageW.Call(u.bar, pbmSetMarquee, 1, 30)
	u.marquee = true

	pShowWindow.Call(hwnd, 5 /* SW_SHOW */)
	pUpdateWindow.Call(hwnd)
	pSetForegroundWin.Call(hwnd)
	return nil
}

func wndProc(hwnd, message, wParam, lParam uintptr) uintptr {
	switch message {
	case msgProgress:
		app.showProgress()
		return 0
	case msgDone:
		app.done()
		return 0
	case wmCommand:
		if wParam&0xffff == idCancel {
			app.requestCancel()
		}
		return 0
	case wmClose:
		app.requestCancel()
		return 0
	case wmCtlColorStatic:
		if lParam == app.detail {
			c, _, _ := pGetSysColor.Call(colorGrayText)
			pSetTextColor.Call(wParam, c)
		}
		pSetBkMode.Call(wParam, 1 /* TRANSPARENT */)
		b, _, _ := pGetSysColorBrush.Call(colorWindow)
		return b
	case wmDestroy:
		pPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := pDefWindowProcW.Call(hwnd, message, wParam, lParam)
	return r
}

func setText(h uintptr, s string) { pSetWindowTextW.Call(h, uintptr(unsafe.Pointer(u16(s)))) }

func (u *ui) setMarquee(on bool) {
	if on == u.marquee {
		return
	}
	u.marquee = on
	style, _, _ := pGetWindowLongPtrW.Call(u.bar, gwlStyle)
	if on {
		style |= pbsMarquee
	} else {
		style &^= pbsMarquee
	}
	pSetWindowLongPtrW.Call(u.bar, gwlStyle, style)
	pSendMessageW.Call(u.bar, pbmSetMarquee, boolPtr(on), 30)
}

func boolPtr(b bool) uintptr {
	if b {
		return 1
	}
	return 0
}

func (u *ui) showProgress() {
	u.mu.Lock()
	p := u.progress
	u.mu.Unlock()
	switch p.Stage {
	case update.StageChecking:
		setText(u.status, "Проверяю обновления…")
		u.setMarquee(true)
	case update.StageDownloading:
		setText(u.status, "Загружаю обновление…")
		u.setMarquee(false)
		if p.Total > 0 {
			pSendMessageW.Call(u.bar, pbmSetPos, uintptr(p.Done*1000/p.Total), 0)
			setText(u.detail, fmt.Sprintf("%s из %s МБ   %s", humanMB(p.Done), humanMB(p.Total), p.File))
		}
	case update.StageInstalling:
		setText(u.status, "Устанавливаю…")
		setText(u.detail, "")
		u.setMarquee(false)
		pSendMessageW.Call(u.bar, pbmSetPos, 1000, 0)
	}
}

func (u *ui) requestCancel() {
	if u.cancelRun != nil {
		u.cancelRun()
	}
	setText(u.status, "Отменяю…")
	pEnableWindow.Call(u.cancel, 0)
}

// done runs on the UI thread once syncing ends: report problems, then start the game.
func (u *ui) done() {
	u.mu.Lock()
	res, err := u.result, u.err
	u.mu.Unlock()
	pEnableWindow.Call(u.cancel, 0)

	var st *update.State
	switch {
	case err == nil:
		st = res.State
	case errors.Is(err, context.Canceled):
		pDestroyWindow.Call(u.hwnd)
		return
	default:
		var inUse *update.InUseError
		if errors.As(err, &inUse) {
			msgBox(u.hwnd, "Игра уже запущена — обновить её сейчас нельзя.\n\nЗакройте игру и запустите Keldurn Plus снова.", mbIconWarning)
			pDestroyWindow.Call(u.hwnd)
			return
		}
		st, _ = update.LoadState(u.root)
		if st == nil || st.Launch == nil {
			msgBox(u.hwnd, "Не удалось установить игру.\n\n"+err.Error(), mbIconError)
			pDestroyWindow.Call(u.hwnd)
			return
		}
		var ne *update.NetError
		text := "Не удалось обновить игру.\n\n" + err.Error()
		if errors.As(err, &ne) {
			text = "Нет связи с сервером обновлений, проверить обновления не получилось."
		}
		if msgBox(u.hwnd, text+"\n\nЗапустить игру без обновления?", mbYesNo|mbIconWarning) != idYes {
			pDestroyWindow.Call(u.hwnd)
			return
		}
	}

	setText(u.status, "Запускаю игру…")
	setText(u.detail, "")
	cmd, err := gameCommand(u.root, st)
	for errors.Is(err, errNeedData) {
		if !u.pickDataDir(st) {
			pDestroyWindow.Call(u.hwnd)
			return
		}
		cmd, err = gameCommand(u.root, st)
	}
	if err == nil {
		err = startGame(u.root, cmd)
	}
	if err != nil {
		msgBox(u.hwnd, err.Error(), mbIconError)
	}
	pDestroyWindow.Call(u.hwnd)
}

// pickDataDir asks the player once where the official Keldurn client keeps its game data.
func (u *ui) pickDataDir(st *update.State) bool {
	msgBox(u.hwnd, "Не найдены данные игры Keldurn.\n\nЗапустите обычный клиент Keldurn, чтобы он скачал игру, или укажите папку vd-native (обычно %LOCALAPPDATA%\\Keldurn\\vd-native).", mbIconInformation)
	for {
		buf := make([]uint16, 1024)
		bi := browseInfo{
			owner:       u.hwnd,
			displayName: &buf[0],
			title:       u16("Папка vd-native клиента Keldurn"),
			flags:       0x0001 | 0x0040, // BIF_RETURNONLYFSDIRS | BIF_NEWDIALOGSTYLE
		}
		pidl, _, _ := pSHBrowseForFolderW.Call(uintptr(unsafe.Pointer(&bi)))
		if pidl == 0 {
			return false
		}
		path := make([]uint16, 1024)
		pSHGetPathFromIDListW.Call(pidl, uintptr(unsafe.Pointer(&path[0])))
		pCoTaskMemFree.Call(pidl)
		dir := syscall.UTF16ToString(path)
		if d, ok := dataDirFor(dir); ok {
			st.DataDir = d
			st.Save(u.root)
			return true
		}
		if msgBox(u.hwnd, "В папке\n"+dir+"\nнет данных игры Keldurn (profile\\client\\Data с архивами MPQ).\n\nВыбрать другую папку?", mbYesNo|mbIconWarning) != idYes {
			return false
		}
	}
}

func msgBox(owner uintptr, text string, flags uintptr) uintptr {
	r, _, _ := pMessageBoxW.Call(owner, uintptr(unsafe.Pointer(u16(text))), uintptr(unsafe.Pointer(u16(appTitle))), flags|mbSetForeground)
	return r
}
