//go:build windows

// Package tray manages the Windows system tray icon, status indicators, and
// context menu for Easy Tailcat.
package tray

import (
	"sync"
	"syscall"
	"time"
	"unsafe"

	"fyne.io/systray"
	"github.com/tailcat-easy/tailcat-easy/desktop/icon"
	"golang.org/x/sys/windows/registry"
)

var (
	kernel32DLL              = syscall.NewLazyDLL("kernel32.dll")
	procGetUserDefaultLocale = kernel32DLL.NewProc("GetUserDefaultLocaleName")
)

func detectWindowsLocale() string {
	buf := make([]uint16, 85) // LOCALE_NAME_MAX_LENGTH
	r, _, _ := procGetUserDefaultLocale.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if r == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:r])
}

// isWindowsLightTaskbar reports whether Windows 10/11 is currently rendering a
// light taskbar/system tray (SystemUsesLightTheme == 1). Defaults to false
// (dark taskbar -> crisp white monochrome icon) when the key is absent.
func isWindowsLightTaskbar() bool {
	k, err := registry.OpenKey(
		registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`,
		registry.QUERY_VALUE,
	)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue("SystemUsesLightTheme")
	if err != nil {
		return false
	}
	return v == 1
}

// State captures the live status displayed inside the system tray menu.
type State struct {
	Mode                 string // "server" or "client"
	Language             string // "", "en", "zh-CN", or "zh-TW"
	ServerRunning        bool
	ExitNodeEnabled      bool
	RemoteControlEnabled bool
	ForceDERP            bool
	AutostartOn          bool
	ActiveForwards       int
	SOCKSRunning         bool
	ConnectedPeers       int
}

// Callbacks connects system tray clicks to the Easy Tailcat desktop controller.
type Callbacks struct {
	OnReady              func()
	OnOpenWindow         func()
	OnToggleExitNode     func()
	OnRemoteControlClick func()
	OnToggleForceDERP    func()
	OnToggleAutostart    func()
	OnQuitRequest        func() bool
	OnQuit               func()
	GetState             func() State
}

// Controller manages the live Windows system tray menu items.
type Controller struct {
	cb Callbacks

	mu              sync.Mutex
	ready           bool
	osLocale        string
	trayIconApplied bool
	trayLightTheme  bool
	stopOnce        sync.Once
	stopCh          chan struct{}
	mOpen           *systray.MenuItem
	mStatus         *systray.MenuItem
	mExitNode       *systray.MenuItem
	mRemoteControl  *systray.MenuItem
	mForceDERP      *systray.MenuItem
	mAutostart      *systray.MenuItem
	mClientSummary  *systray.MenuItem
	mQuit           *systray.MenuItem
}

// New creates a Windows system tray Controller.
func New(cb Callbacks) *Controller {
	return &Controller{
		cb:       cb,
		osLocale: detectWindowsLocale(),
		stopCh:   make(chan struct{}),
	}
}

// Run starts the Windows system tray loop on the calling goroutine and blocks
// until Quit is invoked.
func (c *Controller) Run() {
	systray.Run(c.onReady, c.onExit)
}

// Quit stops the system tray loop cleanly.
func (c *Controller) Quit() {
	systray.Quit()
}

func (c *Controller) syncTrayIcon() {
	light := isWindowsLightTaskbar()
	c.mu.Lock()
	if c.trayIconApplied && c.trayLightTheme == light {
		c.mu.Unlock()
		return
	}
	c.trayIconApplied = true
	c.trayLightTheme = light
	c.mu.Unlock()

	if light {
		systray.SetIcon(icon.TrayLightThemeICO())
	} else {
		systray.SetIcon(icon.TrayDarkThemeICO())
	}
}

// Sync updates menu labels, checkboxes, and tooltip to reflect the latest state.
func (c *Controller) Sync(st State) {
	c.mu.Lock()
	ready := c.ready
	osLocale := c.osLocale
	mOpen := c.mOpen
	mStatus := c.mStatus
	mExitNode := c.mExitNode
	mRemoteControl := c.mRemoteControl
	mForceDERP := c.mForceDERP
	mAutostart := c.mAutostart
	mClientSummary := c.mClientSummary
	mQuit := c.mQuit
	c.mu.Unlock()

	if !ready {
		return
	}
	c.syncTrayIcon()

	s := stringsForLanguage(resolveTrayLanguage(st.Language, osLocale))

	mOpen.SetTitle(s.Open)
	mOpen.SetTooltip(s.OpenTip)
	mStatus.SetTooltip(s.StatusTip)
	mExitNode.SetTitle(s.ExitNode)
	mExitNode.SetTooltip(s.ExitNodeTip)
	mRemoteControl.SetTooltip(s.RemoteControlTip)
	mClientSummary.SetTooltip(s.ClientSummaryTip)
	mForceDERP.SetTitle(s.ForceDERP)
	mForceDERP.SetTooltip(s.ForceDERPTip)
	mAutostart.SetTitle(s.Autostart)
	mAutostart.SetTooltip(s.AutostartTip)
	mQuit.SetTitle(s.Quit)
	mQuit.SetTooltip(s.QuitTip)

	if st.Mode == "client" {
		mExitNode.Hide()
		mRemoteControl.Hide()
		mClientSummary.Show()
		mStatus.SetTitle(s.ModeClient)
		if st.SOCKSRunning || st.ActiveForwards > 0 {
			systray.SetTooltip(s.ClientTipActive)
			mClientSummary.SetTitle(s.ClientSummaryActive)
		} else {
			systray.SetTooltip(s.ClientTipIdle)
			mClientSummary.SetTitle(s.ClientSummaryIdle)
		}
	} else {
		mExitNode.Show()
		mRemoteControl.Show()
		mClientSummary.Hide()
		if st.ServerRunning {
			if st.RemoteControlEnabled {
				systray.SetTooltip(s.ServerTipRunningRC)
			} else {
				systray.SetTooltip(s.ServerTipRunning)
			}
			mStatus.SetTitle(s.ModeServerRunning)
		} else {
			systray.SetTooltip(s.ServerTipStopped)
			mStatus.SetTitle(s.ModeServerStopped)
		}
	}

	if st.ExitNodeEnabled {
		mExitNode.Check()
	} else {
		mExitNode.Uncheck()
	}

	if st.RemoteControlEnabled {
		mRemoteControl.SetTitle(s.RemoteControlOn)
		mRemoteControl.Check()
	} else {
		mRemoteControl.SetTitle(s.RemoteControlOff)
		mRemoteControl.Uncheck()
	}

	if st.ForceDERP {
		mForceDERP.Check()
	} else {
		mForceDERP.Uncheck()
	}

	if st.AutostartOn {
		mAutostart.Check()
	} else {
		mAutostart.Uncheck()
	}
}

func (c *Controller) onReady() {
	c.syncTrayIcon()
	systray.SetTitle("Easy Tailcat")
	systray.SetTooltip("Easy Tailcat")

	systray.SetOnTapped(func() {
		if c.cb.OnOpenWindow != nil {
			c.cb.OnOpenWindow()
		}
	})

	initLang := ""
	if c.cb.GetState != nil {
		initLang = c.cb.GetState().Language
	}
	s := stringsForLanguage(resolveTrayLanguage(initLang, c.osLocale))

	mOpen := systray.AddMenuItem(s.Open, s.OpenTip)
	systray.AddSeparator()

	mStatus := systray.AddMenuItem(s.Initializing, s.StatusTip)
	mStatus.Disable()
	mExitNode := systray.AddMenuItemCheckbox(s.ExitNode, s.ExitNodeTip, false)
	mRemoteControl := systray.AddMenuItemCheckbox(s.RemoteControlOff, s.RemoteControlTip, false)

	mClientSummary := systray.AddMenuItem(s.ClientSummaryIdle, s.ClientSummaryTip)
	mClientSummary.Disable()

	mForceDERP := systray.AddMenuItemCheckbox(s.ForceDERP, s.ForceDERPTip, false)

	systray.AddSeparator()
	mAutostart := systray.AddMenuItemCheckbox(s.Autostart, s.AutostartTip, false)
	systray.AddSeparator()
	mQuit := systray.AddMenuItem(s.Quit, s.QuitTip)

	c.mu.Lock()
	c.mOpen = mOpen
	c.mStatus = mStatus
	c.mExitNode = mExitNode
	c.mRemoteControl = mRemoteControl
	c.mForceDERP = mForceDERP
	c.mAutostart = mAutostart
	c.mClientSummary = mClientSummary
	c.mQuit = mQuit
	c.ready = true
	c.mu.Unlock()

	if c.cb.GetState != nil {
		c.Sync(c.cb.GetState())
	}
	if c.cb.OnReady != nil {
		go c.cb.OnReady()
	}

	go func() {
		themeTicker := time.NewTicker(10 * time.Second)
		defer themeTicker.Stop()
		for {
			select {
			case <-c.stopCh:
				return
			case <-themeTicker.C:
				c.syncTrayIcon()
			case <-mOpen.ClickedCh:
				if c.cb.OnOpenWindow != nil {
					go c.cb.OnOpenWindow()
				}
			case <-mExitNode.ClickedCh:
				if c.cb.OnToggleExitNode != nil {
					go c.cb.OnToggleExitNode()
				}
			case <-mRemoteControl.ClickedCh:
				if c.cb.OnRemoteControlClick != nil {
					go c.cb.OnRemoteControlClick()
				}
			case <-mForceDERP.ClickedCh:
				if c.cb.OnToggleForceDERP != nil {
					go c.cb.OnToggleForceDERP()
				}
			case <-mAutostart.ClickedCh:
				if c.cb.OnToggleAutostart != nil {
					go c.cb.OnToggleAutostart()
				}
			case <-mQuit.ClickedCh:
				if c.cb.OnQuitRequest != nil && !c.cb.OnQuitRequest() {
					continue
				}
				systray.Quit()
				return
			}
		}
	}()
}

func (c *Controller) onExit() {
	c.stopOnce.Do(func() {
		close(c.stopCh)
	})
	if c.cb.OnQuit != nil {
		c.cb.OnQuit()
	}
}
