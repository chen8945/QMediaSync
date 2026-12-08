//go:build windows

package platform

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modUser32   = windows.NewLazySystemDLL("user32.dll")
	modShell32  = windows.NewLazySystemDLL("shell32.dll")
	modKernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procMessageBoxW              = modUser32.NewProc("MessageBoxW")
	procRegisterClassExW         = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW          = modUser32.NewProc("CreateWindowExW")
	procDefWindowProcW           = modUser32.NewProc("DefWindowProcW")
	procDestroyWindow            = modUser32.NewProc("DestroyWindow")
	procPostQuitMessage          = modUser32.NewProc("PostQuitMessage")
	procPostMessageW             = modUser32.NewProc("PostMessageW")
	procGetMessageW              = modUser32.NewProc("GetMessageW")
	procTranslateMessage         = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW         = modUser32.NewProc("DispatchMessageW")
	procCreatePopupMenu          = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW              = modUser32.NewProc("AppendMenuW")
	procTrackPopupMenu           = modUser32.NewProc("TrackPopupMenu")
	procDestroyMenu              = modUser32.NewProc("DestroyMenu")
	procSetForegroundWindow      = modUser32.NewProc("SetForegroundWindow")
	procGetCursorPos             = modUser32.NewProc("GetCursorPos")
	procLoadImageW               = modUser32.NewProc("LoadImageW")
	procLoadIconW                = modUser32.NewProc("LoadIconW")
	procDestroyIcon              = modUser32.NewProc("DestroyIcon")
	procCreateIconFromResourceEx = modUser32.NewProc("CreateIconFromResourceEx")
	procGetSystemMetrics         = modUser32.NewProc("GetSystemMetrics")
	procRegisterWindowMessageW   = modUser32.NewProc("RegisterWindowMessageW")

	procShellNotifyIconW = modShell32.NewProc("Shell_NotifyIconW")

	procGetModuleHandleW = modKernel32.NewProc("GetModuleHandleW")
)

const (
	mbOK              = 0x00000000
	mbIconError       = 0x00000010
	mbIconInformation = 0x00000040
	mbSetForeground   = 0x00010000

	wmNull          = 0x0000
	wmDestroy       = 0x0002
	wmClose         = 0x0010
	wmContextMenu   = 0x007B
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205
	wmApp           = 0x8000
	wmTrayCallback  = wmApp + 1
	wmTrayQuit      = wmApp + 2

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	mfString    = 0x00000000
	mfGrayed    = 0x00000001
	mfSeparator = 0x00000800

	tpmLeftAlign   = 0x0000
	tpmRightButton = 0x0002
	tpmBottomAlign = 0x0020
	tpmNoNotify    = 0x0080
	tpmReturnCmd   = 0x0100

	imageIcon      = 1
	lrDefaultColor = 0x00000000
	lrLoadFromFile = 0x00000010
	lrDefaultSize  = 0x00000040
	idiApplication = 32512

	smCxSmIcon = 49
	smCySmIcon = 50

	icoResourceVersion = 0x00030000
	trayIconID         = 1
	trayClassName      = "QMediaSyncTrayWindow"
)

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     windows.Handle
	hIcon         windows.Handle
	hCursor       windows.Handle
	hbrBackground windows.Handle
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       windows.Handle
}

type point struct {
	x int32
	y int32
}

type winMsg struct {
	hwnd    windows.Handle
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

type notifyIconDataW struct {
	cbSize           uint32
	hWnd             windows.Handle
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            windows.Handle
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         windows.GUID
	hBalloonIcon     windows.Handle
}

var (
	trayClassOnce    sync.Once
	trayClassErr     error
	trayWndProcPtr   uintptr
	trayClassNameUTF *uint16
	trayWindowsMu    sync.RWMutex
	trayWindows      = make(map[windows.Handle]*TrayApp)
)

// MessageBoxInfo 显示带信息图标的 Windows 系统消息框。
func MessageBoxInfo(title, text string) error {
	return messageBox(title, text, mbIconInformation)
}

// MessageBoxError 显示带错误图标的 Windows 系统消息框。
func MessageBoxError(title, text string) error {
	return messageBox(title, text, mbIconError)
}

func messageBox(title, text string, iconFlag uintptr) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return err
	}
	textPtr, err := windows.UTF16PtrFromString(text)
	if err != nil {
		return err
	}
	ret, _, callErr := procMessageBoxW.Call(
		0,
		uintptr(unsafe.Pointer(textPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		mbOK|iconFlag|mbSetForeground,
	)
	runtime.KeepAlive(titlePtr)
	runtime.KeepAlive(textPtr)
	if ret == 0 {
		if callErr != nil && !errors.Is(callErr, windows.ERROR_SUCCESS) {
			return fmt.Errorf("显示 Windows 消息框失败：%w", callErr)
		}
		return errors.New("显示 Windows 消息框失败")
	}
	return nil
}

// TrayApp 管理纯 Go Win32 系统托盘图标、右键菜单与消息循环。
type TrayApp struct {
	cfg         TrayConfig
	entries     []trayMenuEntry
	mu          sync.Mutex
	hwnd        windows.Handle
	hIcon       windows.Handle
	ownedIcon   bool
	iconAdded   bool
	closed      bool
	loopEntered bool
	destroyed   bool
	wmTaskbar   uint32
}

// NewTray 创建系统托盘实例，尚未启动 Win32 消息循环。
func NewTray(cfg TrayConfig) *TrayApp {
	return &TrayApp{
		cfg:     cfg,
		entries: buildTrayMenuEntries(cfg.MenuItems),
	}
}

// RunTray 创建并阻塞运行系统托盘消息循环。
func RunTray(cfg TrayConfig) error {
	return NewTray(cfg).Run()
}

// Run 在当前线程上创建隐藏窗口、注册托盘图标并运行 Win32 消息循环，直到 Close 或窗口销毁。
func (t *TrayApp) Run() error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil
	}
	t.mu.Unlock()

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hInstance, err := currentModuleHandle()
	if err != nil {
		return err
	}
	if err := ensureTrayWindowClass(hInstance); err != nil {
		return err
	}

	titlePtr, err := windows.UTF16PtrFromString("QMediaSync")
	if err != nil {
		return err
	}
	rawHwnd, _, createErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(trayClassNameUTF)),
		uintptr(unsafe.Pointer(titlePtr)),
		0,
		0, 0, 0, 0,
		0, 0,
		uintptr(hInstance),
		0,
	)
	runtime.KeepAlive(titlePtr)
	if rawHwnd == 0 {
		return fmt.Errorf("创建托盘隐藏窗口失败：%w", createErr)
	}
	hwnd := windows.Handle(rawHwnd)

	taskbarMsg := registerWindowMessage("TaskbarCreated")
	hIcon, ownedIcon := loadTrayIcon(t.cfg.IconBytes, t.cfg.IconPath)
	registered := false

	defer func() {
		t.removeNotifyIcon()
		if registered {
			trayWindowsMu.Lock()
			delete(trayWindows, hwnd)
			trayWindowsMu.Unlock()
		}
		t.mu.Lock()
		alreadyDestroyed := t.destroyed
		t.loopEntered = false
		t.hIcon = 0
		t.ownedIcon = false
		t.hwnd = 0
		t.mu.Unlock()

		if !alreadyDestroyed {
			_, _, _ = procDestroyWindow.Call(uintptr(hwnd))
		}
		if ownedIcon && hIcon != 0 {
			_, _, _ = procDestroyIcon.Call(uintptr(hIcon))
		}
	}()

	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil
	}
	t.hwnd = hwnd
	t.hIcon = hIcon
	t.ownedIcon = ownedIcon
	t.wmTaskbar = taskbarMsg
	t.mu.Unlock()

	trayWindowsMu.Lock()
	trayWindows[hwnd] = t
	trayWindowsMu.Unlock()
	registered = true

	if err := t.addNotifyIcon(); err != nil {
		return err
	}

	if t.cfg.OnReady != nil {
		t.cfg.OnReady()
	}

	t.mu.Lock()
	if t.destroyed {
		t.mu.Unlock()
		return nil
	}
	t.loopEntered = true
	t.mu.Unlock()

	var m winMsg
	for {
		ret, _, msgErr := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		code := int32(ret)
		if code == 0 {
			return nil
		}
		if code == -1 {
			return fmt.Errorf("Win32 消息循环异常：%w", msgErr)
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// SetTooltip 动态更新系统托盘悬停提示文案。
func (t *TrayApp) SetTooltip(tooltip string) error {
	t.mu.Lock()
	t.cfg.Tooltip = tooltip
	hwnd := t.hwnd
	added := t.iconAdded
	t.mu.Unlock()

	if hwnd == 0 || !added {
		return nil
	}
	var nid notifyIconDataW
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = hwnd
	nid.uID = trayIconID
	nid.uFlags = nifTip
	copyUTF16Fixed(nid.szTip[:], tooltip)
	ret, _, callErr := procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
	if ret == 0 {
		return fmt.Errorf("更新托盘提示失败：%w", callErr)
	}
	return nil
}

// Close 线程安全地关闭托盘窗口、移除托盘图标并结束 Run 消息循环，可重复调用。
func (t *TrayApp) Close() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	hwnd := t.hwnd
	t.mu.Unlock()

	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmTrayQuit, 0, 0)
	}
}

func (t *TrayApp) addNotifyIcon() error {
	t.mu.Lock()
	hwnd := t.hwnd
	hIcon := t.hIcon
	tooltip := t.cfg.Tooltip
	t.mu.Unlock()

	if hwnd == 0 {
		return errors.New("托盘窗口尚未初始化")
	}

	var nid notifyIconDataW
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = hwnd
	nid.uID = trayIconID
	nid.uFlags = nifMessage | nifTip
	nid.uCallbackMessage = wmTrayCallback
	if hIcon != 0 {
		nid.uFlags |= nifIcon
		nid.hIcon = hIcon
	}
	copyUTF16Fixed(nid.szTip[:], tooltip)

	ret, _, callErr := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
	if ret == 0 {
		return fmt.Errorf("注册系统托盘图标失败：%w", callErr)
	}

	t.mu.Lock()
	t.iconAdded = true
	t.mu.Unlock()
	return nil
}

func (t *TrayApp) removeNotifyIcon() {
	t.mu.Lock()
	hwnd := t.hwnd
	added := t.iconAdded
	t.iconAdded = false
	t.mu.Unlock()

	if hwnd == 0 || !added {
		return
	}
	var nid notifyIconDataW
	nid.cbSize = uint32(unsafe.Sizeof(nid))
	nid.hWnd = hwnd
	nid.uID = trayIconID
	_, _, _ = procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
}

func (t *TrayApp) handleMessage(hwnd windows.Handle, msg uint32, wParam, lParam uintptr) uintptr {
	if t.wmTaskbar != 0 && msg == t.wmTaskbar {
		_ = t.addNotifyIcon()
		return 0
	}

	switch msg {
	case wmTrayCallback:
		event := uint32(lParam & 0xFFFF)
		switch event {
		case wmRButtonUp, wmContextMenu:
			t.showContextMenu(hwnd)
			return 0
		case wmLButtonDblClk:
			if t.cfg.OnDoubleClick != nil {
				go t.cfg.OnDoubleClick()
			}
			return 0
		}
	case wmTrayQuit, wmClose:
		_, _, _ = procDestroyWindow.Call(uintptr(hwnd))
		return 0
	case wmDestroy:
		t.removeNotifyIcon()
		t.mu.Lock()
		t.destroyed = true
		shouldPostQuit := t.loopEntered
		t.mu.Unlock()
		if shouldPostQuit {
			_, _, _ = procPostQuitMessage.Call(0)
		}
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return ret
}

func (t *TrayApp) showContextMenu(hwnd windows.Handle) {
	if len(t.entries) == 0 {
		return
	}
	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer func() {
		_, _, _ = procDestroyMenu.Call(hMenu)
	}()

	for _, entry := range t.entries {
		if entry.item.Separator {
			_, _, _ = procAppendMenuW.Call(hMenu, mfSeparator, 0, 0)
			continue
		}
		flags := uintptr(mfString)
		if entry.item.Disabled {
			flags |= mfGrayed
		}
		labelPtr, err := windows.UTF16PtrFromString(entry.item.Label)
		if err != nil {
			continue
		}
		_, _, _ = procAppendMenuW.Call(hMenu, flags, uintptr(entry.id), uintptr(unsafe.Pointer(labelPtr)))
		runtime.KeepAlive(labelPtr)
	}

	var pt point
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWindow.Call(uintptr(hwnd))
	cmd, _, _ := procTrackPopupMenu.Call(
		hMenu,
		tpmLeftAlign|tpmBottomAlign|tpmRightButton|tpmReturnCmd|tpmNoNotify,
		uintptr(pt.x),
		uintptr(pt.y),
		0,
		uintptr(hwnd),
		0,
	)
	// MSDN 要求 TrackPopupMenu 后投递 WM_NULL 以保证再次点击外部时菜单正确关闭。
	_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmNull, 0, 0)

	if cmd == 0 {
		return
	}
	selectedID := uint32(cmd)
	for _, entry := range t.entries {
		if !entry.item.Separator && entry.id == selectedID && !entry.item.Disabled && entry.item.OnClick != nil {
			// 在独立协程执行回调，防止退出流程等待停机并回发 Close 时阻塞 Win32 消息循环。
			go entry.item.OnClick()
			return
		}
	}
}

func dispatchTrayWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	trayWindowsMu.RLock()
	app := trayWindows[windows.Handle(hwnd)]
	trayWindowsMu.RUnlock()
	if app != nil {
		return app.handleMessage(windows.Handle(hwnd), uint32(msg), wParam, lParam)
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return ret
}

func ensureTrayWindowClass(hInstance windows.Handle) error {
	trayClassOnce.Do(func() {
		classNamePtr, err := windows.UTF16PtrFromString(trayClassName)
		if err != nil {
			trayClassErr = err
			return
		}
		trayClassNameUTF = classNamePtr
		trayWndProcPtr = syscall.NewCallback(dispatchTrayWndProc)

		var wc wndClassExW
		wc.cbSize = uint32(unsafe.Sizeof(wc))
		wc.lpfnWndProc = trayWndProcPtr
		wc.hInstance = hInstance
		wc.lpszClassName = trayClassNameUTF

		atom, _, callErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		if atom == 0 && !errors.Is(callErr, windows.ERROR_CLASS_ALREADY_EXISTS) {
			trayClassErr = fmt.Errorf("注册托盘窗口类失败：%w", callErr)
		}
	})
	return trayClassErr
}

func currentModuleHandle() (windows.Handle, error) {
	ret, _, callErr := procGetModuleHandleW.Call(0)
	if ret == 0 {
		return 0, fmt.Errorf("获取当前模块句柄失败：%w", callErr)
	}
	return windows.Handle(ret), nil
}

func registerWindowMessage(name string) uint32 {
	ptr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0
	}
	ret, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(ptr)))
	runtime.KeepAlive(ptr)
	return uint32(ret)
}

func loadTrayIcon(iconBytes []byte, iconPath string) (windows.Handle, bool) {
	cx := systemMetricOrDefault(smCxSmIcon, 16)
	cy := systemMetricOrDefault(smCySmIcon, 16)

	if len(iconBytes) > 0 {
		if hIcon, err := createIconFromICOBytes(iconBytes, cx, cy); err == nil && hIcon != 0 {
			return hIcon, true
		}
	}
	if iconPath != "" {
		if data, err := os.ReadFile(iconPath); err == nil && len(data) > 0 {
			if hIcon, err := createIconFromICOBytes(data, cx, cy); err == nil && hIcon != 0 {
				return hIcon, true
			}
		}
		if hIcon := loadIconFromFile(iconPath, cx, cy); hIcon != 0 {
			return hIcon, true
		}
	}
	// 缺少或无法解析自定义图标时回退到系统默认应用图标（系统共享句柄不可 DestroyIcon）。
	hDefault, _, _ := procLoadIconW.Call(0, idiApplication)
	return windows.Handle(hDefault), false
}

func createIconFromICOBytes(data []byte, cx, cy int) (windows.Handle, error) {
	images, err := ParseICO(data)
	if err != nil {
		return 0, err
	}
	selected, err := SelectICOImage(images, cx)
	if err != nil {
		return 0, err
	}
	if len(selected.Data) == 0 {
		return 0, errors.New("ICO 图像数据为空")
	}
	ret, _, callErr := procCreateIconFromResourceEx.Call(
		uintptr(unsafe.Pointer(&selected.Data[0])),
		uintptr(len(selected.Data)),
		1,
		icoResourceVersion,
		uintptr(cx),
		uintptr(cy),
		lrDefaultColor,
	)
	runtime.KeepAlive(selected.Data)
	if ret == 0 {
		return 0, fmt.Errorf("从 ICO 资源创建图标失败：%w", callErr)
	}
	return windows.Handle(ret), nil
}

func loadIconFromFile(path string, cx, cy int) windows.Handle {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0
	}
	ret, _, _ := procLoadImageW.Call(
		0,
		uintptr(unsafe.Pointer(ptr)),
		imageIcon,
		uintptr(cx),
		uintptr(cy),
		lrLoadFromFile|lrDefaultSize,
	)
	runtime.KeepAlive(ptr)
	return windows.Handle(ret)
}

func systemMetricOrDefault(index int, fallback int) int {
	ret, _, _ := procGetSystemMetrics.Call(uintptr(index))
	if int(ret) > 0 {
		return int(ret)
	}
	return fallback
}
