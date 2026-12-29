package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"runtime"

	corever "github.com/tailcat-easy/tailcat-easy/core/version"
	"github.com/tailcat-easy/tailcat-easy/desktop/app"
	"github.com/tailcat-easy/tailcat-easy/desktop/tray"
	"github.com/tailcat-easy/tailcat-easy/desktop/window"
)

var version = "dev"

func main() {
	corever.Set(version)
	var (
		showVersion    = flag.Bool("version", false, "print Easy Tailcat GUI version and exit")
		minimized      = flag.Bool("minimized", false, "start minimized in the system tray without opening the window")
		configDir      = flag.String("config-dir", "", "config directory override (default: $TAILCAT_EASY_DIR or user config dir)")
		listenAddr     = flag.String("listen", "127.0.0.1:0", "local loopback address for the embedded GUI HTTP API")
		rendezvousURL  = flag.String("rendezvous", "", "Magic Wormhole mailbox server URL override")
		derpMapURL     = flag.String("derp-map", "", "Tailcat DERP map URL override")
		debug          = flag.Bool("debug", false, "enable WebView2 developer tools")
		noOpen         = flag.Bool("no-open", false, "do not open a window or browser on startup (print URL instead)")
		androidMode    = flag.Bool("android", false, "run in Android WebView/ForegroundService mode")
		tunControlSock = flag.String("tun-sock", "", "Unix domain socket path for receiving Android VpnService TUN FDs")
	)
	flag.Parse()

	if *showVersion {
		fmt.Printf("Easy Tailcat GUI %s\n", corever.Current())
		return
	}

	if *androidMode {
		_ = os.Setenv("EASY_TAILCAT_ANDROID", "1")
		app.InstallAndroidDefaultResolver()
	}

	// Single-instance check: hold an OS lock for this config directory so
	// concurrent launches cannot start duplicate tray/server instances. If an
	// instance is already running, focus its window and exit.
	var instLock *app.InstanceLock
	if !*androidMode {
		var focused bool
		var lockErr error
		instLock, focused, lockErr = app.AcquireOrFocusInstance(*configDir, *minimized)
		if focused {
			return
		}
		if lockErr != nil {
			log.Printf("easy-tailcat-gui: instance lock warning: %v", lockErr)
		}
		defer instLock.Release()
	}

	ctrl, err := app.NewController(app.Options{
		ConfigDir:      *configDir,
		RendezvousURL:  *rendezvousURL,
		DERPMapURL:     *derpMapURL,
		TunControlSock: *tunControlSock,
		AndroidMode:    *androidMode,
	})
	if err != nil {
		instLock.Release()
		log.Fatalf("easy-tailcat-gui: init controller: %v", err)
	}

	httpSrv, err := app.StartHTTP(ctrl, *listenAddr)
	if err != nil {
		_ = ctrl.Close()
		instLock.Release()
		log.Fatalf("easy-tailcat-gui: start local UI server: %v", err)
	}

	winMgr := window.NewManager(*debug)
	winMgr.SetOnClose(httpSrv.LockAll)
	openWindow := func() {
		winMgr.Open(httpSrv.EntryURL())
	}

	isTrayLocked := func() bool {
		return ctrl.HasAppLock() && !httpSrv.HasUnlockedSession()
	}

	trayCtrl := tray.New(tray.Callbacks{
		GetState: func() tray.State {
			return ctrl.TrayState()
		},
		OnOpenWindow: openWindow,
		OnToggleExitNode: func() {
			if isTrayLocked() {
				openWindow()
				return
			}
			_ = ctrl.ToggleExitNode()
		},
		OnRemoteControlClick: func() {
			if isTrayLocked() {
				openWindow()
				return
			}
			if ctrl.TrayState().RemoteControlEnabled {
				_ = ctrl.SetRemoteControl(false)
			} else {
				openWindow()
			}
		},
		OnToggleForceDERP: func() {
			if isTrayLocked() {
				openWindow()
				return
			}
			_ = ctrl.ToggleForceDERP()
		},
		OnToggleAutostart: func() {
			if isTrayLocked() {
				openWindow()
				return
			}
			_ = ctrl.ToggleAutostart()
		},
		OnQuitRequest: func() bool {
			if isTrayLocked() {
				openWindow()
				return false
			}
			return true
		},
		OnReady: func() {
			ctrl.ApplyStartupPolicies()
			if *androidMode {
				fmt.Printf("EASY_TAILCAT_READY_URL=%s\n", httpSrv.BaseURL())
				fmt.Printf("EASY_TAILCAT_TOKEN=%s\n", ctrl.Token())
				return
			}
			if runtime.GOOS != "windows" {
				if *noOpen {
					fmt.Fprintf(os.Stderr, "Easy Tailcat GUI running at: %s\n", httpSrv.EntryURL())
				} else {
					fmt.Fprintf(os.Stderr, "Easy Tailcat GUI running at: %s\n", httpSrv.BaseURL())
				}
			}
			if !*minimized && !*noOpen {
				openWindow()
			}
		},
		OnQuit: func() {
			winMgr.Close()
			_ = httpSrv.Close()
			_ = ctrl.Close()
		},
	})

	ctrl.SetCallbacks(
		func(st tray.State) { trayCtrl.Sync(st) },
		openWindow,
		func() { trayCtrl.Quit() },
	)

	trayCtrl.Run()
}
