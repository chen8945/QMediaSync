package helpers

import (
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
)

var windowsPathLower = unicode.ToLower

// WindowsPathKey 统一 Windows 目标比较中的分隔符和文件名大小写。
func WindowsPathKey(value string) string {
	changed := false
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c > unicode.MaxASCII {
			return strings.Map(WindowsPathRuneKey, value)
		}
		changed = changed || c == '\\' || 'A' <= c && c <= 'Z'
	}
	if !changed {
		return value
	}
	// ASCII 同时转换大小写和分隔符，保留无分配快路并避免逐字符回调。
	var out strings.Builder
	out.Grow(len(value))
	start := 0
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c == '\\':
			c = '/'
		case 'A' <= c && c <= 'Z':
			c += 'a' - 'A'
		default:
			continue
		}
		out.WriteString(value[start:i])
		out.WriteByte(c)
		start = i + 1
	}
	out.WriteString(value[start:])
	return out.String()
}

// WindowsPathRuneKey 与数据库函数共用当前 Windows 的文件名映射。
func WindowsPathRuneKey(r rune) rune {
	if r == '\\' {
		return '/'
	}
	return windowsPathLower(r)
}

// Join115RemotePath 保留原始组件中的分隔符，不将其解释为本地目录层级。
func Join115RemotePath(parent, name string) string {
	if parent == "" || parent == "." {
		return name
	}
	if parent == "/" {
		return "/" + name
	}
	return parent + "/" + name
}

// Local115Path 兼容仅有层级字符串的配置或旧任务；有原始组件时应逐组件调用 Local115Name。
func Local115Path(value string) string {
	parts := strings.Split(filepath.ToSlash(value), "/")
	changed := false
	for i, part := range parts {
		if part == "." || part == ".." {
			continue
		}
		name := Local115Name(part)
		changed = changed || name != part
		parts[i] = name
	}
	if !changed {
		return value
	}
	return strings.Join(parts, "/")
}

// Local115Name 只转换本地路径组件，远端名称和按 ID 的定位保持原值。
func Local115Name(name string) string {
	return local115Name(name, runtime.GOOS == "windows")
}

func local115Name(name string, windows bool) string {
	invalid := "/\\"
	if windows {
		invalid = "<>:\"/\\|?*\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c\x0d\x0e\x0f\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f"
	}
	first := strings.IndexAny(name, invalid)
	tail := len(name)
	reserved := false
	if windows && name != "" {
		tail = len(strings.TrimRight(name, ". "))
		base, _, _ := strings.Cut(name, ".")
		base = strings.TrimRight(base, " ")
		if len(base) >= 3 && len(base) <= 7 && strings.ContainsRune("CcPpAaNnLl", rune(base[0])) {
			upper := strings.ToUpper(base)
			reserved = upper == "CON" || upper == "PRN" || upper == "AUX" || upper == "NUL" || upper == "CONIN$" || upper == "CONOUT$" ||
				(len(upper) > 3 && (upper[:3] == "COM" || upper[:3] == "LPT") && strings.Contains("|1|2|3|4|5|6|7|8|9|¹|²|³|", "|"+upper[3:]+"|"))
		}
	}
	if first < 0 && tail == len(name) && !reserved {
		return name
	}
	var out strings.Builder
	out.Grow(len(name) + 8)
	if reserved {
		out.WriteByte('_')
	}
	for i, r := range name {
		switch {
		case r == '/':
			r = '／'
		case r == '\\':
			r = '＼'
		case windows && strings.ContainsRune("<>:\"|?*", r):
			r += 0xfee0
		case windows && r > 0 && r < 32:
			r = '_'
		case windows && i >= tail && (r == '.' || r == ' '):
			if r == '.' {
				r = '．'
			} else {
				r = '　'
			}
		}
		out.WriteRune(r)
	}
	return out.String()
}
