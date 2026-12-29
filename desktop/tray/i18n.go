package tray

import (
	"strings"

	"github.com/tailcat-easy/tailcat-easy/core/store"
)

type trayStrings struct {
	Open                string
	OpenTip             string
	Initializing        string
	StatusTip           string
	ModeClient          string
	ClientTipActive     string
	ClientTipIdle       string
	ClientSummaryActive string
	ClientSummaryIdle   string
	ClientSummaryTip    string
	ServerTipRunning    string
	ServerTipRunningRC  string
	ServerTipStopped    string
	ModeServerRunning   string
	ModeServerStopped   string
	ExitNode            string
	ExitNodeTip         string
	RemoteControlOn     string
	RemoteControlOff    string
	RemoteControlTip    string
	ForceDERP           string
	ForceDERPTip        string
	Autostart           string
	AutostartTip        string
	Quit                string
	QuitTip             string
}

func resolveTrayLanguage(settingLang, osLocale string) string {
	if norm, ok := store.NormalizeLanguage(settingLang); ok && norm != "" {
		return norm
	}
	if norm, ok := store.NormalizeLanguage(osLocale); ok && norm != "" {
		return norm
	}
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(osLocale)), "zh") {
		return "zh-CN"
	}
	return "en"
}

func stringsForLanguage(lang string) trayStrings {
	switch lang {
	case "zh-CN":
		return trayStrings{
			Open:                "打开 Easy Tailcat",
			OpenTip:             "显示主窗口",
			Initializing:        "状态：初始化中",
			StatusTip:           "当前本机状态",
			ModeClient:          "模式：控制端（Client）",
			ClientTipActive:     "Easy Tailcat — 控制端（连接运行中）",
			ClientTipIdle:       "Easy Tailcat — 控制端（待命）",
			ClientSummaryActive: "控制端通道：运行中",
			ClientSummaryIdle:   "控制端通道：未开启",
			ClientSummaryTip:    "当前控制端转发与代理状态",
			ServerTipRunning:    "Easy Tailcat — 被控端（连接开启）",
			ServerTipRunningRC:  "Easy Tailcat — 被控端（连接开启 · ⚠ 远程控制已开放）",
			ServerTipStopped:    "Easy Tailcat — 被控端（已关闭）",
			ModeServerRunning:   "模式：被控端 · 连接开启",
			ModeServerStopped:   "模式：被控端 · 已关闭",
			ExitNode:            "提供 Exit Node 出口",
			ExitNodeTip:         "允许已授权设备通过本机上网",
			RemoteControlOn:     "⚠ 远程控制（AI/命令）：已开放（点击关闭）",
			RemoteControlOff:    "远程控制（AI/命令）：已关闭",
			RemoteControlTip:    "开启后已授权控制端/AI 可执行本机命令与读写文件",
			ForceDERP:           "不允许直连（强制走 DERP）",
			ForceDERPTip:        "禁用 P2P 直连，强制所有流量经 DERP 中继",
			Autostart:           "开机自动启动（系统托盘）",
			AutostartTip:        "登录 Windows 时自动在系统托盘后台启动",
			Quit:                "退出 Easy Tailcat",
			QuitTip:             "停止所有通道并完全退出",
		}
	case "zh-TW":
		return trayStrings{
			Open:                "開啟 Easy Tailcat",
			OpenTip:             "顯示主視窗",
			Initializing:        "狀態：初始化中",
			StatusTip:           "目前本機狀態",
			ModeClient:          "模式：控制端（Client）",
			ClientTipActive:     "Easy Tailcat — 控制端（連線運作中）",
			ClientTipIdle:       "Easy Tailcat — 控制端（待命）",
			ClientSummaryActive: "控制端通道：運作中",
			ClientSummaryIdle:   "控制端通道：未開啟",
			ClientSummaryTip:    "目前控制端轉發與代理狀態",
			ServerTipRunning:    "Easy Tailcat — 被控端（連線開啟）",
			ServerTipRunningRC:  "Easy Tailcat — 被控端（連線開啟 · ⚠ 遠端控制已開放）",
			ServerTipStopped:    "Easy Tailcat — 被控端（已關閉）",
			ModeServerRunning:   "模式：被控端 · 連線開啟",
			ModeServerStopped:   "模式：被控端 · 已關閉",
			ExitNode:            "提供 Exit Node 出口",
			ExitNodeTip:         "允許已授權裝置透過本機上網",
			RemoteControlOn:     "⚠ 遠端控制（AI/指令）：已開放（點擊關閉）",
			RemoteControlOff:    "遠端控制（AI/指令）：已關閉",
			RemoteControlTip:    "開啟後已授權控制端/AI 可執行本機指令與讀寫檔案",
			ForceDERP:           "不允許直連（強制走 DERP）",
			ForceDERPTip:        "停用 P2P 直連，強制所有流量經 DERP 中繼",
			Autostart:           "開機自動啟動（系統匣）",
			AutostartTip:        "登入 Windows 時自動於系統匣背景啟動",
			Quit:                "結束 Easy Tailcat",
			QuitTip:             "停止所有通道並完全退出",
		}
	default:
		return trayStrings{
			Open:                "Open Easy Tailcat",
			OpenTip:             "Show main window",
			Initializing:        "Status: Initializing",
			StatusTip:           "Current local status",
			ModeClient:          "Mode: Client",
			ClientTipActive:     "Easy Tailcat — Client (Active)",
			ClientTipIdle:       "Easy Tailcat — Client (Idle)",
			ClientSummaryActive: "Client tunnels: Active",
			ClientSummaryIdle:   "Client tunnels: Inactive",
			ClientSummaryTip:    "Active port forwards and proxy status",
			ServerTipRunning:    "Easy Tailcat — Server (Online)",
			ServerTipRunningRC:  "Easy Tailcat — Server (Online · ⚠ Remote Control ON)",
			ServerTipStopped:    "Easy Tailcat — Server (Off)",
			ModeServerRunning:   "Mode: Server · Online",
			ModeServerStopped:   "Mode: Server · Off",
			ExitNode:            "Run as Exit Node",
			ExitNodeTip:         "Allow authorized peers to route internet via this device",
			RemoteControlOn:     "⚠ Remote Control (AI/Shell): ON (Click to disable)",
			RemoteControlOff:    "Remote Control (AI/Shell): Off",
			RemoteControlTip:    "When enabled, authorized peers/AI can run commands and access files",
			ForceDERP:           "Relay Only (Force DERP)",
			ForceDERPTip:        "Disable direct P2P and relay all traffic via DERP",
			Autostart:           "Launch at Startup (Tray)",
			AutostartTip:        "Start minimized in system tray on Windows login",
			Quit:                "Quit Easy Tailcat",
			QuitTip:             "Stop all tunnels and exit",
		}
	}
}
