package scrape

import (
	"errors"
	"os"
	posixpath "path"
	"path/filepath"
	"slices"
	"strings"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

type rollbackProtectedDir struct {
	path string
	id   string
}

func isCloudSourceType(sourceType models.SourceType) bool {
	return sourceType == models.SourceType115 ||
		sourceType == models.SourceTypeBaiduPan ||
		sourceType == models.SourceTypeOpenList
}

func isRollbackPathLike(value string) bool {
	return strings.Contains(value, "/") || strings.Contains(value, "\\")
}

func normalizeRollbackDirPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	return filepath.Clean(trimmed)
}

func normalizeScrapePath(sourceType models.SourceType, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if isCloudSourceType(sourceType) {
		slashed := strings.ReplaceAll(trimmed, "\\", "/")
		cleaned := posixpath.Clean(slashed)
		if cleaned == "." {
			return ""
		}
		if !strings.HasPrefix(cleaned, "/") {
			cleaned = "/" + cleaned
		}
		return cleaned
	}
	return filepath.Clean(trimmed)
}

func scrapePathDir(sourceType models.SourceType, raw string) string {
	norm := normalizeScrapePath(sourceType, raw)
	if norm == "" {
		return ""
	}
	if isCloudSourceType(sourceType) {
		return posixpath.Dir(norm)
	}
	return filepath.Dir(norm)
}

func scrapePathBase(sourceType models.SourceType, raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if isCloudSourceType(sourceType) {
		slashed := strings.ReplaceAll(trimmed, "\\", "/")
		return posixpath.Base(slashed)
	}
	return filepath.Base(trimmed)
}

func joinScrapePath(sourceType models.SourceType, baseDir string, elems ...string) string {
	dir := strings.TrimSpace(baseDir)
	if dir == "" {
		return ""
	}
	if isCloudSourceType(sourceType) {
		parts := make([]string, 0, 1+len(elems))
		parts = append(parts, strings.ReplaceAll(dir, "\\", "/"))
		for _, elem := range elems {
			e := strings.ReplaceAll(strings.TrimSpace(elem), "\\", "/")
			if e == "" {
				continue
			}
			parts = append(parts, e)
		}
		joined := posixpath.Join(parts...)
		if joined == "" || joined == "." {
			return ""
		}
		if !strings.HasPrefix(joined, "/") {
			joined = "/" + joined
		}
		return joined
	}
	parts := make([]string, 0, 1+len(elems))
	parts = append(parts, dir)
	for _, elem := range elems {
		e := strings.TrimSpace(elem)
		if e == "" {
			continue
		}
		parts = append(parts, filepath.FromSlash(e))
	}
	return filepath.Join(parts...)
}

func isPosixWithinDir(baseDir, fullPath string) bool {
	if baseDir == "" || fullPath == "" {
		return false
	}
	if baseDir == fullPath {
		return true
	}
	if baseDir == "/" {
		return strings.HasPrefix(fullPath, "/")
	}
	return strings.HasPrefix(fullPath, baseDir+"/")
}

func isRollbackPathProtected(candidatePath, protectedPath string) bool {
	candNorm := normalizeRollbackDirPath(candidatePath)
	protNorm := normalizeRollbackDirPath(protectedPath)
	if candNorm == "" || protNorm == "" {
		return false
	}
	if candNorm == protNorm {
		return true
	}
	return helpers.EnsureWithinDir(candNorm, protNorm) == nil
}

func isRollbackPathProtectedForSource(sourceType models.SourceType, candidatePath, protectedPath string) bool {
	if !isCloudSourceType(sourceType) {
		return isRollbackPathProtected(candidatePath, protectedPath)
	}
	candNorm := normalizeScrapePath(sourceType, candidatePath)
	protNorm := normalizeScrapePath(sourceType, protectedPath)
	if candNorm == "" || protNorm == "" {
		return false
	}
	return isPosixWithinDir(candNorm, protNorm)
}

func isRollbackProtectedDir(candidatePath, candidateID string, protected ...rollbackProtectedDir) bool {
	return isRollbackProtectedDirForSource(models.SourceTypeLocal, candidatePath, candidateID, protected...)
}

func isRollbackProtectedDirForSource(sourceType models.SourceType, candidatePath, candidateID string, protected ...rollbackProtectedDir) bool {
	candID := strings.TrimSpace(candidateID)
	candPath := strings.TrimSpace(candidatePath)
	if candPath == "" && isRollbackPathLike(candID) {
		candPath = candID
	}
	for _, item := range protected {
		protID := strings.TrimSpace(item.id)
		protPath := strings.TrimSpace(item.path)
		if protPath == "" && isRollbackPathLike(protID) {
			protPath = protID
		}
		if candID != "" && protID != "" {
			if candID == protID {
				return true
			}
			if isRollbackPathLike(candID) && isRollbackPathLike(protID) && isRollbackPathProtectedForSource(sourceType, candID, protID) {
				return true
			}
		}
		if isRollbackPathProtectedForSource(sourceType, candPath, protPath) {
			return true
		}
	}
	return false
}

func isSameRollbackDir(sourceType models.SourceType, pathA, idA, pathB, idB string) bool {
	idA = strings.TrimSpace(idA)
	idB = strings.TrimSpace(idB)
	if idA != "" && idB != "" {
		if idA == idB {
			return true
		}
		if isRollbackPathLike(idA) && isRollbackPathLike(idB) && normalizeScrapePath(sourceType, idA) == normalizeScrapePath(sourceType, idB) {
			return true
		}
	}
	normA := normalizeScrapePath(sourceType, pathA)
	normB := normalizeScrapePath(sourceType, pathB)
	return normA != "" && normB != "" && normA == normB
}

func isSameRollbackFile(sourceType models.SourceType, pathA, idA, pathB, idB string) bool {
	if sourceType == models.SourceType115 {
		if strings.TrimSpace(idA) != "" && strings.TrimSpace(idA) == strings.TrimSpace(idB) {
			return true
		}
	}
	normA := normalizeScrapePath(sourceType, pathA)
	normB := normalizeScrapePath(sourceType, pathB)
	return normA != "" && normB != "" && normA == normB
}

func resolveRollbackDestFilePath(sourceType models.SourceType, destDir, fileID, fileName string) string {
	if sourceType != models.SourceType115 && isRollbackPathLike(strings.TrimSpace(fileID)) {
		return normalizeScrapePath(sourceType, fileID)
	}
	name := strings.TrimSpace(fileName)
	if name == "" && sourceType != models.SourceType115 {
		name = strings.TrimSpace(fileID)
	}
	if name == "" || strings.TrimSpace(destDir) == "" {
		return ""
	}
	return joinRollbackPath(sourceType, destDir, name)
}

func appendCategoryProtectedDir(protected []rollbackProtectedDir, mediaFile *models.ScrapeMediaFile, categoryMap map[uint]string) []rollbackProtectedDir {
	if mediaFile == nil || !mediaFile.EnableCategory || strings.TrimSpace(mediaFile.CategoryName) == "" {
		return protected
	}
	catPath := joinScrapePath(mediaFile.SourceType, mediaFile.DestPath, mediaFile.CategoryName)
	catID := ""
	if mediaFile.ScrapePathCategoryId > 0 {
		if categoryMap != nil {
			catID = strings.TrimSpace(categoryMap[mediaFile.ScrapePathCategoryId])
		}
		if catID == "" && db.Db != nil && db.Db.Migrator().HasTable(&models.ScrapePathCategory{}) {
			var spc models.ScrapePathCategory
			if err := db.Db.Select("dest_dir_id").Where("id = ?", mediaFile.ScrapePathCategoryId).First(&spc).Error; err == nil {
				catID = strings.TrimSpace(spc.FileId)
			}
		}
	}
	if catID == "" && mediaFile.SourceType != models.SourceType115 {
		catID = catPath
	}
	if catPath == "" && catID == "" {
		return protected
	}
	return append(protected, rollbackProtectedDir{path: catPath, id: catID})
}

var rollbackSQLLikeEscaper = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")

func escapeRollbackSQLLike(raw string) string {
	return rollbackSQLLikeEscaper.Replace(raw)
}

func appendUniqueString(dst []string, val string) []string {
	if val == "" || slices.Contains(dst, val) {
		return dst
	}
	return append(dst, val)
}

type rollbackSQLPathFilter struct {
	caseInsensitive  bool
	matchAnyNonEmpty bool
	exactValues      []string
	likePatterns     []string
}

func (f *rollbackSQLPathFilter) addTarget(sourceType models.SourceType, rawTarget string) {
	if strings.TrimSpace(rawTarget) == "" {
		return
	}
	if isCloudSourceType(sourceType) {
		norm := normalizeScrapePath(sourceType, rawTarget)
		if norm == "" {
			return
		}
		if norm == "/" {
			f.matchAnyNonEmpty = true
			return
		}
		noLead := strings.TrimPrefix(norm, "/")
		for _, base := range appendUniqueString(appendUniqueString(nil, norm), noLead) {
			f.exactValues = appendUniqueString(f.exactValues, base)
			f.likePatterns = appendUniqueString(f.likePatterns, escapeRollbackSQLLike(base)+"/%")
		}
		return
	}

	f.caseInsensitive = true
	norm := normalizeRollbackDirPath(rawTarget)
	if norm == "" {
		return
	}
	if norm == "." {
		f.matchAnyNonEmpty = true
		return
	}
	// 与 SQLite qms_windows_path_key_v2 及 PostgreSQL LOWER(REPLACE(..., '\', '/')) 共用折叠键：
	// 统一反斜杠为正斜杠并执行全 Unicode 小写，覆盖单段路径、混合分隔符及非 ASCII 大小写不对称。
	folded := helpers.WindowsPathKey(norm)
	if folded == "" {
		return
	}
	if strings.HasSuffix(folded, "/") {
		f.likePatterns = appendUniqueString(f.likePatterns, escapeRollbackSQLLike(folded)+"%")
		return
	}
	f.exactValues = appendUniqueString(f.exactValues, folded)
	f.likePatterns = appendUniqueString(f.likePatterns, escapeRollbackSQLLike(folded)+"/%")
}

func (f *rollbackSQLPathFilter) isEmpty() bool {
	return !f.matchAnyNonEmpty && len(f.exactValues) == 0 && len(f.likePatterns) == 0
}

func (f *rollbackSQLPathFilter) equal(other *rollbackSQLPathFilter) bool {
	return f.caseInsensitive == other.caseInsensitive &&
		f.matchAnyNonEmpty == other.matchAnyNonEmpty &&
		slices.Equal(f.exactValues, other.exactValues) &&
		slices.Equal(f.likePatterns, other.likePatterns)
}

func (f *rollbackSQLPathFilter) buildColumnSQL(col string, isSQLite bool) (string, []any) {
	if f.isEmpty() {
		return "", nil
	}
	if f.matchAnyNonEmpty {
		return col + " <> ''", nil
	}
	var expr string
	var exprHasBackslashArg bool
	if f.caseInsensitive {
		if isSQLite {
			expr = "qms_windows_path_key_v2(" + col + ")"
		} else {
			expr = "LOWER(REPLACE(" + col + ", ?, '/'))"
			exprHasBackslashArg = true
		}
	} else {
		expr = "REPLACE(" + col + ", ?, '/')"
		exprHasBackslashArg = true
	}

	parts := make([]string, 0, 1+len(f.likePatterns))
	args := make([]any, 0, len(f.exactValues)+len(f.likePatterns)*2+1)
	if len(f.exactValues) == 1 {
		parts = append(parts, expr+" = ?")
		if exprHasBackslashArg {
			args = append(args, `\`)
		}
		args = append(args, f.exactValues[0])
	} else if len(f.exactValues) > 1 {
		placeholders := strings.Repeat("?, ", len(f.exactValues)-1) + "?"
		parts = append(parts, expr+" IN ("+placeholders+")")
		if exprHasBackslashArg {
			args = append(args, `\`)
		}
		for _, v := range f.exactValues {
			args = append(args, v)
		}
	}
	for _, pat := range f.likePatterns {
		parts = append(parts, expr+" LIKE ? ESCAPE '!'")
		if exprHasBackslashArg {
			args = append(args, `\`)
		}
		args = append(args, pat)
	}
	return "(" + col + " <> '' AND (" + strings.Join(parts, " OR ") + "))", args
}

func buildRollbackDirPairSQL(pathCol, idCol, candID string, pathFilter, idPathFilter *rollbackSQLPathFilter, isSQLite bool) (string, []any) {
	clauses := make([]string, 0, 3)
	args := make([]any, 0, 12)
	if !pathFilter.isEmpty() {
		sqlStr, sqlArgs := pathFilter.buildColumnSQL(pathCol, isSQLite)
		clauses = append(clauses, sqlStr)
		args = append(args, sqlArgs...)
	}
	candCoveredByIDFilter := candID != "" && !idPathFilter.caseInsensitive && slices.Contains(idPathFilter.exactValues, candID)
	if candID != "" && !candCoveredByIDFilter {
		clauses = append(clauses, idCol+" = ?")
		args = append(args, candID)
	}
	if !idPathFilter.isEmpty() {
		sqlStr, sqlArgs := idPathFilter.buildColumnSQL(idCol, isSQLite)
		if !pathFilter.isEmpty() && idPathFilter.equal(pathFilter) {
			clauses = append(clauses, "(("+pathCol+" IS NULL OR "+idCol+" <> "+pathCol+") AND "+sqlStr+")")
		} else {
			clauses = append(clauses, sqlStr)
		}
		args = append(args, sqlArgs...)
	}
	if len(clauses) == 0 {
		return "", nil
	}
	return "(" + strings.Join(clauses, " OR ") + ")", args
}

func buildRollbackIDColumnSQL(col, candID string, idPathFilter *rollbackSQLPathFilter, isSQLite bool) (string, []any) {
	clauses := make([]string, 0, 2)
	args := make([]any, 0, 10)
	candCoveredByIDFilter := candID != "" && !idPathFilter.caseInsensitive && slices.Contains(idPathFilter.exactValues, candID)
	if candID != "" && !candCoveredByIDFilter {
		clauses = append(clauses, col+" = ?")
		args = append(args, candID)
	}
	if !idPathFilter.isEmpty() {
		sqlStr, sqlArgs := idPathFilter.buildColumnSQL(col, isSQLite)
		clauses = append(clauses, sqlStr)
		args = append(args, sqlArgs...)
	}
	if len(clauses) == 0 {
		return "", nil
	}
	if len(clauses) == 1 && !idPathFilter.isEmpty() && candCoveredByIDFilter {
		return clauses[0], args
	}
	return "(" + col + " <> '' AND (" + strings.Join(clauses, " OR ") + "))", args
}

func isRollbackMissingTableErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such table") ||
		strings.Contains(msg, "42p01") ||
		(strings.Contains(msg, "relation") && strings.Contains(msg, "does not exist"))
}

// hasOtherRollbackDestDirRef 检查数据库中是否还有其他刮削记录（跨批次、跨 Media/MediaSeason）
// 引用同一目标目录或其子目录，防止回滚单条记录时递归误删共享目录。
// 路径候选先下推到 SQL 过滤，再由 Go 侧精确复核，仅在查询返回缺表错误时才回退检查 HasTable。
func hasOtherRollbackDestDirRef(mediaFile *models.ScrapeMediaFile, targetPath, targetID string) (bool, error) {
	candID := strings.TrimSpace(targetID)
	candPath := strings.TrimSpace(targetPath)
	if db.Db == nil || (candPath == "" && candID == "") {
		return false, nil
	}
	if candPath == "" && isRollbackPathLike(candID) {
		candPath = candID
	}

	sourceType := models.SourceTypeLocal
	var selfID uint
	if mediaFile != nil {
		sourceType = mediaFile.SourceType
		selfID = mediaFile.ID
	}

	var pathFilter, idPathFilter rollbackSQLPathFilter
	pathFilter.addTarget(sourceType, candPath)
	idPathFilter.addTarget(sourceType, candPath)
	if isRollbackPathLike(candID) {
		idPathFilter.addTarget(sourceType, candID)
	}
	if candID == "" && pathFilter.isEmpty() && idPathFilter.isEmpty() {
		return false, nil
	}

	buildExistsSQL := func(joinCond string) (string, []any) {
		sqlStr := "EXISTS (SELECT 1 FROM scrape_media_files AS smf WHERE " + joinCond
		args := make([]any, 0, 2)
		if selfID > 0 {
			sqlStr += " AND smf.id <> ?"
			args = append(args, selfID)
		}
		if sourceType != "" {
			sqlStr += " AND (smf.source_type = ? OR smf.source_type = '' OR smf.source_type IS NULL)"
			args = append(args, sourceType)
		}
		sqlStr += ")"
		return sqlStr, args
	}

	isSQLite := db.Db.Dialector != nil && db.Db.Dialector.Name() == "sqlite"

	type dirRefRow struct {
		Path   string
		PathId string
	}

	// 1. 检查 media 表（单部电影目录与电视剧根目录）
	mediaFilterSQL, mediaFilterArgs := buildRollbackDirPairSQL("m.path", "m.path_id", candID, &pathFilter, &idPathFilter, isSQLite)
	if mediaFilterSQL != "" {
		existsSQL, existsArgs := buildExistsSQL("smf.media_id = m.id")
		var mediaRefs []dirRefRow
		q := db.Db.Table("media AS m").
			Select("DISTINCT m.path, m.path_id").
			Where("m.id > 0").
			Where(mediaFilterSQL, mediaFilterArgs...).
			Where(existsSQL, existsArgs...)
		if err := q.Scan(&mediaRefs).Error; err != nil {
			if !isRollbackMissingTableErr(err) {
				return false, err
			}
			if !db.Db.Migrator().HasTable(&models.ScrapeMediaFile{}) {
				return false, nil
			}
			if db.Db.Migrator().HasTable(&models.Media{}) {
				return false, err
			}
			mediaRefs = nil
		}
		for _, ref := range mediaRefs {
			if isRollbackProtectedDirForSource(sourceType, targetPath, targetID, rollbackProtectedDir{path: ref.Path, id: ref.PathId}) {
				return true, nil
			}
		}
	}

	// 2. 检查 media_seasons 表（电视剧季目录）
	seasonFilterSQL, seasonFilterArgs := buildRollbackDirPairSQL("ms.path", "ms.path_id", candID, &pathFilter, &idPathFilter, isSQLite)
	if seasonFilterSQL != "" {
		existsSQL, existsArgs := buildExistsSQL("smf.media_season_id = ms.id")
		var seasonRefs []dirRefRow
		q := db.Db.Table("media_seasons AS ms").
			Select("DISTINCT ms.path, ms.path_id").
			Where("ms.id > 0").
			Where(seasonFilterSQL, seasonFilterArgs...).
			Where(existsSQL, existsArgs...)
		if err := q.Scan(&seasonRefs).Error; err != nil {
			if !isRollbackMissingTableErr(err) {
				return false, err
			}
			if !db.Db.Migrator().HasTable(&models.ScrapeMediaFile{}) {
				return false, nil
			}
			if db.Db.Migrator().HasTable(&models.MediaSeason{}) {
				return false, err
			}
			seasonRefs = nil
		}
		for _, ref := range seasonRefs {
			if isRollbackProtectedDirForSource(sourceType, targetPath, targetID, rollbackProtectedDir{path: ref.Path, id: ref.PathId}) {
				return true, nil
			}
		}
	}

	// 3. 检查 scrape_media_files 表自身记录的新目录 ID（兜底无 Media/MediaSeason 行场景）
	newPathSQL, newPathArgs := buildRollbackIDColumnSQL("new_path_id", candID, &idPathFilter, isSQLite)
	newSeasonSQL, newSeasonArgs := buildRollbackIDColumnSQL("new_season_path_id", candID, &idPathFilter, isSQLite)
	if newPathSQL != "" && newSeasonSQL != "" {
		type smfPathIDRow struct {
			NewPathId       string
			NewSeasonPathId string
		}
		smfFilterSQL := "(" + newPathSQL + " OR ((new_path_id IS NULL OR new_season_path_id <> new_path_id) AND " + newSeasonSQL + "))"
		smfFilterArgs := make([]any, 0, len(newPathArgs)+len(newSeasonArgs))
		smfFilterArgs = append(smfFilterArgs, newPathArgs...)
		smfFilterArgs = append(smfFilterArgs, newSeasonArgs...)

		var smfRefs []smfPathIDRow
		q := db.Db.Table("scrape_media_files").
			Select("DISTINCT new_path_id, new_season_path_id").
			Where(smfFilterSQL, smfFilterArgs...)
		if selfID > 0 {
			q = q.Where("id <> ?", selfID)
		}
		if sourceType != "" {
			q = q.Where("(source_type = ? OR source_type = '' OR source_type IS NULL)", sourceType)
		}
		if err := q.Scan(&smfRefs).Error; err != nil {
			if !isRollbackMissingTableErr(err) {
				return false, err
			}
			if !db.Db.Migrator().HasTable(&models.ScrapeMediaFile{}) {
				return false, nil
			}
			return false, err
		}
		for _, ref := range smfRefs {
			if isRollbackProtectedDirForSource(
				sourceType,
				targetPath,
				targetID,
				rollbackProtectedDir{id: ref.NewPathId},
				rollbackProtectedDir{id: ref.NewSeasonPathId},
			) {
				return true, nil
			}
		}
	}

	return false, nil
}

// safeDeleteRollbackDir 在执行递归 DeleteDir 前强制执行三层防护：
// 1) 受保护目录（含源/目标/分类目录及祖先）；
// 2) 跨批次数据库引用检查；
// 3) 实时目录内容检查（残留任意视频文件或子目录则跳过，非 NotExist 检查失败则 fail-closed 拒绝删除）。
func safeDeleteRollbackDir(
	rename renameImpl,
	mediaFile *models.ScrapeMediaFile,
	dirLabel string,
	dirPath string,
	dirID string,
	protected ...rollbackProtectedDir,
) error {
	if strings.TrimSpace(dirPath) == "" && strings.TrimSpace(dirID) == "" {
		return nil
	}
	sourceType := models.SourceTypeLocal
	if mediaFile != nil {
		sourceType = mediaFile.SourceType
	}
	if isRollbackProtectedDirForSource(sourceType, dirPath, dirID, protected...) {
		helpers.AppLogger.Warnf("跳过删除受保护的%s：path=%s，pathId=%s", dirLabel, dirPath, dirID)
		return nil
	}
	hasRef, err := hasOtherRollbackDestDirRef(mediaFile, dirPath, dirID)
	if err != nil {
		helpers.AppLogger.Errorf("检查%s的数据库引用失败，拒绝删除：path=%s，pathId=%s，错误类型=%T", dirLabel, dirPath, dirID, err)
		return err
	}
	if hasRef {
		helpers.AppLogger.Warnf("检测到其他刮削记录仍引用%s，跳过删除：path=%s，pathId=%s", dirLabel, dirPath, dirID)
		return nil
	}
	hasVideo, hasSubdir, err := rename.InspectDir(dirPath, dirID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		helpers.AppLogger.Errorf("检查%s实时内容失败，拒绝删除：path=%s，pathId=%s，错误类型=%T", dirLabel, dirPath, dirID, err)
		return err
	}
	if hasVideo || hasSubdir {
		helpers.AppLogger.Warnf("检测到%s仍包含其他视频或子目录，跳过删除：path=%s，pathId=%s，hasVideo=%v，hasSubdir=%v", dirLabel, dirPath, dirID, hasVideo, hasSubdir)
		return nil
	}
	if err := rename.DeleteDir(dirPath, dirID); err != nil && !errors.Is(err, os.ErrNotExist) {
		helpers.AppLogger.Errorf("删除%s失败：错误类型=%T", dirLabel, err)
		return err
	}
	return nil
}

// rollbackSubtitleTargetName 生成回滚后的字幕文件名，保留语言/特效等非前缀后缀
// （例如 Movie.zh.srt + Movie.en.srt -> targetBaseName.zh.srt + targetBaseName.en.srt），
// 仅在文件名未匹配旧/新视频前缀时回退为 targetBaseName + 扩展名。
func rollbackSubtitleTargetName(subFileName, oldBaseName, newVideoBaseName, targetBaseName string) string {
	baseSub := posixpath.Base(strings.ReplaceAll(strings.TrimSpace(subFileName), "\\", "/"))
	if baseSub == "" || baseSub == "." || baseSub == "/" {
		return targetBaseName
	}
	ext := filepath.Ext(baseSub)
	prefixes := [2]string{strings.TrimSpace(newVideoBaseName), strings.TrimSpace(oldBaseName)}
	if len(prefixes[1]) > len(prefixes[0]) {
		prefixes[0], prefixes[1] = prefixes[1], prefixes[0]
	}
	for _, prefix := range prefixes {
		if prefix == "" || !strings.HasPrefix(baseSub, prefix) {
			continue
		}
		suffix := strings.TrimPrefix(baseSub, prefix)
		if suffix != "" && (ext == "" || strings.HasSuffix(suffix, ext)) {
			return targetBaseName + suffix
		}
	}
	return targetBaseName + ext
}

func rollbackRenameIfNeeded(rename renameImpl, sourceType models.SourceType, fileID, currentName, targetName string) error {
	if fileID == "" || targetName == "" {
		return nil
	}
	if sourceType != models.SourceType115 {
		if scrapePathBase(sourceType, fileID) == targetName {
			return nil
		}
	} else if currentName != "" && scrapePathBase(sourceType, currentName) == targetName {
		return nil
	}
	return rename.Rename(fileID, targetName)
}

func joinRollbackPath(sourceType models.SourceType, dir, name string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	base := posixpath.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	if base == "" || base == "." || base == "/" {
		return ""
	}
	if isCloudSourceType(sourceType) {
		dir = strings.ReplaceAll(dir, "\\", "/")
		joined := posixpath.Join(dir, base)
		if joined == "" || joined == "." {
			return ""
		}
		if !strings.HasPrefix(joined, "/") {
			joined = "/" + joined
		}
		return joined
	}
	return filepath.Join(dir, base)
}

// resolveRollbackOrigSubtitleID 定位复制/链接模式回滚时源目录中应检查的原字幕标识，绝不返回目标目录 CID 或目标路径。
func resolveRollbackOrigSubtitleID(sourceType models.SourceType, targetDirID string, origSubs []*models.MediaMetaFiles, idx int, destSub *models.MediaMetaFiles) string {
	if idx >= 0 && idx < len(origSubs) && origSubs[idx] != nil {
		origSub := origSubs[idx]
		if sourceType == models.SourceType115 {
			return origSub.FileId
		}
		origName := origSub.FileName
		if origName == "" {
			origName = origSub.FileId
		}
		return joinRollbackPath(sourceType, targetDirID, origName)
	}
	if sourceType != models.SourceType115 && destSub != nil {
		destName := destSub.FileName
		if destName == "" {
			destName = destSub.FileId
		}
		return joinRollbackPath(sourceType, targetDirID, destName)
	}
	return ""
}
