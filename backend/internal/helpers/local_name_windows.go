package helpers

import "golang.org/x/sys/windows"

func init() {
	downcase := windows.NewLazySystemDLL("ntdll.dll").NewProc("RtlDowncaseUnicodeChar")
	var lower [1 << 16]uint16
	for r := range lower {
		mapped, _, _ := downcase.Call(uintptr(r))
		lower[r] = uint16(mapped)
	}
	// Windows 按 UTF-16 码元比较文件名，不套用 Unicode 符号或补充平面的大小写关系。
	windowsPathLower = func(r rune) rune {
		if uint32(r) < uint32(len(lower)) {
			return rune(lower[r])
		}
		return r
	}
}
