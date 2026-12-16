package app_test

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	internalImportPrefix  = "qmediasync/internal/"
	perftestTopDir        = "perftest"
	sqliteInternalPkg     = "qmediasync/internal/db/sqlite"
	cloudBrowserPkgPrefix = "qmediasync/internal/cloud/browser"
)

// backendLayerOrder 与 docs/engineering/backend-development.md 的 L0–L13 单向无环分层拓扑保持一致。
var backendLayerOrder = map[string]int{
	// L0
	"logging":    0,
	"platform":   0,
	"realtime":   0,
	"syncscope":  0,
	"validation": 0,
	// L1
	"helpers":   1,
	"mediautil": 1,
	// L2
	"cloudkit": 2,
	"db":       2,
	// L3
	"notification": 3,
	"providers":    3,
	"updater":      3,
	// L4
	"models": 4,
	// L5
	"cloud":    5,
	"database": 5,
	// L6
	"config":       6,
	"medialibrary": 6,
	// L7
	"httpapi":  7,
	"transfer": 7,
	// L8
	"proxy": 8,
	"strm":  8,
	// L9
	"scrape": 9,
	// L10
	"scheduler": 10,
	// L11
	"backup": 11,
	// L12
	"web": 12,
	// L13
	"app": 13,
}

// backendFixedRootDirs 对应后端架构红线第 7 条：高扇入与构建注入依赖的固定根路径。
var backendFixedRootDirs = []string{
	"helpers",
	"models",
	"db",
	"updater",
	"httpapi",
	"app",
}

// modelsAllowedInternalImports 对应后端架构红线第 2 条：internal/models 生产代码允许导入的 10 个基础/值类型包。
var modelsAllowedInternalImports = map[string]struct{}{
	"qmediasync/internal/cloudkit/types": {},
	"qmediasync/internal/db":             {},
	"qmediasync/internal/helpers":        {},
	"qmediasync/internal/logging":        {},
	"qmediasync/internal/mediautil":      {},
	"qmediasync/internal/notification":   {},
	"qmediasync/internal/providers/tmdb": {},
	"qmediasync/internal/realtime":       {},
	"qmediasync/internal/syncscope":      {},
	"qmediasync/internal/validation":     {},
}

type parsedInternalFile struct {
	relPath       string
	importPath    string
	topDir        string
	pkgName       string
	isTest        bool
	isExternalPkg bool
	requiresPerf  bool
	requiresInteg bool
	imports       []string
}

func TestBackendArchitectureBoundaries(t *testing.T) {
	internalRoot := locateBackendInternalRoot(t)
	topDirs := listTopLevelDirs(t, internalRoot)
	files := scanBackendInternalFiles(t, internalRoot)

	t.Run("fixed_root_directories", func(t *testing.T) {
		dirSet := make(map[string]struct{}, len(topDirs))
		for _, dir := range topDirs {
			dirSet[dir] = struct{}{}
		}
		for _, required := range backendFixedRootDirs {
			if _, ok := dirSet[required]; !ok {
				t.Errorf("固定根目录 backend/internal/%s 缺失，违反后端架构红线第 7 条", required)
			}
		}
	})

	t.Run("top_level_directory_registry_and_layer_dag", func(t *testing.T) {
		for _, dir := range topDirs {
			if dir == perftestTopDir {
				continue
			}
			if _, ok := backendLayerOrder[dir]; !ok {
				t.Errorf(
					"未登记的顶层目录 backend/internal/%s：请确认其所属层级并在 backend/internal/app/architecture_test.go、docs/engineering/backend-development.md 与 docs/engineering/repository-structure.md 同步更新",
					dir,
				)
			}
		}

		// 同时反向检查分层表不存在已删除的幽灵目录，避免门禁表随重构漂移。
		dirSet := make(map[string]struct{}, len(topDirs))
		for _, dir := range topDirs {
			dirSet[dir] = struct{}{}
		}
		for dir := range backendLayerOrder {
			if _, ok := dirSet[dir]; !ok {
				t.Errorf("分层表中的目录 backend/internal/%s 已不存在，请同步清理 architecture_test.go 与权威文档", dir)
			}
		}

		for _, f := range files {
			if !f.isProd() || f.topDir == perftestTopDir {
				continue
			}
			srcLayer, srcOK := backendLayerOrder[f.topDir]
			if !srcOK {
				continue
			}
			for _, imp := range f.imports {
				dstTop, ok := internalTopDir(imp)
				if !ok || dstTop == f.topDir || dstTop == perftestTopDir {
					continue
				}
				dstLayer, dstOK := backendLayerOrder[dstTop]
				if !dstOK {
					continue
				}
				if srcLayer <= dstLayer {
					t.Errorf(
						"违反单向分层红线：%s (%s, L%d) 不允许导入 %s (%s, L%d)",
						f.relPath, f.topDir, srcLayer, imp, dstTop, dstLayer,
					)
				}
			}
		}
	})

	t.Run("zero_package_cycles", func(t *testing.T) {
		graph := make(map[string][]string)
		edgeSeen := make(map[string]map[string]struct{})
		for _, f := range files {
			if !f.isProd() || f.topDir == perftestTopDir {
				continue
			}
			if _, ok := graph[f.importPath]; !ok {
				graph[f.importPath] = nil
			}
			for _, imp := range f.imports {
				if !strings.HasPrefix(imp, internalImportPrefix) || imp == f.importPath {
					continue
				}
				if edgeSeen[f.importPath] == nil {
					edgeSeen[f.importPath] = make(map[string]struct{})
				}
				if _, dup := edgeSeen[f.importPath][imp]; dup {
					continue
				}
				edgeSeen[f.importPath][imp] = struct{}{}
				graph[f.importPath] = append(graph[f.importPath], imp)
			}
		}

		if cycles := findPackageCycles(graph); len(cycles) > 0 {
			for _, cycle := range cycles {
				t.Errorf("检测到后端生产包循环依赖：%s", strings.Join(cycle, " -> "))
			}
		}
	})

	t.Run("models_purity_and_flat_package", func(t *testing.T) {
		modelsRoot := filepath.Join(internalRoot, "models")
		entries, err := os.ReadDir(modelsRoot)
		if err != nil {
			t.Fatalf("读取 %s 失败: %v", modelsRoot, err)
		}
		for _, entry := range entries {
			if entry.IsDir() && entry.Name() != "testdata" {
				t.Errorf("backend/internal/models 不允许横向拆分子目录 %q，违反后端架构红线第 2 条", entry.Name())
			}
		}

		for _, f := range files {
			if f.topDir != "models" {
				continue
			}
			if f.isProd() {
				for _, imp := range f.imports {
					if !strings.HasPrefix(imp, internalImportPrefix) || imp == "qmediasync/internal/models" {
						continue
					}
					if _, allowed := modelsAllowedInternalImports[imp]; !allowed {
						t.Errorf("models 生产文件 %s 导入了白名单外的内部包 %s，违反后端架构红线第 2 条", f.relPath, imp)
					}
				}
				continue
			}
			// package models 内部测试禁止导入 L5+ 上层包（如需依赖迁移等上层夹具必须使用 package models_test）。
			if f.isTest && !f.isExternalPkg && !f.requiresPerf {
				for _, imp := range f.imports {
					dstTop, ok := internalTopDir(imp)
					if !ok || dstTop == "models" {
						continue
					}
					if dstLayer, exists := backendLayerOrder[dstTop]; exists && dstLayer >= 5 {
						t.Errorf(
							"package models 内部测试 %s 导入了上层包 %s (L%d)，请改用 package models_test 避免测试环",
							f.relPath, imp, dstLayer,
						)
					}
				}
			}
		}
	})

	t.Run("db_sqlite_isolation", func(t *testing.T) {
		for _, f := range files {
			if !f.isProd() || f.topDir == "db" {
				continue
			}
			for _, imp := range f.imports {
				if imp == sqliteInternalPkg {
					t.Errorf("生产文件 %s 越界导入 %s（仅限 internal/db/ 内部导入，违反后端架构红线第 3 条）", f.relPath, imp)
				}
			}
		}
	})

	t.Run("cloud_browser_no_web_dependencies", func(t *testing.T) {
		for _, f := range files {
			if !f.isProd() || !hasPkgPrefix(f.importPath, cloudBrowserPkgPrefix) {
				continue
			}
			for _, imp := range f.imports {
				if hasPkgPrefix(imp, "github.com/gin-gonic/gin") ||
					hasPkgPrefix(imp, "qmediasync/internal/httpapi") ||
					hasPkgPrefix(imp, "qmediasync/internal/web") {
					t.Errorf("cloud/browser 生产文件 %s 禁止导入 Web 依赖 %s（违反后端架构红线第 5 条）", f.relPath, imp)
				}
			}
		}
	})

	t.Run("notification_and_control_decoupling", func(t *testing.T) {
		for _, f := range files {
			if !f.isProd() {
				continue
			}
			switch {
			case f.importPath == "qmediasync/internal/notification":
				for _, imp := range f.imports {
					if hasPkgPrefix(imp, "qmediasync/internal/notification/config") ||
						hasPkgPrefix(imp, "qmediasync/internal/notification/manager") {
						t.Errorf("notification 根包 %s 禁止反向导入子包 %s", f.relPath, imp)
					}
				}
			case hasPkgPrefix(f.importPath, "qmediasync/internal/notification/config"):
				for _, imp := range f.imports {
					if hasPkgPrefix(imp, "qmediasync/internal/models") {
						t.Errorf("notification/config %s 禁止导入 %s（违反后端架构红线第 6 条）", f.relPath, imp)
					}
				}
			case hasPkgPrefix(f.importPath, "qmediasync/internal/notification/manager"):
				for _, imp := range f.imports {
					if hasPkgPrefix(imp, "qmediasync/internal/notification/config") ||
						hasPkgPrefix(imp, "qmediasync/internal/scheduler/telegram") ||
						hasPkgPrefix(imp, "qmediasync/internal/scheduler/taskcontrol") ||
						hasPkgPrefix(imp, "qmediasync/internal/models") {
						t.Errorf("notification/manager %s 禁止导入 %s（违反后端架构红线第 6 条）", f.relPath, imp)
					}
				}
			case hasPkgPrefix(f.importPath, "qmediasync/internal/scheduler/telegram"):
				for _, imp := range f.imports {
					if hasPkgPrefix(imp, "qmediasync/internal/web/controllers") {
						t.Errorf("scheduler/telegram %s 禁止导入 %s（违反后端架构红线第 6 条）", f.relPath, imp)
					}
				}
			}
		}
	})

	t.Run("perftest_isolation", func(t *testing.T) {
		for _, f := range files {
			if f.topDir == perftestTopDir {
				// internal/perftest 下除零导入的包文档文件外，必须声明 //go:build perf。
				if len(f.imports) > 0 && !f.requiresPerf {
					t.Errorf("perftest 文件 %s 缺少 //go:build perf 构建标签，可能泄漏进生产构建", f.relPath)
				}
				continue
			}
			if f.requiresPerf {
				continue
			}
			for _, imp := range f.imports {
				if hasPkgPrefix(imp, internalImportPrefix+perftestTopDir) {
					t.Errorf("非 perf 文件 %s 禁止导入压测辅助包 %s", f.relPath, imp)
				}
			}
		}
	})
}

func TestFindPackageCycles(t *testing.T) {
	tests := []struct {
		name      string
		graph     map[string][]string
		wantCycle bool
	}{
		{
			name: "acyclic_dag",
			graph: map[string][]string{
				"a": {"b", "c"},
				"b": {"d"},
				"c": {"d"},
				"d": nil,
			},
			wantCycle: false,
		},
		{
			name: "direct_two_node_cycle",
			graph: map[string][]string{
				"a": {"b"},
				"b": {"a"},
			},
			wantCycle: true,
		},
		{
			name: "multi_hop_cycle",
			graph: map[string][]string{
				"entry": {"a"},
				"a":     {"b"},
				"b":     {"c"},
				"c":     {"a"},
			},
			wantCycle: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cycles := findPackageCycles(tc.graph)
			if got := len(cycles) > 0; got != tc.wantCycle {
				t.Fatalf("findPackageCycles() gotCycle=%v (cycles=%v), want %v", got, cycles, tc.wantCycle)
			}
		})
	}
}

func TestFileRequiresBuildTag(t *testing.T) {
	tests := []struct {
		name   string
		src    string
		target string
		want   bool
	}{
		{
			name:   "direct_perf_tag",
			src:    "//go:build perf\n\npackage p\n",
			target: "perf",
			want:   true,
		},
		{
			name:   "conjunction_with_os",
			src:    "//go:build perf && linux\n\npackage p\n",
			target: "perf",
			want:   true,
		},
		{
			name:   "negated_tag_is_not_required",
			src:    "//go:build !perf\n\npackage p\n",
			target: "perf",
			want:   false,
		},
		{
			name:   "disjunction_with_os_is_not_required",
			src:    "//go:build perf || linux\n\npackage p\n",
			target: "perf",
			want:   false,
		},
		{
			name:   "platform_only_tag",
			src:    "//go:build !windows\n\npackage p\n",
			target: "perf",
			want:   false,
		},
		{
			name:   "comment_after_package_ignored",
			src:    "package p\n\n//go:build perf\n",
			target: "perf",
			want:   false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fset := token.NewFileSet()
			parsed, err := parser.ParseFile(fset, "sample.go", tc.src, parser.ImportsOnly|parser.ParseComments)
			if err != nil {
				t.Fatalf("ParseFile failed: %v", err)
			}
			if got := fileRequiresBuildTag(parsed, tc.target); got != tc.want {
				t.Fatalf("fileRequiresBuildTag(%q) = %v, want %v", tc.target, got, tc.want)
			}
		})
	}
}

func (f parsedInternalFile) isProd() bool {
	return !f.isTest && !f.requiresPerf
}

func locateBackendInternalRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("无法通过 runtime.Caller 定位 architecture_test.go")
	}
	internalRoot := filepath.Clean(filepath.Join(filepath.Dir(thisFile), ".."))
	if filepath.Base(internalRoot) != "internal" {
		t.Fatalf("定位到的目录不是 backend/internal: %s", internalRoot)
	}
	return internalRoot
}

func listTopLevelDirs(t *testing.T, internalRoot string) []string {
	t.Helper()
	entries, err := os.ReadDir(internalRoot)
	if err != nil {
		t.Fatalf("读取 %s 失败: %v", internalRoot, err)
	}
	dirs := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") && entry.Name() != "testdata" {
			dirs = append(dirs, entry.Name())
		}
	}
	slices.Sort(dirs)
	return dirs
}

func scanBackendInternalFiles(t *testing.T, internalRoot string) []parsedInternalFile {
	t.Helper()
	fset := token.NewFileSet()
	var files []parsedInternalFile

	err := filepath.WalkDir(internalRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			name := d.Name()
			if name == "testdata" || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}

		rel, err := filepath.Rel(internalRoot, path)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		parts := strings.Split(relSlash, "/")
		if len(parts) < 2 {
			return fmt.Errorf("未预期的 internal 根目录 Go 文件: %s", relSlash)
		}
		pkgRelDir := filepath.ToSlash(filepath.Dir(rel))

		parsed, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly|parser.ParseComments)
		if err != nil {
			return fmt.Errorf("解析 %s 失败: %w", relSlash, err)
		}

		imports := make([]string, 0, len(parsed.Imports))
		for _, spec := range parsed.Imports {
			unquoted, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return fmt.Errorf("解析 %s 导入路径 %s 失败: %w", relSlash, spec.Path.Value, err)
			}
			imports = append(imports, unquoted)
		}

		pkgName := parsed.Name.Name
		files = append(files, parsedInternalFile{
			relPath:       "backend/internal/" + relSlash,
			importPath:    internalImportPrefix + pkgRelDir,
			topDir:        parts[0],
			pkgName:       pkgName,
			isTest:        strings.HasSuffix(d.Name(), "_test.go"),
			isExternalPkg: strings.HasSuffix(pkgName, "_test"),
			requiresPerf:  fileRequiresBuildTag(parsed, "perf"),
			requiresInteg: fileRequiresBuildTag(parsed, "integration"),
			imports:       imports,
		})
		return nil
	})
	if err != nil {
		t.Fatalf("扫描 %s 失败: %v", internalRoot, err)
	}
	return files
}

func fileRequiresBuildTag(file *ast.File, target string) bool {
	for _, group := range file.Comments {
		if group.Pos() >= file.Package {
			break
		}
		for _, comment := range group.List {
			if !constraint.IsGoBuild(comment.Text) {
				continue
			}
			expr, err := constraint.Parse(comment.Text)
			if err != nil {
				continue
			}
			if exprRequiresTag(expr, target) {
				return true
			}
		}
	}
	return false
}

func exprRequiresTag(expr constraint.Expr, target string) bool {
	switch e := expr.(type) {
	case *constraint.TagExpr:
		return e.Tag == target
	case *constraint.AndExpr:
		return exprRequiresTag(e.X, target) || exprRequiresTag(e.Y, target)
	case *constraint.OrExpr:
		return exprRequiresTag(e.X, target) && exprRequiresTag(e.Y, target)
	default:
		return false
	}
}

func internalTopDir(importPath string) (string, bool) {
	rest, ok := strings.CutPrefix(importPath, internalImportPrefix)
	if !ok || rest == "" {
		return "", false
	}
	top, _, _ := strings.Cut(rest, "/")
	return top, top != ""
}

func hasPkgPrefix(importPath, prefix string) bool {
	return importPath == prefix || strings.HasPrefix(importPath, prefix+"/")
}

func findPackageCycles(graph map[string][]string) [][]string {
	nodes := make([]string, 0, len(graph))
	for node := range graph {
		nodes = append(nodes, node)
	}
	slices.Sort(nodes)

	const (
		stateUnvisited = 0
		stateVisiting  = 1
		stateDone      = 2
	)
	state := make(map[string]int, len(graph))
	var stack []string
	var cycles [][]string
	seenCycles := make(map[string]struct{})

	var dfs func(node string)
	dfs = func(node string) {
		state[node] = stateVisiting
		stack = append(stack, node)

		neighbors := slices.Clone(graph[node])
		slices.Sort(neighbors)
		for _, next := range neighbors {
			switch state[next] {
			case stateUnvisited:
				dfs(next)
			case stateVisiting:
				idx := slices.Index(stack, next)
				if idx >= 0 {
					cycle := append(slices.Clone(stack[idx:]), next)
					key := strings.Join(cycle, "->")
					if _, dup := seenCycles[key]; !dup {
						seenCycles[key] = struct{}{}
						cycles = append(cycles, cycle)
					}
				}
			}
		}

		stack = stack[:len(stack)-1]
		state[node] = stateDone
	}

	for _, node := range nodes {
		if state[node] == stateUnvisited {
			dfs(node)
		}
	}
	return cycles
}
