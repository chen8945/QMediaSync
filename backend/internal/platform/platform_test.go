package platform

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

func buildTestICO(entries []struct {
	width    uint8
	height   uint8
	bitCount uint16
	payload  []byte
}) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0)) // reserved
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // type = ICO
	_ = binary.Write(&buf, binary.LittleEndian, uint16(len(entries)))

	offset := uint32(icoHeaderSize + len(entries)*icoDirEntrySize)
	for _, e := range entries {
		buf.WriteByte(e.width)
		buf.WriteByte(e.height)
		buf.WriteByte(0)                                       // colorCount
		buf.WriteByte(0)                                       // reserved
		_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // planes
		_ = binary.Write(&buf, binary.LittleEndian, e.bitCount)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(e.payload)))
		_ = binary.Write(&buf, binary.LittleEndian, offset)
		offset += uint32(len(e.payload))
	}
	for _, e := range entries {
		buf.Write(e.payload)
	}
	return buf.Bytes()
}

func TestParseAndSelectICO(t *testing.T) {
	t.Run("解析多尺寸 ICO 并按目标尺寸与色深优选", func(t *testing.T) {
		raw := buildTestICO([]struct {
			width    uint8
			height   uint8
			bitCount uint16
			payload  []byte
		}{
			{width: 16, height: 16, bitCount: 8, payload: []byte("ico-16-8bit")},
			{width: 16, height: 16, bitCount: 32, payload: []byte("ico-16-32bit")},
			{width: 32, height: 32, bitCount: 32, payload: []byte("ico-32-32bit")},
			{width: 0, height: 0, bitCount: 32, payload: []byte("ico-256-png")},
		})

		images, err := ParseICO(raw)
		if err != nil {
			t.Fatalf("ParseICO 失败：%v", err)
		}
		if len(images) != 4 {
			t.Fatalf("期望 4 个图像条目，实际 %d", len(images))
		}
		if images[3].Width != 256 || images[3].Height != 256 {
			t.Fatalf("0 宽高应解码为 256x256，实际 %dx%d", images[3].Width, images[3].Height)
		}

		img16, err := SelectICOImage(images, 16)
		if err != nil || string(img16.Data) != "ico-16-32bit" {
			t.Fatalf("16px 优选结果异常：data=%q err=%v", img16.Data, err)
		}

		img24, err := SelectICOImage(images, 24)
		if err != nil || string(img24.Data) != "ico-32-32bit" {
			t.Fatalf("24px 等距应优先选择较大 32px 图像：data=%q err=%v", img24.Data, err)
		}

		img256, err := SelectICOImage(images, 256)
		if err != nil || string(img256.Data) != "ico-256-png" {
			t.Fatalf("256px 优选结果异常：data=%q err=%v", img256.Data, err)
		}
	})

	t.Run("拒绝畸形或越界 ICO 数据", func(t *testing.T) {
		cases := []struct {
			name string
			data []byte
		}{
			{name: "空数据", data: nil},
			{name: "头部不足", data: []byte{0, 0, 1, 0}},
			{name: "保留位非零", data: []byte{1, 0, 1, 0, 1, 0}},
			{name: "光标类型非图标", data: []byte{0, 0, 2, 0, 1, 0}},
			{name: "条目数为零", data: []byte{0, 0, 1, 0, 0, 0}},
			{name: "目录表截断", data: []byte{0, 0, 1, 0, 2, 0, 16, 16, 0, 0}},
			{name: "负载长度为零", data: []byte{0, 0, 1, 0, 1, 0, 16, 16, 0, 0, 1, 0, 32, 0, 0, 0, 0, 0, 22, 0, 0, 0}},
			{name: "偏移指向目录内", data: []byte{0, 0, 1, 0, 1, 0, 16, 16, 0, 0, 1, 0, 32, 0, 4, 0, 0, 0, 6, 0, 0, 0, 1, 2, 3, 4}},
			{name: "偏移加长度越界", data: []byte{0, 0, 1, 0, 1, 0, 16, 16, 0, 0, 1, 0, 32, 0, 10, 0, 0, 0, 22, 0, 0, 0, 1, 2}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := ParseICO(tc.data); err == nil {
					t.Fatalf("预期 %s 解析失败，但返回成功", tc.name)
				}
			})
		}
		if _, err := SelectICOImage(nil, 16); err == nil {
			t.Fatal("空切片调用 SelectICOImage 应失败")
		}
	})
}

func TestBuildTrayMenuEntries(t *testing.T) {
	items := []TrayMenuItem{
		{Separator: true},
		{Label: "   "},
		{Label: "  打开控制面板  "},
		{Separator: true},
		{Separator: true},
		{Label: "状态", Disabled: true},
		{Label: "退出程序"},
		{Separator: true},
	}

	entries := buildTrayMenuEntries(items)
	if len(entries) != 4 {
		t.Fatalf("期望 4 个规范化菜单条目，实际 %d：%+v", len(entries), entries)
	}
	if entries[0].item.Label != "打开控制面板" || entries[0].id != trayMenuCommandBase {
		t.Fatalf("条目 0 不符合预期：%+v", entries[0])
	}
	if !entries[1].item.Separator || entries[1].id != 0 {
		t.Fatalf("条目 1 应为分隔线：%+v", entries[1])
	}
	if entries[2].item.Label != "状态" || !entries[2].item.Disabled || entries[2].id != trayMenuCommandBase+1 {
		t.Fatalf("条目 2 不符合预期：%+v", entries[2])
	}
	if entries[3].item.Label != "退出程序" || entries[3].id != trayMenuCommandBase+2 {
		t.Fatalf("条目 3 不符合预期：%+v", entries[3])
	}
}

func TestEncodeUTF16Fixed(t *testing.T) {
	t.Run("正常编码与 NUL 结尾", func(t *testing.T) {
		got := EncodeUTF16Fixed("QMediaSync 正在后台运行中", 32)
		if len(got) != 32 {
			t.Fatalf("长度=%d，期望 32", len(got))
		}
		if got[len(got)-1] != 0 {
			t.Fatal("末尾缺少 NUL 终止符")
		}
		trimmed := got[:slices.Index(got, 0)]
		if decoded := string(utf16.Decode(trimmed)); decoded != "QMediaSync 正在后台运行中" {
			t.Fatalf("解码结果=%q", decoded)
		}
	})

	t.Run("剥离内部 NUL 字符", func(t *testing.T) {
		got := EncodeUTF16Fixed("A\x00B", 8)
		trimmed := got[:slices.Index(got, 0)]
		if decoded := string(utf16.Decode(trimmed)); decoded != "AB" {
			t.Fatalf("解码结果=%q，期望 AB", decoded)
		}
	})

	t.Run("截断时绝不拆断 UTF-16 代理对", func(t *testing.T) {
		// U+1F3AC (🎬) 编码为 2 个 UTF-16 码元；maxUnits=3 时最多保留 2 个非 NUL 码元，
		// "A" + "🎬" 需要 3 个非 NUL 码元，若只取前 2 个会拆断代理对，因此应安全退回为 "A"。
		got := EncodeUTF16Fixed("A🎬B", 3)
		if got[2] != 0 {
			t.Fatalf("缺少末尾 NUL：%v", got)
		}
		trimmed := got[:slices.Index(got, 0)]
		if decoded := string(utf16.Decode(trimmed)); decoded != "A" {
			t.Fatalf("截断代理对后解码结果=%q，期望 %q", decoded, "A")
		}
	})

	t.Run("边界容量处理", func(t *testing.T) {
		if got := EncodeUTF16Fixed("abc", 0); got != nil {
			t.Fatalf("maxUnits=0 应返回 nil，实际 %v", got)
		}
		got := EncodeUTF16Fixed("abc", 1)
		if len(got) != 1 || got[0] != 0 {
			t.Fatalf("maxUnits=1 应仅包含 NUL，实际 %v", got)
		}
	})
}

func TestParseDriveBitmask(t *testing.T) {
	if got := parseDriveBitmask(0); len(got) != 0 {
		t.Fatalf("空位掩码应返回空切片，实际 %v", got)
	}
	// C (bit 2), D (bit 3), Z (bit 25)
	mask := uint32((1 << 2) | (1 << 3) | (1 << 25))
	got := parseDriveBitmask(mask)
	want := []string{"C:\\", "D:\\", "Z:\\"}
	if !slices.Equal(got, want) {
		t.Fatalf("parseDriveBitmask=%v，期望 %v", got, want)
	}
}

func TestListLogicalDrives(t *testing.T) {
	drives, err := ListLogicalDrives()
	if err != nil {
		t.Fatalf("ListLogicalDrives 失败：%v", err)
	}
	if len(drives) == 0 {
		t.Fatal("ListLogicalDrives 不应返回空列表")
	}
	if runtime.GOOS == "windows" {
		for _, drive := range drives {
			if len(drive) != 3 || drive[1] != ':' || drive[2] != '\\' || drive[0] < 'A' || drive[0] > 'Z' {
				t.Fatalf("Windows 盘符格式无效：%q", drive)
			}
		}
	} else {
		if !slices.Equal(drives, []string{"/"}) {
			t.Fatalf("非 Windows 平台期望 [/]，实际 %v", drives)
		}
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ListLogicalDrivesContext(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消上下文应返回 context.Canceled，实际 %v", err)
	}
}

func TestPublishFileNoReplaceAndLock(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "tmp.part")
	dst := filepath.Join(dir, "final.dat")
	if err := os.WriteFile(src, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PublishFileNoReplace(src, dst); err != nil {
		t.Fatalf("首次非覆盖发布失败：%v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "payload" {
		t.Fatalf("目标内容异常：got=%q err=%v", got, err)
	}

	src2 := filepath.Join(dir, "tmp2.part")
	if err := os.WriteFile(src2, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PublishFileNoReplace(src2, dst); !errors.Is(err, os.ErrExist) {
		t.Fatalf("已存在目标应返回 os.ErrExist，实际 %v", err)
	}

	lockPath := filepath.Join(dir, "instance.lock")
	f1, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f1.Close()
	if err := LockFileExclusive(f1); err != nil {
		t.Fatalf("首次加锁失败：%v", err)
	}

	f2, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f2.Close()
	if err := LockFileExclusive(f2); err == nil {
		t.Fatal("重复排他加锁应失败")
	}

	// 验证菜单与工具链相关纯字符串处理保持无控制符问题
	if strings.Contains(string(utf16.Decode(EncodeUTF16Fixed("QMediaSync", 16)[:10])), "\x00") {
		t.Fatal("编码结果不应包含多余 NUL")
	}
}
