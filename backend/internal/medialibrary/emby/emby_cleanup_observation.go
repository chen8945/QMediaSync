package emby

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

// embyDirectoryCandidate 记录目录角色的证据来源；同一目录多种来源并存时物理祖先优先。
type embyDirectoryCandidate struct {
	directory models.EmbyMediaDirectory
	kind      string
}

// EmbyDirectoryEvidenceCollector 在单个准备 worker 内复用本地目录账本。
// 不调用网盘；提交时会在事务内重新核对目录身份。
type EmbyDirectoryEvidenceCollector struct {
	roots      map[string]*embyLocalDirectoryView
	strmRoots  map[string][]models.SyncPath
	pathConfig *models.MediaServerConfig
}

// Enrich 保存可验证的季剧祖先、电影物理父目录或受管电影输出目录；缺少能力时保留原文件快照。
func (c *EmbyDirectoryEvidenceCollector) Enrich(ctx context.Context, kind models.MediaServerType, snapshot *EmbyItemSnapshot, ancestors []models.EmbyMediaDirectory) error {
	if err := kind.Validate(); err != nil {
		return err
	}
	snapshot.Item.MediaServerType = kind
	snapshot.MediaDirectories = nil
	snapshot.preparedSTRMReferences, snapshot.frozenSources = nil, nil
	for _, directory := range ancestors {
		if embyCandidateRelated(snapshot.Item, directory) && validEmbyMediaDirectory(directory) {
			directory.EvidenceKind = "emby_physical_ancestor"
			snapshot.MediaDirectories = append(snapshot.MediaDirectories, directory)
		}
	}
	if db.Db == nil {
		return nil
	}
	if err := c.loadPathConfig(ctx, kind); err != nil {
		return err
	}

	snapshot.pathConfig = c.pathConfig
	unresolvedManaged, err := c.RecoverJellyfinSTRMSources(ctx, snapshot)
	if err != nil {
		return err
	}
	if unresolvedManaged {
		return errors.New("Jellyfin 受管 STRM 来源未能核验，保留已有条目")
	}
	files, err := resolveEmbySnapshotFiles(db.Db.WithContext(ctx), *snapshot)
	if err != nil {
		return err
	}
	if err := c.prepareSTRMReferences(ctx, snapshot, files); err != nil {
		return err
	}
	snapshot.DirectoryScopes = nil
	snapshot.cleanupFiles = files
	contexts := files
	if len(snapshot.MediaDirectories) > 0 {
		mapped, err := embyMappedDirectoryContexts(db.Db.WithContext(ctx), *snapshot, files)
		if err != nil {
			return err
		}
		contexts = append(append([]models.EmbyFrozenFile(nil), files...), mapped...)
	}
	keys := map[string]bool{}
	for _, file := range contexts {
		if file.Reason != "" || file.SourceType != models.SourceType115 && file.SourceType != models.SourceTypeBaiduPan {
			continue
		}
		candidates := make([]embyDirectoryCandidate, 0, len(ancestors)+1)
		for _, ancestor := range ancestors {
			candidates = append(candidates, embyDirectoryCandidate{directory: ancestor, kind: "emby_physical_ancestor"})
		}
		// Jellyfin 的电影树会省略真实电影文件夹；受管文件的映射及稳定根链补证物理目录。
		if kind == models.MediaServerJellyfin && snapshot.Item.Type == "Movie" && file.SyncFileID != 0 && file.Reference.Reason == "" {
			movie := models.EmbyMediaDirectory{ItemID: snapshot.Item.ItemId, MediaType: "Movie", LocalPath: filepath.Dir(file.LocalFilePath), EvidenceKind: "jellyfin_managed_movie"}
			if validEmbyObservedLocalDirectory(file, movie.LocalPath) {
				snapshot.MediaDirectories = append(snapshot.MediaDirectories, movie)
				candidates = append(candidates, embyDirectoryCandidate{directory: movie, kind: movie.EvidenceKind})
			}
		}
		if snapshot.Item.Type == "Movie" && file.SyncFileID != 0 {
			movie, err := embyScrapedMovieDirectory(ctx, file, snapshot.Item.ItemId)
			if err != nil {
				return err
			}
			if movie != nil {
				movie.EvidenceKind = "qms_scrape_output"
				snapshot.MediaDirectories = append(snapshot.MediaDirectories, *movie)
				candidates = append(candidates, embyDirectoryCandidate{directory: *movie, kind: "qms_scrape_output"})
			}
		}
		if len(candidates) == 0 {
			continue
		}
		nodes, err := c.directoryChain(ctx, *snapshot, file)
		if err != nil {
			return err
		}
		for _, candidate := range candidates {
			directory := candidate.directory
			if candidate.kind == "emby_physical_ancestor" {
				var valid bool
				directory.LocalPath, valid = embyManagedMediaDirectory(file, directory.LocalPath)
				if !valid {
					continue
				}
			}
			if !embyCandidateRelated(snapshot.Item, directory) || !validEmbyObservedLocalDirectory(file, directory.LocalPath) {
				continue
			}
			rel, err := filepath.Rel(file.LocalRoot, directory.LocalPath)
			if err != nil {
				continue
			}
			remote, ok := models.EmbyRemoteDirectory(path.Join(file.RemoteRoot, filepath.ToSlash(rel)))
			if !ok || models.EmbyRemoteDirectoriesMatch(file.SourceType, remote, file.RemoteRoot) {
				continue
			}
			for i, node := range nodes {
				if i == 0 || node.Path != remote {
					continue
				}
				root := models.EmbyFrozenFile{
					SyncPathID: file.SyncPathID, SourceType: file.SourceType, AccountID: file.AccountID,
					AccountIdentity: file.AccountIdentity, LocalRoot: file.LocalRoot, RemoteRoot: file.RemoteRoot,
					RootFileID: file.RootFileID, FileID: node.FileID, ParentID: node.ParentID,
					Reference: file.Reference, SourceID: file.SourceID,
					FileName: path.Base(remote), Path: path.Dir(remote), LocalFilePath: directory.LocalPath,
				}
				scope := models.EmbyDirectoryScope{Root: root, MediaType: directory.MediaType, ItemID: directory.ItemID, SeasonNumber: directory.SeasonNumber,
					LocalPath: directory.LocalPath, EvidenceKind: candidate.kind, Ancestors: append([]models.EmbyDirectoryAncestor(nil), nodes[:i]...)}
				if !validEmbyDirectoryScope(scope) {
					continue
				}
				key := EmbyDirectoryScopeKey(scope)
				if !keys[key] {
					keys[key] = true
					snapshot.DirectoryScopes = append(snapshot.DirectoryScopes, scope)
				}
			}
		}
	}
	slices.SortFunc(snapshot.DirectoryScopes, func(a, b models.EmbyDirectoryScope) int {
		return strings.Compare(EmbyDirectoryScopeKey(a), EmbyDirectoryScopeKey(b))
	})
	return nil
}

func (c *EmbyDirectoryEvidenceCollector) loadPathConfig(ctx context.Context, kind models.MediaServerType) error {
	if c.pathConfig == nil || c.pathConfig.MediaServerType != kind {
		config, err := models.ReadMediaLibraryConfigTx(db.Db.WithContext(ctx), kind)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if config == nil {
			config = &models.MediaServerConfig{MediaServerType: kind}
		}
		c.pathConfig = config
	}
	return nil
}

func validEmbyObservedLocalDirectory(file models.EmbyFrozenFile, directory string) bool {
	return filepath.IsAbs(directory) && filepath.Clean(directory) == directory &&
		models.EmbyPathWithin(file.LocalRoot, directory) && directory != file.LocalRoot &&
		models.EmbyPathWithin(directory, file.LocalFilePath) && directory != file.LocalFilePath
}

func embyCandidateRelated(item models.EmbyMediaItem, candidate models.EmbyMediaDirectory) bool {
	switch candidate.MediaType {
	case "Movie":
		return item.Type == "Movie" && candidate.ItemID == item.ItemId
	case "Season":
		return (item.Type == "Episode" || item.Type == "Video") && candidate.ItemID == item.SeasonId
	case "Series":
		return (item.Type == "Episode" || item.Type == "Video") && candidate.ItemID == item.SeriesId
	default:
		return false
	}
}

func embyScrapedMovieDirectory(ctx context.Context, file models.EmbyFrozenFile, itemID string) (*models.EmbyMediaDirectory, error) {
	// 只有成功整理后的输出记录能证明 Movie 容器；tmdb 相同、dirname 或孤立视频都不够。
	var outputs []models.Media
	if err := db.Db.WithContext(ctx).Table("media AS m").Select("m.*").
		Joins("JOIN scrape_paths AS p ON p.id = m.scrape_path_id").
		Where("p.source_type = ? AND p.account_id = ? AND m.media_type = ? AND m.status = ? AND m.video_file_id = ?", file.SourceType, file.AccountID, models.MediaTypeMovie, models.MediaStatusRenamed, file.FileID).
		Find(&outputs).Error; err != nil {
		return nil, err
	}
	var candidate *models.EmbyMediaDirectory
	for _, output := range outputs {
		// 百度的文件和父目录 ID 是路径；旧刮削 fsid 不能为同路径新文件证明目录归属。
		if file.SourceType == models.SourceTypeBaiduPan && (output.VideoPickCode == "" || output.VideoPickCode != file.PickCode) {
			continue
		}
		if output.PathId == "" || output.PathId != file.ParentID || !models.EmbyRemoteDirectoriesMatch(file.SourceType, output.Path, file.Path) || output.VideoFileName != file.FileName {
			continue
		}
		local := filepath.Dir(file.LocalFilePath)
		if candidate != nil && candidate.LocalPath != local {
			return nil, ErrEmbyIdentityAmbiguous
		}
		candidate = &models.EmbyMediaDirectory{ItemID: itemID, MediaType: "Movie", LocalPath: local}
	}
	return candidate, nil
}

func freezeEmbyScopedMetadata(tx *gorm.DB, snapshot EmbyItemSnapshot, scopes []models.EmbyDirectoryScope) ([]models.EmbyScopedFile, error) {
	files := []models.EmbyScopedFile{}
	if snapshot.Item.SeasonId == "" || snapshot.Item.ParentIndexNumber < 0 {
		return files, nil
	}
	for _, season := range scopes {
		if season.MediaType != "Season" || season.ItemID != snapshot.Item.SeasonId || season.SeasonNumber == nil || *season.SeasonNumber != snapshot.Item.ParentIndexNumber {
			continue
		}
		for _, series := range scopes {
			if series.MediaType != "Series" || series.ItemID != snapshot.Item.SeriesId || !models.EmbyPathWithin(series.LocalPath, season.LocalPath) || series.Root.SourceType != season.Root.SourceType || series.Root.AccountID != season.Root.AccountID {
				continue
			}
			name := fmt.Sprintf("season%02d-poster.jpg", snapshot.Item.ParentIndexNumber)
			candidates, err := embyApplyFileCandidates(tx, "scoped-meta:"+models.EmbyJSON([]any{series.Root.SourceType, series.Root.AccountID, path.Join(series.Root.Path, series.Root.FileName), name}), tx.Where("source_type = ? AND account_id = ? AND remote_dir_path IN ? AND file_name = ? AND is_meta = ? AND is_video = ?", series.Root.SourceType, series.Root.AccountID, embyDirectoryPathRepresentations(path.Join(series.Root.Path, series.Root.FileName)), name, true, false).Order("id"))
			if err != nil {
				return nil, err
			}
			for _, candidate := range candidates {
				parentMatches := candidate.ParentId == series.Root.FileID
				if series.Root.SourceType == models.SourceTypeBaiduPan {
					parentMatches = models.EmbyRemoteDirectoriesMatch(series.Root.SourceType, candidate.ParentId, path.Join(series.Root.Path, series.Root.FileName))
				}
				if !models.EmbyRemoteDirectoriesMatch(series.Root.SourceType, candidate.RemoteDirPath, path.Join(series.Root.Path, series.Root.FileName)) || !parentMatches || !embyLocalFilePathsMatch(candidate.LocalFilePath, filepath.Join(series.LocalPath, name)) {
					continue
				}
				frozen, err := freezeEmbyFile(tx, candidate, "", candidate.LocalFilePath)
				if err != nil {
					return nil, err
				}
				if frozen.Reason == "" {
					files = append(files, models.EmbyScopedFile{File: frozen, ScopeType: "Season", ScopeItemID: season.ItemID, ScopeDirectoryKey: EmbyDirectoryScopeKey(season)})
				}
			}
		}
	}
	return files, nil
}
