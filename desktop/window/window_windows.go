//go:build windows

// Package window manages the native desktop UI window (Edge WebView2 on
// Windows, with automatic fallback to the system browser).
package window

import (
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/jchv/go-webview2"
	"github.com/tailcat-easy/tailcat-easy/desktop/icon"
	"golang.org/x/sys/windows"
)

const (
	defaultClientWidth  = 440
	defaultClientHeight = 700
	minClientWidth      = 380
	minClientHeight     = 560

	coinitApartmentThreaded = 0x2
	swRestore               = 9
	wmSize                  = 0x0005
	wmClose                 = 0x0010
	wmEraseBkgnd            = 0x0014
	wmSetIcon               = 0x0080
	wmExitSizeMove          = 0x0232
	wmDPIChanged            = 0x02E0
	iconSmall               = 0
	iconBig                 = 1
	imageIcon               = 1
	lrLoadFromFile          = 0x0010

	gwlpWndProc       = ^uintptr(3) // -4
	gclpHbrBackground = ^uintptr(9) // -10

	swpNoSize     = 0x0001
	swpNoMove     = 0x0002
	swpNoZOrder   = 0x0004
	swpNoActivate = 0x0010

	monitorDefaultToNearest = 2
	logPixelsX              = 88

	dpiAwarenessPerMonitorV2 = ^uintptr(3) // (DPI_AWARENESS_CONTEXT)-4
	processPerMonitorDPI     = 2

	dwmwaUseImmersiveDarkMode   = 20
	dwmwaUseImmersiveDarkMode19 = 19

	// Win32 COLORREF is 0x00BBGGRR — matches pure neutral CSS --bg (#111111).
	darkBgColorRef = 0x00111111
)

type winRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type monitorInfo struct {
	Size    uint32
	Monitor winRect
	Work    winRect
	Flags   uint32
}

type subclassState struct {
	origProc  uintptr
	darkBrush uintptr
	wv        webview2.WebView
}

var (
	ole32              = syscall.NewLazyDLL("ole32.dll")
	procCoInitializeEx = ole32.NewProc("CoInitializeEx")
	procCoUninitialize = ole32.NewProc("CoUninitialize")

	user32                        = syscall.NewLazyDLL("user32.dll")
	procShowWindow                = user32.NewProc("ShowWindow")
	procSetForeground             = user32.NewProc("SetForegroundWindow")
	procSendMessageW              = user32.NewProc("SendMessageW")
	procPostMessageW              = user32.NewProc("PostMessageW")
	procLoadImageW                = user32.NewProc("LoadImageW")
	procDestroyIcon               = user32.NewProc("DestroyIcon")
	procSetProcessDpiAwarenessCtx = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware        = user32.NewProc("SetProcessDPIAware")
	procGetDpiForWindow           = user32.NewProc("GetDpiForWindow")
	procGetDpiForSystem           = user32.NewProc("GetDpiForSystem")
	procGetDC                     = user32.NewProc("GetDC")
	procReleaseDC                 = user32.NewProc("ReleaseDC")
	procGetClientRect             = user32.NewProc("GetClientRect")
	procGetWindowRect             = user32.NewProc("GetWindowRect")
	procFillRect                  = user32.NewProc("FillRect")
	procSetWindowPos              = user32.NewProc("SetWindowPos")
	procMonitorFromWindow         = user32.NewProc("MonitorFromWindow")
	procGetMonitorInfoW           = user32.NewProc("GetMonitorInfoW")
	procSetWindowLongPtrW         = user32.NewProc("SetWindowLongPtrW")
	procSetClassLongPtrW          = user32.NewProc("SetClassLongPtrW")
	procCallWindowProcW           = user32.NewProc("CallWindowProcW")
	procGetSystemMetrics          = user32.NewProc("GetSystemMetrics")
	procGetSystemMetricsForDpi    = user32.NewProc("GetSystemMetricsForDpi")

	shcore                     = syscall.NewLazyDLL("shcore.dll")
	procSetProcessDpiAwareness = shcore.NewProc("SetProcessDpiAwareness")

	gdi32                = syscall.NewLazyDLL("gdi32.dll")
	procGetDeviceCaps    = gdi32.NewProc("GetDeviceCaps")
	procCreateSolidBrush = gdi32.NewProc("CreateSolidBrush")

	kernel32          = syscall.NewLazyDLL("kernel32.dll")
	procRtlMoveMemory = kernel32.NewProc("RtlMoveMemory")

	dwmapi                    = syscall.NewLazyDLL("dwmapi.dll")
	procDwmSetWindowAttribute = dwmapi.NewProc("DwmSetWindowAttribute")

	dpiInitOnce sync.Once

	subclassMu       sync.RWMutex
	subclassMap      = map[uintptr]*subclassState{}
	subclassProcOnce sync.Once
	subclassProcPtr  uintptr

	darkBrushOnce sync.Once
	darkBgBrush   uintptr
)

func getDarkBgBrush() uintptr {
	darkBrushOnce.Do(func() {
		darkBgBrush, _, _ = procCreateSolidBrush.Call(darkBgColorRef)
	})
	return darkBgBrush
}

func init() {
	// Must run before systray or WebView2 creates any HWND so Windows renders
	// crisp native HiDPI pixels instead of blurry 96-DPI bitmap upscaling.
	enableDPIAwareness()
	// Match CSS --bg (#111111) before WebView2 initializes its controller so
	// initial paint, resize, or DirectComposition surface resets never flash white.
	if os.Getenv("WEBVIEW2_DEFAULT_BACKGROUND_COLOR") == "" {
		_ = os.Setenv("WEBVIEW2_DEFAULT_BACKGROUND_COLOR", "0xFF111111")
	}
}

func enableDPIAwareness() {
	dpiInitOnce.Do(func() {
		if procSetProcessDpiAwarenessCtx.Find() == nil {
			if r, _, _ := procSetProcessDpiAwarenessCtx.Call(dpiAwarenessPerMonitorV2); r != 0 {
				return
			}
		}
		if procSetProcessDpiAwareness.Find() == nil {
			if r, _, _ := procSetProcessDpiAwareness.Call(processPerMonitorDPI); r == 0 {
				return
			}
		}
		if procSetProcessDPIAware.Find() == nil {
			_, _, _ = procSetProcessDPIAware.Call()
		}
	})
}

func systemDPI() uint32 {
	if procGetDpiForSystem.Find() == nil {
		if dpi, _, _ := procGetDpiForSystem.Call(); dpi >= 96 {
			return uint32(dpi)
		}
	}
	hdc, _, _ := procGetDC.Call(0)
	if hdc != 0 {
		dpi, _, _ := procGetDeviceCaps.Call(hdc, logPixelsX)
		_, _, _ = procReleaseDC.Call(0, hdc)
		if dpi >= 96 {
			return uint32(dpi)
		}
	}
	return 96
}

func windowDPI(hwnd uintptr) uint32 {
	if hwnd != 0 && procGetDpiForWindow.Find() == nil {
		if dpi, _, _ := procGetDpiForWindow.Call(hwnd); dpi >= 96 {
			return uint32(dpi)
		}
	}
	return systemDPI()
}

func scaleDPI(logical int, dpi uint32) int {
	if dpi < 96 {
		dpi = 96
	}
	return (logical*int(dpi) + 48) / 96
}

func getSubclassProcPtr() uintptr {
	subclassProcOnce.Do(func() {
		subclassProcPtr = syscall.NewCallback(subclassWndProc)
	})
	return subclassProcPtr
}

func subclassWndProc(hwnd, msg, wp, lp uintptr) uintptr {
	subclassMu.RLock()
	st := subclassMap[hwnd]
	subclassMu.RUnlock()
	if st == nil || st.origProc == 0 {
		return 0
	}

	switch msg {
	case wmEraseBkgnd:
		if st.darkBrush != 0 && wp != 0 {
			var rc winRect
			_, _, _ = procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
			_, _, _ = procFillRect.Call(wp, uintptr(unsafe.Pointer(&rc)), st.darkBrush)
			return 1
		}

	case wmDPIChanged:
		newDPI := uint32(wp & 0xFFFF)
		if newDPI >= 96 && st.wv != nil {
			st.wv.SetSize(scaleDPI(minClientWidth, newDPI), scaleDPI(minClientHeight, newDPI), webview2.HintMin)
		}
		if lp != 0 && procRtlMoveMemory.Find() == nil {
			var suggested winRect
			_, _, _ = procRtlMoveMemory.Call(
				uintptr(unsafe.Pointer(&suggested)),
				lp,
				unsafe.Sizeof(suggested),
			)
			if suggested.Right > suggested.Left && suggested.Bottom > suggested.Top {
				_, _, _ = procSetWindowPos.Call(
					hwnd,
					0,
					uintptr(suggested.Left),
					uintptr(suggested.Top),
					uintptr(suggested.Right-suggested.Left),
					uintptr(suggested.Bottom-suggested.Top),
					swpNoZOrder|swpNoActivate,
				)
			}
		}
		_, _, _ = procCallWindowProcW.Call(st.origProc, hwnd, wmSize, 0, 0)
		return 0

	case wmExitSizeMove:
		ret, _, _ := procCallWindowProcW.Call(st.origProc, hwnd, msg, wp, lp)
		// Ensure WebView2 bounds snap cleanly to the final client rect after resizing.
		_, _, _ = procCallWindowProcW.Call(st.origProc, hwnd, wmSize, 0, 0)
		return ret
	}

	ret, _, _ := procCallWindowProcW.Call(st.origProc, hwnd, msg, wp, lp)
	return ret
}

// Manager controls the native WebView2 window lifecycle independently of the
// system tray so closing the window hides back to tray without exiting the app.
type Manager struct {
	debug bool

	mu       sync.Mutex
	activeWV webview2.WebView
	hwnd     uintptr
	opening  bool
	closed   bool
	onClose  func()
}

// NewManager creates a Windows WebView2 window manager.
func NewManager(debug bool) *Manager {
	enableDPIAwareness()
	return &Manager{debug: debug}
}

// SetOnClose registers a callback invoked after the native UI window closes.
func (m *Manager) SetOnClose(fn func()) {
	m.mu.Lock()
	m.onClose = fn
	m.mu.Unlock()
}

// Open shows the Easy Tailcat window (bringing an existing window to the
// foreground if already open, or launching a fresh Edge WebView2 window).
func (m *Manager) Open(targetURL string) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	if m.activeWV != nil && m.hwnd != 0 {
		hwnd := m.hwnd
		m.mu.Unlock()
		_, _, _ = procShowWindow.Call(hwnd, swRestore)
		_, _, _ = procSetForeground.Call(hwnd)
		return
	}
	if m.opening {
		m.mu.Unlock()
		return
	}
	m.opening = true
	m.mu.Unlock()

	go m.runWindow(targetURL)
}

func destroyWindowIcons(smallIcon, bigIcon uintptr) {
	if smallIcon != 0 {
		_, _, _ = procDestroyIcon.Call(smallIcon)
	}
	if bigIcon != 0 && bigIcon != smallIcon {
		_, _, _ = procDestroyIcon.Call(bigIcon)
	}
}

func (m *Manager) runWindow(targetURL string) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	enableDPIAwareness()

	hr, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded)
	if hr == 0 || hr == 1 {
		defer func() { _, _, _ = procCoUninitialize.Call() }()
	}

	initDPI := systemDPI()
	dataPath := webviewDataDir()
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     m.debug,
		AutoFocus: true,
		DataPath:  dataPath,
		WindowOptions: webview2.WindowOptions{
			Title:  "Easy Tailcat",
			Width:  uint(scaleDPI(defaultClientWidth, initDPI)),
			Height: uint(scaleDPI(defaultClientHeight, initDPI)),
			Center: true,
		},
	})
	if w == nil {
		m.mu.Lock()
		m.opening = false
		closed := m.closed
		m.mu.Unlock()
		if !closed {
			log.Printf("easy-tailcat: WebView2 runtime unavailable, opening in default browser")
			_ = openInBrowser(targetURL)
		}
		return
	}

	hwnd := uintptr(w.Window())
	dpi := windowDPI(hwnd)

	applyDarkTitleBar(hwnd)
	smallIcon, bigIcon := applyWindowIcon(hwnd, dpi)
	darkBrush := getDarkBgBrush()
	if darkBrush != 0 && procSetClassLongPtrW.Find() == nil {
		_, _, _ = procSetClassLongPtrW.Call(hwnd, gclpHbrBackground, darkBrush)
	}
	origProc := installWindowSubclass(hwnd, w, darkBrush)

	m.mu.Lock()
	if m.closed {
		m.opening = false
		m.mu.Unlock()
		if hwnd != 0 {
			_, _, _ = procPostMessageW.Call(hwnd, wmClose, 0, 0)
			w.Run()
		}
		removeWindowSubclass(hwnd, origProc)
		w.Destroy()
		destroyWindowIcons(smallIcon, bigIcon)
		return
	}
	m.activeWV = w
	m.hwnd = hwnd
	m.opening = false
	m.mu.Unlock()

	// Scale window size to physical monitor pixels and keep within work area.
	physW, physH := clampClientSizeToMonitor(hwnd, scaleDPI(defaultClientWidth, dpi), scaleDPI(defaultClientHeight, dpi), dpi)
	w.SetSize(physW, physH, webview2.HintNone)
	w.SetSize(scaleDPI(minClientWidth, dpi), scaleDPI(minClientHeight, dpi), webview2.HintMin)
	centerWindowOnMonitor(hwnd)

	w.Navigate(targetURL)
	w.Run()

	m.mu.Lock()
	if m.activeWV == w {
		m.activeWV = nil
		m.hwnd = 0
	}
	onClose := m.onClose
	m.mu.Unlock()

	removeWindowSubclass(hwnd, origProc)
	w.Destroy()
	destroyWindowIcons(smallIcon, bigIcon)

	if onClose != nil {
		onClose()
	}
}

func installWindowSubclass(hwnd uintptr, w webview2.WebView, darkBrush uintptr) uintptr {
	if hwnd == 0 || procSetWindowLongPtrW.Find() != nil {
		return 0
	}
	cb := getSubclassProcPtr()
	origProc, _, _ := procSetWindowLongPtrW.Call(hwnd, gwlpWndProc, cb)
	if origProc == 0 {
		return 0
	}
	subclassMu.Lock()
	subclassMap[hwnd] = &subclassState{
		origProc:  origProc,
		darkBrush: darkBrush,
		wv:        w,
	}
	subclassMu.Unlock()
	return origProc
}

func removeWindowSubclass(hwnd, origProc uintptr) {
	if hwnd == 0 {
		return
	}
	if origProc != 0 && procSetWindowLongPtrW.Find() == nil {
		_, _, _ = procSetWindowLongPtrW.Call(hwnd, gwlpWndProc, origProc)
	}
	subclassMu.Lock()
	delete(subclassMap, hwnd)
	subclassMu.Unlock()
}

func applyDarkTitleBar(hwnd uintptr) {
	if hwnd == 0 || procDwmSetWindowAttribute.Find() != nil {
		return
	}
	val := int32(1)
	r, _, _ := procDwmSetWindowAttribute.Call(
		hwnd,
		dwmwaUseImmersiveDarkMode,
		uintptr(unsafe.Pointer(&val)),
		unsafe.Sizeof(val),
	)
	if r != 0 {
		_, _, _ = procDwmSetWindowAttribute.Call(
			hwnd,
			dwmwaUseImmersiveDarkMode19,
			uintptr(unsafe.Pointer(&val)),
			unsafe.Sizeof(val),
		)
	}
}

func getMonitorWorkArea(hwnd uintptr) (winRect, bool) {
	hMon, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultToNearest)
	if hMon == 0 {
		return winRect{}, false
	}
	var mi monitorInfo
	mi.Size = uint32(unsafe.Sizeof(mi))
	r, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi)))
	if r == 0 {
		return winRect{}, false
	}
	return mi.Work, true
}

func clampClientSizeToMonitor(hwnd uintptr, w, h int, dpi uint32) (int, int) {
	work, ok := getMonitorWorkArea(hwnd)
	if !ok {
		return w, h
	}
	marginX := scaleDPI(48, dpi)
	marginY := scaleDPI(72, dpi)
	maxW := int(work.Right-work.Left) - marginX
	maxH := int(work.Bottom-work.Top) - marginY
	if maxW > 320 && w > maxW {
		w = maxW
	}
	if maxH > 400 && h > maxH {
		h = maxH
	}
	return w, h
}

func centerWindowOnMonitor(hwnd uintptr) {
	work, ok := getMonitorWorkArea(hwnd)
	if !ok {
		return
	}
	var wr winRect
	r, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr)))
	if r == 0 {
		return
	}
	winW := wr.Right - wr.Left
	winH := wr.Bottom - wr.Top
	workW := work.Right - work.Left
	workH := work.Bottom - work.Top

	x := work.Left + (workW-winW)/2
	y := work.Top + (workH-winH)/2
	if x < work.Left {
		x = work.Left
	}
	if y < work.Top {
		y = work.Top
	}
	_, _, _ = procSetWindowPos.Call(
		hwnd,
		0,
		uintptr(x),
		uintptr(y),
		0,
		0,
		swpNoSize|swpNoZOrder|swpNoActivate,
	)
}

// Close terminates any open WebView2 window during application shutdown.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	w := m.activeWV
	hwnd := m.hwnd
	m.activeWV = nil
	m.hwnd = 0
	m.mu.Unlock()
	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(hwnd, wmClose, 0, 0)
	} else if w != nil {
		w.Dispatch(func() {
			w.Destroy()
		})
	}
}

func webviewDataDir() string {
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		base = os.TempDir()
	}
	dir := filepath.Join(base, "tailcat-easy", "webview2")
	_ = os.MkdirAll(dir, 0o700)
	return dir
}

func metricForDPI(index int, dpi uint32, fallbackLogical int) int {
	if procGetSystemMetricsForDpi.Find() == nil {
		if v, _, _ := procGetSystemMetricsForDpi.Call(uintptr(index), uintptr(dpi)); v > 0 {
			return int(v)
		}
	}
	if v, _, _ := procGetSystemMetrics.Call(uintptr(index)); v > 0 {
		return int(v)
	}
	return scaleDPI(fallbackLogical, dpi)
}

func applyWindowIcon(hwnd uintptr, dpi uint32) (smallIcon, bigIcon uintptr) {
	if hwnd == 0 {
		return 0, 0
	}
	icoPath := filepath.Join(os.TempDir(), "easy-tailcat-app.ico")
	if err := os.WriteFile(icoPath, icon.ICO(), 0o600); err != nil {
		return 0, 0
	}
	pathPtr, err := windows.UTF16PtrFromString(icoPath)
	if err != nil {
		return 0, 0
	}

	const (
		smCxIcon   = 11
		smCyIcon   = 12
		smCxSmIcon = 49
		smCySmIcon = 50
	)
	smW := metricForDPI(smCxSmIcon, dpi, 16)
	smH := metricForDPI(smCySmIcon, dpi, 16)
	bgW := metricForDPI(smCxIcon, dpi, 32)
	bgH := metricForDPI(smCyIcon, dpi, 32)

	smallIcon, _, _ = procLoadImageW.Call(0, uintptr(unsafe.Pointer(pathPtr)), imageIcon, uintptr(smW), uintptr(smH), lrLoadFromFile)
	bigIcon, _, _ = procLoadImageW.Call(0, uintptr(unsafe.Pointer(pathPtr)), imageIcon, uintptr(bgW), uintptr(bgH), lrLoadFromFile)

	if smallIcon != 0 {
		_, _, _ = procSendMessageW.Call(hwnd, wmSetIcon, iconSmall, smallIcon)
	}
	if bigIcon != 0 {
		_, _, _ = procSendMessageW.Call(hwnd, wmSetIcon, iconBig, bigIcon)
	}
	return smallIcon, bigIcon
}

func openInBrowser(targetURL string) error {
	rundll := "rundll32.exe"
	if root := os.Getenv("SystemRoot"); root != "" {
		candidate := filepath.Join(root, "System32", "rundll32.exe")
		if _, err := os.Stat(candidate); err == nil {
			rundll = candidate
		}
	}
	cmd := exec.Command(rundll, "url.dll,FileProtocolHandler", targetURL)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		_ = cmd.Wait()
	}()
	return nil
}
