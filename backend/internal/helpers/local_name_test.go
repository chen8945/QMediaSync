package helpers

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsPathKeyNormalizesASCIIPaths(t *testing.T) {
	for _, tc := range []struct{ path, key string }{
		{"", ""}, {"Z", "z"},
		{`F:\STRM\Movie.strm`, "f:/strm/movie.strm"},
		{"f:/strm/movie.strm", "f:/strm/movie.strm"},
		{`\\Server\Media\Movie.strm`, "//server/media/movie.strm"},
		{"Folder/../ Movie .strm", "folder/../ movie .strm"},
	} {
		if got := WindowsPathKey(tc.path); got != tc.key {
			t.Errorf("path=%q key=%q want=%q", tc.path, got, tc.key)
		}
	}
}

func TestWindowsPathKeyMatchesFileSystem(t *testing.T) {
	if filepath.Separator != '\\' {
		t.Skip("仅 Windows 使用文件名大小写等价目标")
	}
	for _, pair := range [][2]string{
		{"Movie", "movie"}, {"Ä", "ä"}, {"Σ", "σ"},
		{"K", "K"}, {"Ω", "Ω"}, {"Å", "Å"}, {"I", "İ"},
		{"I", "ı"}, {"S", "ſ"}, {"σ", "ς"}, {"ß", "ẞ"}, {"𐐀", "𐐨"},
	} {
		t.Run(pair[0]+"_"+pair[1], func(t *testing.T) {
			dir := t.TempDir()
			left, right := filepath.Join(dir, pair[0]+".strm"), filepath.Join(dir, pair[1]+".strm")
			if err := os.WriteFile(left, []byte("original"), 0o600); err != nil {
				t.Fatal(err)
			}
			file, err := os.OpenFile(right, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil && !errors.Is(err, os.ErrExist) {
				t.Fatal(err)
			}
			if file != nil {
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if sameKey, sameFile := WindowsPathKey(left) == WindowsPathKey(right), errors.Is(err, os.ErrExist); sameKey != sameFile {
				t.Fatalf("文件名比较与实际创建结果不符：%q / %q，sameKey=%t sameFile=%t", pair[0], pair[1], sameKey, sameFile)
			}
		})
	}
}

func BenchmarkWindowsPathKey(b *testing.B) {
	for _, tc := range []struct{ name, path string }{
		{"ASCII", "F:/STRM/Media/Movies/movie.strm"},
		{"ASCIIUnchanged", "f:/strm/media/movies/movie.strm"},
		{"Chinese", "F:/STRM/媒体/电影/电影名称.strm"},
		{"Unicode", "F:/STRM/ΟΣ/İ/A／BKÄ𐐀.strm"},
		{"NativeSeparators", `F:\STRM\Media\Movies\movie.strm`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				WindowsPathKey(tc.path)
			}
		})
	}
}

func TestLocal115Name(t *testing.T) {
	for _, tt := range []struct{ name, unix, windows string }{
		{"中文 [1080p] #1&2%.mkv", "中文 [1080p] #1&2%.mkv", "中文 [1080p] #1&2%.mkv"},
		{`a/b\c.mkv`, "a／b＼c.mkv", "a／b＼c.mkv"},
		{`a<>:"|?*.nfo`, `a<>:"|?*.nfo`, "a＜＞：＂｜？＊.nfo"},
		{"movie**", "movie**", "movie＊＊"},
		{"name. ", "name. ", "name．　"},
		{".hidden", ".hidden", ".hidden"},
		{"NUL.nfo", "NUL.nfo", "_NUL.nfo"},
		{"CON .nfo", "CON .nfo", "_CON .nfo"},
		{"CONIN$", "CONIN$", "_CONIN$"},
		{"CONOUT$", "CONOUT$", "_CONOUT$"},
		{"con.mkv", "con.mkv", "_con.mkv"},
		{"COM¹", "COM¹", "_COM¹"},
		{"LPT9", "LPT9", "_LPT9"},
		{"COM12", "COM12", "COM12"},
		{"a\x01b", "a\x01b", "a_b"},
	} {
		for _, windows := range []bool{false, true} {
			want := tt.unix
			if windows {
				want = tt.windows
			}
			if got := local115Name(tt.name, windows); got != want {
				t.Errorf("name=%q windows=%t: got=%q want=%q", tt.name, windows, got, want)
			}
		}
	}
}

func TestLocal115PathPreservesLiteralBackslashSegments(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  string
	}{
		{input: `Show\A`, want: "Show＼A"},
		{input: `Movies\2026/Show\A`, want: "Movies＼2026/Show＼A"},
		{input: `/Movies\2026/Season 1/Sub\Dir`, want: "/Movies＼2026/Season 1/Sub＼Dir"},
		{input: "Media/Season 1", want: "Media/Season 1"},
		{input: `./Show\A/../Keep\B`, want: "./Show＼A/../Keep＼B"},
	} {
		if got := Local115Path(tc.input); got != tc.want {
			t.Errorf("Local115Path(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}
