package models

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"qmediasync/internal/db"
)

func TestEmbyPathMappingResolveUsesDirectoryBoundary(t *testing.T) {
	localRoot := t.TempDir()
	for _, test := range []struct {
		name, root, candidate, relative string
		matched                         bool
	}{
		{"nested file", "/emby/strm", "/emby/strm/电影/视频.strm", "电影/视频.strm", true},
		{"exact root", "/emby/strm/", "/emby/strm", ".", true},
		{"filesystem root", "/", "/film.strm", "film.strm", true},
		{"sibling prefix", "/emby/strm", "/emby/strm-other/film.strm", "", false},
		{"parent traversal", "/emby/strm", "/emby/strm/../film.strm", "", false},
		{"dot component", "/emby/strm", "/emby/strm/./film.strm", "", false},
		{"mixed separators", "/emby/strm", `/emby/strm/..\film.strm`, "", false},
		{"Windows mount", `D:\Emby\STRM`, `d:\emby\strm\Film\video.strm`, "Film/video.strm", true},
		{"Windows root", `D:\`, `d:\video.strm`, "video.strm", true},
		{"UNC mount", `\\server\share\STRM`, `\\SERVER\share\strm\Film\video.strm`, "Film/video.strm", true},
		{"UNC traversal", `\\server\share\STRM`, `\\server\share\STRM\..\film.strm`, "", false},
		{"wrong drive", `D:\Emby`, `E:\Emby\video.strm`, "", false},
		{"Windows trailing dot traversal", `D:\Emby`, `D:\Emby\.. \video.strm`, "", false},
		{"Windows stream", `D:\Emby`, `D:\Emby\video.strm:hidden`, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			mapping := EmbyPathMapping{EmbyRoot: test.root, LocalRoot: localRoot}
			relative, matched := mapping.RelativePath(test.candidate)
			if matched != test.matched || relative != test.relative {
				t.Fatalf("relative = %q, %v; want %q, %v", relative, matched, test.relative, test.matched)
			}
			local, matched := mapping.ResolveLocalPath(test.candidate)
			if matched != test.matched || matched && local != filepath.Join(localRoot, filepath.FromSlash(test.relative)) {
				t.Fatalf("local = %q, %v", local, matched)
			}
		})
	}
}

func TestNormalizeEmbyPathMappings(t *testing.T) {
	localRoot := t.TempDir()
	for _, test := range []struct {
		name    string
		roots   []string
		local   string
		invalid bool
	}{
		{name: "empty"},
		{name: "separate roots", roots: []string{"/emby/films/", "/emby/films-old"}},
		{name: "duplicate", roots: []string{"/emby/films", "/emby/films/"}, invalid: true},
		{name: "nested", roots: []string{"/emby", "/emby/films"}, invalid: true},
		{name: "Windows overlap", roots: []string{`C:\Emby`, `c:\emby\films`}, invalid: true},
		{name: "relative", roots: []string{"emby/films"}, invalid: true},
		{name: "URL", roots: []string{"https://host/films"}, invalid: true},
		{name: "control", roots: []string{"/emby\x00/films"}, invalid: true},
		{name: "traversal", roots: []string{"/emby/../films"}, invalid: true},
		{name: "incomplete UNC", roots: []string{`\\server`}, invalid: true},
		{name: "relative local", roots: []string{"/emby"}, local: "relative", invalid: true},
		{name: "local traversal", roots: []string{"/emby"}, local: filepath.Join(localRoot, "child") + string(filepath.Separator) + "..", invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			local := test.local
			if local == "" {
				local = localRoot
			}
			mappings := make([]EmbyPathMapping, len(test.roots))
			for i, root := range test.roots {
				mappings[i] = EmbyPathMapping{EmbyRoot: root, LocalRoot: local, SyncPathID: 7}
			}
			normalized, err := NormalizeEmbyPathMappings(mappings)
			if (err != nil) != test.invalid {
				t.Fatalf("normalize error = %v", err)
			}
			if err == nil && len(normalized) > 0 && normalized[0].SyncPathID != 7 {
				t.Fatal("lost explicit sync root")
			}
		})
	}
}

func TestEmbyConfigPathMappingsDecode(t *testing.T) {
	for _, raw := range []string{"", "[]", "null"} {
		config := MediaServerConfig{PathMappingsJSON: raw}
		if err := config.AfterFind(nil); err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		var value map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &value); err != nil {
			t.Fatal(err)
		}
		if string(value["path_mappings"]) != "[]" {
			t.Fatalf("empty mappings = %s", value["path_mappings"])
		}
		if _, exists := value["path_mappings_json"]; exists {
			t.Fatal("storage JSON exposed")
		}
	}
	config := MediaServerConfig{PathMappingsJSON: "{broken"}
	if err := config.AfterFind(nil); err == nil {
		t.Fatal("corrupt mappings accepted")
	}
}

func TestInferEmbyPathMappingUsesCompleteRelativeComponents(t *testing.T) {
	localRoot := t.TempDir()
	for _, tc := range []struct {
		name, embyPath, relative, wantRoot string
	}{
		{"POSIX", "/media/Films/A/A.strm", "Films/A/A.strm", "/media"},
		{"single file", "/media/A.strm", "A.strm", "/media"},
		{"filesystem root", "/A.strm", "A.strm", "/"},
		{"Windows case", `d:\Media\films\A\a.strm`, "Films/A/A.strm", "D:/Media"},
		{"UNC", `\\NAS\Media\Films\A\A.strm`, "Films/A/A.strm", "//NAS/Media"},
		{"component prefix", "/media/ExtraFilms/A/A.strm", "Films/A/A.strm", ""},
		{"same filename different tree", "/media/Other/A.strm", "Films/A/A.strm", ""},
		{"traversal", "/media/Films/../A/A.strm", "Films/A/A.strm", ""},
		{"UNC share is not a relative directory", `\\NAS\Media\A.strm`, "Media/A.strm", ""},
		{"outside local root", "/media/A.strm", "../A.strm", ""},
		{"local root itself", "/media/A.strm", ".", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := filepath.Join(localRoot, filepath.FromSlash(tc.relative))
			mapping, ok := inferEmbyPathMapping(tc.embyPath, localRoot, local)
			if ok != (tc.wantRoot != "") || ok && (mapping.EmbyRoot != tc.wantRoot || mapping.LocalRoot != localRoot) {
				t.Fatalf("mapping=%+v matched=%v, want root=%q", mapping, ok, tc.wantRoot)
			}
		})
	}
}

func TestInferEmbyPathMappingNormalizesLocalSeparators(t *testing.T) {
	parent := t.TempDir()
	localRoot := filepath.Join(parent, "115open")
	localPath := filepath.Join(localRoot, "电影", "视频.strm")
	separator := string(filepath.Separator)
	for _, tc := range []struct {
		name, root, local string
		matched           bool
	}{
		{"stored path", localRoot, filepath.ToSlash(localPath), true},
		{"stored root", filepath.ToSlash(localRoot), localPath, true},
		{"mixed separators", filepath.ToSlash(localRoot) + "/", localRoot + "/电影" + separator + "视频.strm", true},
		{"trailing root separator", localRoot + separator, localPath, true},
		{"repeated native separators", parent + separator + separator + "115open", localRoot + separator + separator + "电影" + separator + separator + "视频.strm", true},
		{"repeated stored separators", filepath.ToSlash(parent) + "//115open/", filepath.ToSlash(localRoot) + "//电影//视频.strm", true},
		{"dot in root", parent + separator + "." + separator + "115open", localPath, false},
		{"parent in root", localRoot + separator + ".." + separator + "115open", localPath, false},
		{"dot in path", localRoot, localRoot + separator + "." + separator + "电影" + separator + "视频.strm", false},
		{"parent in path", localRoot, localRoot + separator + "child" + separator + ".." + separator + "电影" + separator + "视频.strm", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mapping, ok := inferEmbyPathMapping("/media/电影/视频.strm", tc.root, tc.local)
			if ok != tc.matched || ok && (mapping.EmbyRoot != "/media" || mapping.LocalRoot != tc.root) {
				t.Fatalf("mapping=%+v matched=%v, want matched=%v with original root=%q", mapping, ok, tc.matched, tc.root)
			}
		})
	}
}

func TestMapLocalPathToRemoteLongestPrefixAndBoundary(t *testing.T) {
	posixMappings := []EmbyPathMapping{
		{LocalRoot: "/media", EmbyRoot: "/emby/all"},
		{LocalRoot: "/media/tv/", EmbyRoot: "/emby/tv"},
		{LocalRoot: "/media/tv/anime", EmbyRoot: "/emby/anime/"},
		{LocalRoot: "/", EmbyRoot: "/emby-root"},
	}
	for _, tc := range []struct {
		name         string
		mappings     []EmbyPathMapping
		localPath    string
		wantRemote   string
		wantEmbyRoot string
		wantMatched  bool
	}{
		{
			name:         "longest nested root wins",
			mappings:     posixMappings,
			localPath:    "/media/tv/anime/OnePiece/S01E01.strm",
			wantRemote:   "/emby/anime/OnePiece/S01E01.strm",
			wantEmbyRoot: "/emby/anime/",
			wantMatched:  true,
		},
		{
			name:         "middle nested root with trailing slash",
			mappings:     posixMappings,
			localPath:    "/media/tv/Show/S01E01.strm",
			wantRemote:   "/emby/tv/Show/S01E01.strm",
			wantEmbyRoot: "/emby/tv",
			wantMatched:  true,
		},
		{
			name:        "boundary isolation prevents /media/tv matching /media/tv2",
			mappings:    []EmbyPathMapping{{LocalRoot: "/media/tv", EmbyRoot: "/emby/tv"}},
			localPath:   "/media/tv2/Show/S01E01.strm",
			wantMatched: false,
		},
		{
			name:         "boundary isolation falls back to parent /media not sibling /media/tv",
			mappings:     posixMappings,
			localPath:    "/media/tv2/Show/S01E01.strm",
			wantRemote:   "/emby/all/tv2/Show/S01E01.strm",
			wantEmbyRoot: "/emby/all",
			wantMatched:  true,
		},
		{
			name:         "exact root match",
			mappings:     []EmbyPathMapping{{LocalRoot: "/media/tv/", EmbyRoot: "/emby/tv/"}},
			localPath:    "/media/tv",
			wantRemote:   "/emby/tv",
			wantEmbyRoot: "/emby/tv/",
			wantMatched:  true,
		},
		{
			name:         "filesystem root exact match",
			mappings:     []EmbyPathMapping{{LocalRoot: "/", EmbyRoot: "/"}},
			localPath:    "/",
			wantRemote:   "/",
			wantEmbyRoot: "/",
			wantMatched:  true,
		},
		{
			name:         "filesystem root child join has single leading slash",
			mappings:     []EmbyPathMapping{{LocalRoot: "/", EmbyRoot: "/"}},
			localPath:    "/movie.strm",
			wantRemote:   "/movie.strm",
			wantEmbyRoot: "/",
			wantMatched:  true,
		},
		{
			name: "windows backslash and case-insensitive longest prefix",
			mappings: []EmbyPathMapping{
				{LocalRoot: `D:\Media`, EmbyRoot: "/emby/all"},
				{LocalRoot: `D:\Media\TV\`, EmbyRoot: "/emby/tv"},
			},
			localPath:    `d:/media/tv/Show/S01E01.strm`,
			wantRemote:   "/emby/tv/Show/S01E01.strm",
			wantEmbyRoot: "/emby/tv",
			wantMatched:  true,
		},
		{
			name: "windows boundary non-match",
			mappings: []EmbyPathMapping{
				{LocalRoot: `D:\Media\TV`, EmbyRoot: "/emby/tv"},
			},
			localPath:   `D:\Media\TV2\Show\S01E01.strm`,
			wantMatched: false,
		},
		{
			name: "windows exact drive root",
			mappings: []EmbyPathMapping{
				{LocalRoot: `D:\`, EmbyRoot: `E:\Emby\`},
			},
			localPath:    `d:\Film\Avatar.strm`,
			wantRemote:   "E:/Emby/Film/Avatar.strm",
			wantEmbyRoot: `E:\Emby\`,
			wantMatched:  true,
		},
		{
			name: "windows UNC longest prefix and case-insensitive",
			mappings: []EmbyPathMapping{
				{LocalRoot: `\\NAS\Share`, EmbyRoot: "/emby/nas"},
				{LocalRoot: `\\NAS\Share\STRM`, EmbyRoot: "/emby/strm"},
			},
			localPath:    `\\nas\share\strm\Movie\A.strm`,
			wantRemote:   "/emby/strm/Movie/A.strm",
			wantEmbyRoot: "/emby/strm",
			wantMatched:  true,
		},
		{
			name: "windows UNC boundary non-match",
			mappings: []EmbyPathMapping{
				{LocalRoot: `\\NAS\Share\STRM`, EmbyRoot: "/emby/strm"},
			},
			localPath:   `\\NAS\Share\STRM2\Movie\A.strm`,
			wantMatched: false,
		},
		{
			name:        "rejects traversal",
			mappings:    posixMappings,
			localPath:   "/media/tv/../secret.strm",
			wantMatched: false,
		},
		{
			name:        "rejects relative path",
			mappings:    posixMappings,
			localPath:   "media/tv/a.strm",
			wantMatched: false,
		},
		{
			name:        "rejects posix path with backslash",
			mappings:    posixMappings,
			localPath:   `/media/tv\a.strm`,
			wantMatched: false,
		},
		{
			name:        "rejects control characters",
			mappings:    posixMappings,
			localPath:   "/media/tv\x00/a.strm",
			wantMatched: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotRemote, gotMapping, ok := MapLocalPathToRemote(tc.localPath, tc.mappings)
			if ok != tc.wantMatched {
				t.Fatalf("MapLocalPathToRemote(%q) matched=%v (remote=%q), want matched=%v", tc.localPath, ok, gotRemote, tc.wantMatched)
			}
			if !ok {
				if gotMapping != nil || gotRemote != "" {
					t.Fatalf("unmatched returned non-empty remote=%q mapping=%+v", gotRemote, gotMapping)
				}
				return
			}
			if gotRemote != tc.wantRemote || gotMapping == nil || gotMapping.EmbyRoot != tc.wantEmbyRoot {
				t.Fatalf("MapLocalPathToRemote(%q) = (%q, %+v), want (%q, EmbyRoot=%q)", tc.localPath, gotRemote, gotMapping, tc.wantRemote, tc.wantEmbyRoot)
			}
		})
	}
}

func TestEmbyPathMappingResolveRemotePath(t *testing.T) {
	mapping := EmbyPathMapping{LocalRoot: "/local/strm/", EmbyRoot: "/emby/strm/"}
	if got, ok := mapping.ResolveRemotePath("/local/strm/Movie/A.strm"); !ok || got != "/emby/strm/Movie/A.strm" {
		t.Fatalf("ResolveRemotePath child = (%q, %v), want (/emby/strm/Movie/A.strm, true)", got, ok)
	}
	if got, ok := mapping.ResolveRemotePath("/local/strm"); !ok || got != "/emby/strm" {
		t.Fatalf("ResolveRemotePath exact = (%q, %v), want (/emby/strm, true)", got, ok)
	}
	if _, ok := mapping.ResolveRemotePath("/local/strm2/A.strm"); ok {
		t.Fatal("ResolveRemotePath must not cross segment boundary")
	}
}

func TestMapLocalPathToRemoteByServerIsolatesEndpoints(t *testing.T) {
	setupEmbyRefreshTestDB(t)
	embyMappings, _ := json.Marshal([]EmbyPathMapping{
		{LocalRoot: "/qms/media", EmbyRoot: "/emby/all"},
		{LocalRoot: "/qms/media/tv", EmbyRoot: "/emby/tv"},
	})
	jfMappings, _ := json.Marshal([]EmbyPathMapping{
		{LocalRoot: "/qms/media/tv", EmbyRoot: "/jellyfin/tv"},
	})
	if err := db.Db.Model(&MediaServerConfig{}).Where("media_server_type = ?", MediaServerEmby).Update("path_mappings_json", string(embyMappings)).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Db.Create(&MediaServerConfig{
		MediaServerType:  MediaServerJellyfin,
		Enabled:          true,
		ServerURL:        "http://jf.invalid",
		APIKey:           "key",
		PathMappingsJSON: string(jfMappings),
	}).Error; err != nil {
		t.Fatal(err)
	}

	gotEmby, _, ok, err := MapLocalPathToRemoteByServer(MediaServerEmby, "/qms/media/tv/Show/E01.strm")
	if err != nil || !ok || gotEmby != "/emby/tv/Show/E01.strm" {
		t.Fatalf("Emby reverse mapping = (%q, %v, %v), want (/emby/tv/Show/E01.strm, true, nil)", gotEmby, ok, err)
	}
	gotJF, _, ok, err := MapLocalPathToRemoteByServer(MediaServerJellyfin, "/qms/media/tv/Show/E01.strm")
	if err != nil || !ok || gotJF != "/jellyfin/tv/Show/E01.strm" {
		t.Fatalf("Jellyfin reverse mapping = (%q, %v, %v), want (/jellyfin/tv/Show/E01.strm, true, nil)", gotJF, ok, err)
	}
	if _, _, ok, err := MapLocalPathToRemoteByServer(MediaServerJellyfin, "/qms/media/movies/A.strm"); err != nil || ok {
		t.Fatalf("Jellyfin unmapped path = (%v, %v), want (false, nil)", ok, err)
	}
}
