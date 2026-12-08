//go:build windows

package platform

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"runtime"
	"slices"
	"testing"
	"unsafe"
)

func TestWindowsStructLayouts(t *testing.T) {
	if runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64" {
		if got := unsafe.Sizeof(wndClassExW{}); got != 80 {
			t.Fatalf("WNDCLASSEXW 64 位大小=%d，期望 80", got)
		}
		if got := unsafe.Sizeof(winMsg{}); got != 48 {
			t.Fatalf("MSG 64 位大小=%d，期望 48", got)
		}
		if got := unsafe.Sizeof(notifyIconDataW{}); got != 976 {
			t.Fatalf("NOTIFYICONDATAW 64 位大小=%d，期望 976", got)
		}
	}
}

func TestCreateIconFromICOBytes(t *testing.T) {
	t.Run("PNG 编码的 ICO 字节流可成功创建并销毁 HICON", func(t *testing.T) {
		img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
		for y := range 16 {
			for x := range 16 {
				img.SetNRGBA(x, y, color.NRGBA{R: 0x33, G: 0x88, B: 0xEE, A: 0xFF})
			}
		}
		var pngBuf bytes.Buffer
		if err := png.Encode(&pngBuf, img); err != nil {
			t.Fatalf("编码测试 PNG 失败：%v", err)
		}
		ico := buildTestICO([]struct {
			width    uint8
			height   uint8
			bitCount uint16
			payload  []byte
		}{
			{width: 16, height: 16, bitCount: 32, payload: pngBuf.Bytes()},
		})

		hIcon, err := createIconFromICOBytes(ico, 16, 16)
		if err != nil || hIcon == 0 {
			t.Fatalf("createIconFromICOBytes 失败：hIcon=%v err=%v", hIcon, err)
		}
		_, _, _ = procDestroyIcon.Call(uintptr(hIcon))
	})

	t.Run("DIB 编码的 ICO 字节流可成功创建并销毁 HICON", func(t *testing.T) {
		// 16x16 32bpp BITMAPINFOHEADER (height=32 包含 XOR + AND 掩码) + XOR BGRA + AND 掩码
		var dib bytes.Buffer
		_ = binary.Write(&dib, binary.LittleEndian, uint32(40)) // biSize
		_ = binary.Write(&dib, binary.LittleEndian, int32(16))  // biWidth
		_ = binary.Write(&dib, binary.LittleEndian, int32(32))  // biHeight = 2*16
		_ = binary.Write(&dib, binary.LittleEndian, uint16(1))  // biPlanes
		_ = binary.Write(&dib, binary.LittleEndian, uint16(32)) // biBitCount
		_ = binary.Write(&dib, binary.LittleEndian, uint32(0))  // biCompression = BI_RGB
		_ = binary.Write(&dib, binary.LittleEndian, uint32(16*16*4))
		_ = binary.Write(&dib, binary.LittleEndian, int32(0))
		_ = binary.Write(&dib, binary.LittleEndian, int32(0))
		_ = binary.Write(&dib, binary.LittleEndian, uint32(0))
		_ = binary.Write(&dib, binary.LittleEndian, uint32(0))
		// XOR 像素 (16*16*4 字节)
		for range 16 * 16 {
			dib.Write([]byte{0xEE, 0x88, 0x33, 0xFF})
		}
		// AND 掩码：每行 16 bit 对齐到 32 bit = 4 字节，共 16 行 = 64 字节
		dib.Write(make([]byte, 16*4))

		ico := buildTestICO([]struct {
			width    uint8
			height   uint8
			bitCount uint16
			payload  []byte
		}{
			{width: 16, height: 16, bitCount: 32, payload: dib.Bytes()},
		})

		hIcon, err := createIconFromICOBytes(ico, 16, 16)
		if err != nil || hIcon == 0 {
			t.Fatalf("createIconFromICOBytes(DIB) 失败：hIcon=%v err=%v", hIcon, err)
		}
		_, _, _ = procDestroyIcon.Call(uintptr(hIcon))
	})
}

func TestTrayCloseBeforeRunIsIdempotent(t *testing.T) {
	tray := NewTray(TrayConfig{
		Tooltip: "QMediaSync 测试",
		MenuItems: []TrayMenuItem{
			{Label: "打开控制面板"},
			{Label: "退出程序"},
		},
	})
	tray.Close()
	tray.Close()
	if err := tray.Run(); err != nil {
		t.Fatalf("Close 后调用 Run 应直接返回 nil，实际 %v", err)
	}
}

func TestTrayDestroyBeforeLoopDoesNotPostStrayQuit(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	const (
		wmQuit   = 0x0012
		pmRemove = 0x0001
	)
	procPeekMessageW := modUser32.NewProc("PeekMessageW")
	// 清空当前线程可能遗留的 WM_QUIT。
	var m winMsg
	for {
		ret, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, wmQuit, wmQuit, pmRemove)
		if ret == 0 {
			break
		}
	}

	tray := NewTray(TrayConfig{Tooltip: "QMediaSync 测试"})
	tray.handleMessage(0, wmDestroy, 0, 0)

	if !tray.destroyed {
		t.Fatal("wmDestroy 处理后应标记 destroyed=true")
	}
	ret, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, wmQuit, wmQuit, pmRemove)
	if ret != 0 {
		t.Fatal("尚未进入消息循环时的 wmDestroy 不应向当前线程投递残留 WM_QUIT")
	}

	// 进入消息循环后收到 wmDestroy 应投递 WM_QUIT 并可由消息循环消费。
	tray.loopEntered = true
	tray.handleMessage(0, wmDestroy, 0, 0)
	ret, _, _ = procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, wmQuit, wmQuit, pmRemove)
	if ret == 0 || m.message != wmQuit {
		t.Fatalf("进入消息循环后的 wmDestroy 应投递 WM_QUIT，实际 ret=%d msg=%#x", ret, m.message)
	}
}

func TestTrayRunCloseFromOnReadyLeavesCleanState(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	const (
		wmQuit   = 0x0012
		pmRemove = 0x0001
	)
	procPeekMessageW := modUser32.NewProc("PeekMessageW")
	var m winMsg
	for {
		ret, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, wmQuit, wmQuit, pmRemove)
		if ret == 0 {
			break
		}
	}

	var tray *TrayApp
	tray = NewTray(TrayConfig{
		Tooltip: "QMediaSync 测试",
		OnReady: func() {
			tray.Close()
		},
	})
	// 无论当前会话是否存在桌面任务栏（addNotifyIcon 成功或失败），退出后均不得泄露句柄或遗留 WM_QUIT。
	_ = tray.Run()

	tray.mu.Lock()
	hwnd, hIcon, loopEntered := tray.hwnd, tray.hIcon, tray.loopEntered
	tray.mu.Unlock()
	if hwnd != 0 || hIcon != 0 || loopEntered {
		t.Fatalf("Run 退出后未清理窗口/图标状态：hwnd=%v hIcon=%v loopEntered=%v", hwnd, hIcon, loopEntered)
	}
	trayWindowsMu.RLock()
	remaining := len(trayWindows)
	trayWindowsMu.RUnlock()
	if remaining != 0 {
		t.Fatalf("Run 退出后 trayWindows 未清理，剩余 %d 项", remaining)
	}
	ret, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, wmQuit, wmQuit, pmRemove)
	if ret != 0 {
		t.Fatal("Run 退出后不应向当前线程遗留未消费的 WM_QUIT")
	}
}

func TestListLogicalDrivesContainsSystemDrive(t *testing.T) {
	drives, err := ListLogicalDrives()
	if err != nil {
		t.Fatalf("ListLogicalDrives 失败：%v", err)
	}
	if !slices.Contains(drives, "C:\\") {
		t.Fatalf("Windows 盘符列表应包含 C:\\，实际 %v", drives)
	}
}
