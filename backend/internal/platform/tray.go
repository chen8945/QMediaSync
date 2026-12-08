package platform

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"unicode/utf16"
)

// ErrUnsupportedPlatform 表示当前操作系统不支持该平台能力。
var ErrUnsupportedPlatform = errors.New("当前平台不支持该系统能力")

const (
	icoHeaderSize       = 6
	icoDirEntrySize     = 16
	icoTypeIcon         = 1
	trayMenuCommandBase = 1000
)

// TrayMenuItem 描述系统托盘右键菜单中的单个条目或分隔线。
type TrayMenuItem struct {
	Label     string
	Separator bool
	Disabled  bool
	OnClick   func()
}

// TrayConfig 定义系统托盘的提示文案、图标来源与交互回调。
type TrayConfig struct {
	Tooltip       string
	IconPath      string
	IconBytes     []byte
	MenuItems     []TrayMenuItem
	OnDoubleClick func()
	OnReady       func()
}

// ICOImage 描述从 .ico 字节流解析出的单个图标图像条目。
type ICOImage struct {
	Width      int
	Height     int
	ColorCount uint8
	Planes     uint16
	BitCount   uint16
	Data       []byte
}

// ParseICO 解析并校验 Windows .ico 文件字节流，返回其中的有效图标图像切片。
func ParseICO(data []byte) ([]ICOImage, error) {
	if len(data) < icoHeaderSize {
		return nil, fmt.Errorf("ICO 数据长度不足：%d", len(data))
	}
	reserved := binary.LittleEndian.Uint16(data[0:2])
	imageType := binary.LittleEndian.Uint16(data[2:4])
	count := int(binary.LittleEndian.Uint16(data[4:6]))
	if reserved != 0 {
		return nil, fmt.Errorf("ICO 文件头保留字段无效：%d", reserved)
	}
	if imageType != icoTypeIcon {
		return nil, fmt.Errorf("不是有效的 ICO 图标类型：%d", imageType)
	}
	if count == 0 {
		return nil, errors.New("ICO 文件不包含任何图像条目")
	}

	dirEnd := uint64(icoHeaderSize) + uint64(count)*icoDirEntrySize
	if dirEnd > uint64(len(data)) {
		return nil, fmt.Errorf("ICO 目录表越界：需要 %d 字节，实际 %d 字节", dirEnd, len(data))
	}

	images := make([]ICOImage, 0, count)
	for i := range count {
		base := icoHeaderSize + i*icoDirEntrySize
		width := int(data[base])
		if width == 0 {
			width = 256
		}
		height := int(data[base+1])
		if height == 0 {
			height = 256
		}
		colorCount := data[base+2]
		planes := binary.LittleEndian.Uint16(data[base+4 : base+6])
		bitCount := binary.LittleEndian.Uint16(data[base+6 : base+8])
		bytesInRes := binary.LittleEndian.Uint32(data[base+8 : base+12])
		imageOffset := binary.LittleEndian.Uint32(data[base+12 : base+16])

		if bytesInRes == 0 {
			return nil, fmt.Errorf("ICO 第 %d 个图像条目长度为 0", i)
		}
		start := uint64(imageOffset)
		end := start + uint64(bytesInRes)
		if start < dirEnd || end > uint64(len(data)) {
			return nil, fmt.Errorf("ICO 第 %d 个图像条目偏移越界：offset=%d size=%d total=%d", i, imageOffset, bytesInRes, len(data))
		}
		images = append(images, ICOImage{
			Width:      width,
			Height:     height,
			ColorCount: colorCount,
			Planes:     planes,
			BitCount:   bitCount,
			Data:       data[start:end],
		})
	}
	return images, nil
}

// SelectICOImage 从解析后的 ICO 条目中选择最接近期望尺寸且色深更高的图像。
func SelectICOImage(images []ICOImage, preferredSize int) (ICOImage, error) {
	if len(images) == 0 {
		return ICOImage{}, errors.New("没有可用的 ICO 图像条目")
	}
	if preferredSize <= 0 {
		preferredSize = 16
	}

	best := images[0]
	bestDist := absInt(best.Width - preferredSize)
	for _, candidate := range images[1:] {
		dist := absInt(candidate.Width - preferredSize)
		if dist < bestDist {
			best = candidate
			bestDist = dist
			continue
		}
		if dist == bestDist {
			// 同等距离下优先选择不小于目标尺寸且色深更高的图标，缩小比放大更清晰。
			candGE := candidate.Width >= preferredSize
			bestGE := best.Width >= preferredSize
			if (candGE && !bestGE) || (candGE == bestGE && candidate.BitCount > best.BitCount) {
				best = candidate
				bestDist = dist
			}
		}
	}
	return best, nil
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// EncodeUTF16Fixed 将字符串编码为以 NUL 结尾、固定长度的 UTF-16 缓冲区，截断时绝不拆断代理对。
func EncodeUTF16Fixed(s string, maxUnits int) []uint16 {
	if maxUnits <= 0 {
		return nil
	}
	buf := make([]uint16, maxUnits)
	copyUTF16Fixed(buf, s)
	return buf
}

// copyUTF16Fixed 将字符串写入定长 UTF-16 缓冲区并保证结尾为 0，返回写入的非 NUL 码元数量。
func copyUTF16Fixed(dst []uint16, s string) int {
	if len(dst) == 0 {
		return 0
	}
	clear(dst)
	if len(dst) == 1 {
		return 0
	}
	// 去除字符串内部 NUL，避免 Win32 API 提前截断。
	cleaned := strings.ReplaceAll(s, "\x00", "")
	encoded := utf16.Encode([]rune(cleaned))
	limit := len(dst) - 1
	if len(encoded) > limit {
		encoded = encoded[:limit]
		// 若截断位置落在高代理项（0xD800-0xDBFF），回退 1 个码元避免产生非法 UTF-16。
		if len(encoded) > 0 && encoded[len(encoded)-1] >= 0xD800 && encoded[len(encoded)-1] <= 0xDBFF {
			encoded = encoded[:len(encoded)-1]
		}
	}
	copy(dst, encoded)
	return len(encoded)
}

type trayMenuEntry struct {
	id   uint32
	item TrayMenuItem
}

// buildTrayMenuEntries 规范化托盘菜单条目：过滤空白非分隔项，合并首尾及连续分隔线，并分配稳定命令 ID。
func buildTrayMenuEntries(items []TrayMenuItem) []trayMenuEntry {
	entries := make([]trayMenuEntry, 0, len(items))
	nextID := uint32(trayMenuCommandBase)
	for _, item := range items {
		if item.Separator {
			if len(entries) == 0 || entries[len(entries)-1].item.Separator {
				continue
			}
			entries = append(entries, trayMenuEntry{item: TrayMenuItem{Separator: true}})
			continue
		}
		label := strings.TrimSpace(item.Label)
		if label == "" {
			continue
		}
		item.Label = label
		entries = append(entries, trayMenuEntry{
			id:   nextID,
			item: item,
		})
		nextID++
	}
	for len(entries) > 0 && entries[len(entries)-1].item.Separator {
		entries = entries[:len(entries)-1]
	}
	return entries
}

// parseDriveBitmask 将 Windows GetLogicalDrives 返回的位掩码解码为有序盘符根路径切片（A:\ .. Z:\）。
func parseDriveBitmask(mask uint32) []string {
	if mask == 0 {
		return nil
	}
	drives := make([]string, 0, 8)
	for i := range 26 {
		if mask&(1<<uint(i)) != 0 {
			drives = append(drives, string([]byte{'A' + byte(i), ':', '\\'}))
		}
	}
	return drives
}
