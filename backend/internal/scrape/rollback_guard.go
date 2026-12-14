package scrape

import (
	"errors"
	"os"
	posixpath "path"
	"path/filepath"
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

// hasOtherRollbackDestDirRef 检查数据库中是否还有其他刮削记录（跨批次、跨 Media/MediaSeason）
// 引用同一目标目录或其子目录，防止回滚单条记录时递归误删共享目录。
func hasOtherRollbackDestDirRef(mediaFile *models.ScrapeMediaFile, targetPath, targetID string) (bool, error) {
	if db.Db == nil || !db.Db.Migrator().HasTable(&models.ScrapeMediaFile{}) || (strings.TrimSpace(targetPath) == "" && strings.TrimSpace(targetID) == "") {
		return false, nil
	}
	sourceType := models.SourceTypeLocal
	var selfID uint
	if mediaFile != nil {
		sourceType = mediaFile.SourceType
		selfID = mediaFile.ID
	}

	type dirRefRow struct {
		Path   string
		PathId string
	}

	if db.Db.Migrator().HasTable(&models.Media{}) {
		var mediaRefs []dirRefRow
		q := db.Db.Table("scrape_media_files AS smf").
			Select("DISTINCT m.path, m.path_id").
			Joins("JOIN media AS m ON m.id = smf.media_id").
			Where("smf.media_id > 0")
		if selfID > 0 {
			q = q.Where("smf.id <> ?", selfID)
		}
		if sourceType != "" {
			q = q.Where("(smf.source_type = ? OR smf.source_type = '' OR smf.source_type IS NULL)", sourceType)
		}
		if err := q.Scan(&mediaRefs).Error; err != nil {
			return false, err
		}
		for _, ref := range mediaRefs {
			if isRollbackProtectedDirForSource(sourceType, targetPath, targetID, rollbackProtectedDir{path: ref.Path, id: ref.PathId}) {
				return true, nil
			}
		}
	}

	if db.Db.Migrator().HasTable(&models.MediaSeason{}) {
		var seasonRefs []dirRefRow
		q := db.Db.Table("scrape_media_files AS smf").
			Select("DISTINCT ms.path, ms.path_id").
			Joins("JOIN media_seasons AS ms ON ms.id = smf.media_season_id").
			Where("smf.media_season_id > 0")
		if selfID > 0 {
			q = q.Where("smf.id <> ?", selfID)
		}
		if sourceType != "" {
			q = q.Where("(smf.source_type = ? OR smf.source_type = '' OR smf.source_type IS NULL)", sourceType)
		}
		if err := q.Scan(&seasonRefs).Error; err != nil {
			return false, err
		}
		for _, ref := range seasonRefs {
			if isRollbackProtectedDirForSource(sourceType, targetPath, targetID, rollbackProtectedDir{path: ref.Path, id: ref.PathId}) {
				return true, nil
			}
		}
	}

	type smfPathIDRow struct {
		NewPathId       string
		NewSeasonPathId string
	}
	var smfRefs []smfPathIDRow
	q := db.Db.Table("scrape_media_files").
		Select("DISTINCT new_path_id, new_season_path_id").
		Where("(new_path_id <> '' OR new_season_path_id <> '')")
	if selfID > 0 {
		q = q.Where("id <> ?", selfID)
	}
	if sourceType != "" {
		q = q.Where("(source_type = ? OR source_type = '' OR source_type IS NULL)", sourceType)
	}
	if err := q.Scan(&smfRefs).Error; err != nil {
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
