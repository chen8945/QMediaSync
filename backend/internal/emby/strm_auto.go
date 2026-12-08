package emby

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"gorm.io/gorm"

	"qmediasync/internal/db"
	"qmediasync/internal/models"
)

const (
	embyAutoSTRMMaxCandidates = models.EmbyAutoSTRMMaxCandidates
	embyAutoSTRMMaxDepth      = models.EmbyAutoSTRMMaxDepth
	embyAutoSTRMMaxBytes      = models.EmbyAutoSTRMMaxBytes
)

// PrepareSTRMReferences 在快照准备阶段定位受管 STRM 本地文件并冻结本次观察结果。
func PrepareSTRMReferences(ctx context.Context, collector *models.EmbyDirectoryEvidenceCollector, snapshot *models.EmbyItemSnapshot, files []models.EmbyFrozenFile) error {
	snapshot.SetPreparedSTRMReferences(nil)
	if len(files) == len(snapshot.Sources) {
		return nil
	}
	sources, err := models.FreezeEmbySnapshotSources(db.Db.WithContext(ctx), *snapshot, files)
	if err != nil {
		return err
	}
	var preparedRefs map[int]models.EmbyPreparedSTRMReference
	for i := range sources {
		source := &sources[i]
		if source.SyncFileID != 0 || source.Reference.LocalRoot != "" || source.Reference.Reason != "" ||
			source.AccountID == 0 || source.AccountIdentity == "" || source.ObjectID == "" {
			continue
		}
		prepared, err := locateSTRMReference(ctx, collector, snapshot.Item.Path, *source)
		if err != nil {
			return err
		}
		if preparedRefs == nil {
			preparedRefs = map[int]models.EmbyPreparedSTRMReference{}
		}
		preparedRefs[i] = prepared
		source.Reference = prepared.Reference
	}
	snapshot.SetPreparedSTRMReferences(preparedRefs)
	snapshot.SetFrozenSources(sources)
	return nil
}

func locateSTRMReference(ctx context.Context, collector *models.EmbyDirectoryEvidenceCollector, embyPath string, source models.EmbySnapshotSource) (models.EmbyPreparedSTRMReference, error) {
	source.Reference = models.EmbySTRMReference{}
	prepared := models.EmbyPreparedSTRMReference{
		Source:    source,
		Reference: models.EmbySTRMReference{EmbyPath: models.SanitizeEmbyEvidencePath(embyPath)},
	}
	normalized, windows, err := models.NormalizeEmbyMappingPath(embyPath)
	if err != nil || !strings.EqualFold(filepath.Ext(normalized), ".strm") {
		return prepared, nil
	}
	parts := strings.Split(normalized, "/")
	first := 1
	if windows && strings.HasPrefix(normalized, "//") {
		first = 4 // UNC 的服务器和共享目录属于前缀，不能成为根下候选。
	}
	if len(parts) <= first || len(parts)-first > embyAutoSTRMMaxDepth {
		return prepared, nil
	}
	key := models.EmbyDigest([]any{source.SourceType, source.AccountID, source.AccountIdentity})
	roots, found := collector.CachedSTRMRoots(key)
	if !found {
		if err := db.Db.WithContext(ctx).Where("source_type = ? AND account_id = ?", source.SourceType, source.AccountID).
			Order("id").Limit(embyAutoSTRMMaxCandidates + 1).Find(&roots).Error; err != nil {
			return prepared, err
		}
		collector.SetCachedSTRMRoots(key, roots)
	}
	// shortcut: 仅探测已知根与路径后缀的有限组合；更复杂的外部目录需先明确根，不能退化为全盘扫描。
	if len(roots) > embyAutoSTRMMaxCandidates/(len(parts)-first) {
		prepared.Reference.Reason = "strm_candidate_limit"
		return prepared, nil
	}
	unreadable := false
	for _, root := range roots {
		for start := first; start < len(parts); start++ {
			if err := ctx.Err(); err != nil {
				return prepared, err
			}
			local := filepath.Join(root.GetFullLocalPath(), filepath.FromSlash(strings.Join(parts[start:], "/")))
			reference := models.EmbyAutoSTRMReference(embyPath, local, root, source.AccountIdentity)
			if reference.AutoSyncPathID == 0 {
				continue
			}
			content, observation, err := ReadEmbyAutoSTRM(reference)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				unreadable = true
				continue
			}
			if !embySTRMContentMatchesSource(content, source) {
				continue
			}
			if prepared.Reference.LocalPath != "" && prepared.Reference.LocalPath != local {
				prepared.Reference = models.EmbySTRMReference{EmbyPath: prepared.Reference.EmbyPath, Reason: "ambiguous_strm_path"}
				return prepared, nil
			}
			if prepared.Reference.LocalRoot == "" || len(reference.LocalRoot) > len(prepared.Reference.LocalRoot) {
				prepared.Reference, prepared.Observation = reference, observation
			}
		}
	}
	if unreadable {
		prepared.Reference = models.EmbySTRMReference{EmbyPath: prepared.Reference.EmbyPath, Reason: "strm_candidate_unreadable"}
	}
	return prepared, nil
}

// embySTRMContentMatchesSource 复用原来源已确认的账号及路由，不以文件名、路径尾段或任意 URL 的同码建立身份。
func embySTRMContentMatchesSource(content string, source models.EmbySnapshotSource) bool {
	content = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(content), "\ufeff"))
	original, _, ok := models.EmbySourceURL(source.Path)
	if !ok {
		return false
	}
	candidate, _, ok := models.EmbySourceURL(content)
	if !ok || original.Scheme != candidate.Scheme || !strings.EqualFold(original.Host, candidate.Host) {
		return false
	}
	if source.SourceType == models.SourceTypeOpenList {
		return source.ObjectKind == "openlist_path" && original.Path == candidate.Path
	}
	origin := original.Scheme + "://" + original.Host
	bases := []string{origin}
	for _, marker := range []string{"/115/", "/baidupan/"} {
		if index := strings.LastIndex(original.Path, marker); index > 0 {
			bases = append(bases, origin+original.Path[:index])
		}
	}
	wantType, wantUser, wantObject, known := models.EmbySourceLookupIdentity(source, bases)
	gotType, gotUser, gotObject, matched := models.EmbySourceLookupIdentity(models.EmbySnapshotSource{Path: content}, bases)
	return known && matched && wantType == source.SourceType && wantObject == source.ObjectID &&
		wantType == gotType && wantUser == gotUser && wantObject == gotObject
}

// ReadEmbyAutoSTRM 在防符号链接逃逸和防 TOCTOU 边界下读取受管本地 STRM 文件并返回观察指纹。
func ReadEmbyAutoSTRM(reference models.EmbySTRMReference) (string, models.EmbySTRMObservation, error) {
	invalid := func() (string, models.EmbySTRMObservation, error) {
		return "", models.EmbySTRMObservation{}, models.ErrEmbyDeleteUnverified
	}
	if _, ok := models.InferEmbyPathMapping(reference.EmbyPath, reference.LocalRoot, reference.LocalPath); !ok ||
		!strings.EqualFold(filepath.Ext(reference.LocalPath), ".strm") {
		return invalid()
	}
	rootBefore, err := os.Lstat(reference.LocalRoot)
	if err != nil {
		return invalid()
	}
	if !rootBefore.IsDir() {
		return invalid()
	}
	root, err := os.OpenRoot(reference.LocalRoot)
	if err != nil {
		return invalid()
	}
	defer root.Close()
	rootInfo, err := root.Stat(".")
	if err != nil || !os.SameFile(rootBefore, rootInfo) {
		return invalid()
	}
	relative, _ := filepath.Rel(reference.LocalRoot, reference.LocalPath)
	current := "."
	var before os.FileInfo
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		before, err = root.Lstat(current)
		if err != nil {
			return "", models.EmbySTRMObservation{}, err
		}
		if before.Mode()&os.ModeSymlink != 0 {
			return invalid()
		}
	}
	if before == nil || !before.Mode().IsRegular() || before.Size() > embyAutoSTRMMaxBytes {
		return invalid()
	}
	file, err := root.Open(relative)
	if err != nil {
		return "", models.EmbySTRMObservation{}, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !sameEmbySTRMFile(before, opened) {
		return invalid()
	}
	content, err := io.ReadAll(io.LimitReader(file, embyAutoSTRMMaxBytes+1))
	if err != nil {
		return "", models.EmbySTRMObservation{}, err
	}
	after, err := root.Lstat(relative)
	if err != nil || len(content) > embyAutoSTRMMaxBytes || !sameEmbySTRMFile(before, after) {
		return invalid()
	}
	rootAfter, err := os.Lstat(reference.LocalRoot)
	if err != nil || !os.SameFile(rootInfo, rootAfter) {
		return invalid()
	}
	return string(content), models.EmbySTRMObservation{
		Digest:   models.EmbyDigest(string(content)),
		FileInfo: after,
		RootInfo: rootInfo,
	}, nil
}

func sameEmbySTRMFile(left, right os.FileInfo) bool {
	return left != nil && right != nil && left.Mode().IsRegular() && right.Mode().IsRegular() &&
		os.SameFile(left, right) && left.Size() == right.Size() && left.ModTime().Equal(right.ModTime())
}

// ValidatePreparedSTRMReference 在提交事务内再次核对本地 STRM 文件未发生篡改或替换。
func ValidatePreparedSTRMReference(tx *gorm.DB, config *models.MediaServerConfig, source models.EmbySnapshotSource, prepared models.EmbyPreparedSTRMReference) error {
	source.Reference = models.EmbySTRMReference{}
	if source != prepared.Source {
		return models.ErrEmbySnapshotStale
	}
	reference := prepared.Reference
	explicit := models.ResolveEmbySTRMReference(config, reference.EmbyPath)
	if explicit.LocalRoot != "" || explicit.Reason != "" {
		return models.ErrEmbySnapshotStale
	}
	if reference.AutoSyncPathID == 0 {
		return nil
	}
	root, rootErr := models.LoadEmbyApplyRoot(tx, reference.AutoSyncPathID)
	if err := rootErr; err != nil {
		return err
	}
	if root.SourceType != source.SourceType || root.AccountId != source.AccountID {
		return models.ErrEmbySnapshotStale
	}
	if err := models.ValidateEmbyAutoSTRMReference(config, reference, root, source.AccountIdentity); err != nil {
		return err
	}
	_, observation, err := ReadEmbyAutoSTRM(reference)
	if err != nil || observation.Digest != prepared.Observation.Digest ||
		!sameEmbySTRMFile(observation.FileInfo, prepared.Observation.FileInfo) ||
		!os.SameFile(observation.RootInfo, prepared.Observation.RootInfo) {
		return models.ErrEmbySnapshotStale
	}
	return nil
}

// RecoverJellyfinSTRMSources 补回误报的受管 STRM；返回是否有已知受管来源未能核验。
func RecoverJellyfinSTRMSources(ctx context.Context, collector *models.EmbyDirectoryEvidenceCollector, snapshot *models.EmbyItemSnapshot) (unresolvedManaged bool, err error) {
	if snapshot.Item.MediaServerType != models.MediaServerJellyfin || !strings.EqualFold(filepath.Ext(snapshot.Item.Path), ".strm") {
		return false, nil
	}
	for i, original := range snapshot.Sources {
		if original.ItemID != "" && original.ItemID != snapshot.Item.ItemId || !strings.EqualFold(filepath.Ext(original.Path), ".strm") || strings.Contains(original.Path, "://") {
			continue
		}
		pathConfig, err := collector.LoadPathConfig(ctx, models.MediaServerJellyfin)
		if err != nil {
			return false, err
		}
		explicit := models.ResolveEmbySTRMReference(pathConfig, snapshot.Item.Path)
		if explicit.Reason != "" {
			continue
		}
		directLocal := explicit.LocalPath
		if directLocal == "" {
			directLocal = snapshot.Item.Path
		}
		var candidates []models.SyncFile
		directPaths := models.EmbyLocalFilePathRepresentations(directLocal)
		query := db.Db.WithContext(ctx).Where("local_file_path = ? AND is_video = ?", directLocal, true)
		if len(directPaths) > 1 {
			query = db.Db.WithContext(ctx).Where("local_file_path IN ? AND is_video = ?", directPaths, true)
		}
		if err := query.Find(&candidates).Error; err != nil {
			return false, err
		}
		directMatch := len(candidates) > 0 || explicit.LocalPath != ""
		var roots []models.SyncPath
		locals := []string{}
		if directMatch {
			locals = append(locals, directLocal)
		} else {
			var found bool
			roots, found = collector.CachedSTRMRoots("managed-strm-fallback")
			if !found {
				if err := db.Db.WithContext(ctx).Order("id").Limit(embyAutoSTRMMaxCandidates + 1).Find(&roots).Error; err != nil {
					return false, err
				}
				collector.SetCachedSTRMRoots("managed-strm-fallback", roots)
			}
			if len(roots) > embyAutoSTRMMaxCandidates {
				continue
			}
			normalized, _, err := models.NormalizeEmbyMappingPath(snapshot.Item.Path)
			if err != nil {
				continue
			}
			parts := strings.Split(normalized, "/")
			if len(parts) > embyAutoSTRMMaxDepth {
				continue
			}
			for _, root := range roots {
				for start := 1; start < len(parts); start++ {
					locals = append(locals, filepath.Join(root.GetFullLocalPath(), filepath.FromSlash(strings.Join(parts[start:], "/"))))
				}
			}
		}
		if len(locals) == 0 || len(locals) > embyAutoSTRMMaxCandidates {
			continue
		}
		if !directMatch {
			localPaths := locals
			if runtime.GOOS == "windows" {
				localPaths = []string{}
				for _, local := range locals {
					for _, candidate := range models.EmbyLocalFilePathRepresentations(local) {
						if !slices.Contains(localPaths, candidate) {
							localPaths = append(localPaths, candidate)
						}
					}
				}
			}
			if err := db.Db.WithContext(ctx).Where("local_file_path IN ? AND is_video = ?", localPaths, true).Find(&candidates).Error; err != nil {
				return false, err
			}
		}
		if directMatch && len(candidates) > 0 {
			rootIDs := make([]uint, 0, len(candidates))
			for _, file := range candidates {
				rootIDs = append(rootIDs, file.SyncPathId)
			}
			if err := db.Db.WithContext(ctx).Where("id IN ?", rootIDs).Find(&roots).Error; err != nil {
				return false, err
			}
		}
		var recovered *models.EmbySnapshotSource
		knownManaged := false
		for _, file := range candidates {
			rootIndex := slices.IndexFunc(roots, func(root models.SyncPath) bool {
				return root.ID == file.SyncPathId && root.AccountId == file.AccountId && root.SourceType == file.SourceType
			})
			if rootIndex < 0 || explicit.LocalPath != "" && !models.EmbyLocalFilePathsMatch(explicit.LocalPath, file.LocalFilePath) {
				continue
			}
			var account models.Account
			if err := db.Db.WithContext(ctx).First(&account, file.AccountId).Error; err != nil {
				return false, err
			}
			if account.SourceType != file.SourceType {
				continue
			}
			knownManaged = true
			reference := models.EmbyAutoSTRMReference(snapshot.Item.Path, file.LocalFilePath, roots[rootIndex], models.EmbyAccountIdentity(account))
			content, _, err := ReadEmbyAutoSTRM(reference)
			if err != nil {
				continue
			}
			content = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(content), "\ufeff"))
			candidate := models.EmbySnapshotSource{ID: original.ID, ItemID: original.ItemID, Path: content}
			sourceType, userID, code, known := models.EmbySourceAccountHint(candidate)
			if !known || sourceType != file.SourceType || userID != account.UserId || code != models.SyncFileLookupKey(file) {
				continue
			}
			candidate.PickCode = code
			if recovered != nil && (recovered.Path != candidate.Path || recovered.PickCode != candidate.PickCode) {
				return false, models.ErrEmbyIdentityAmbiguous
			}
			recovered = &candidate
		}
		if recovered == nil && knownManaged {
			unresolvedManaged = true
		}
		if recovered != nil {
			snapshot.Sources[i] = *recovered
			if snapshot.Item.MediaSourcePath == original.Path {
				snapshot.Item.MediaSourcePath, snapshot.Item.PickCode = recovered.Path, recovered.PickCode
			}
		}
	}
	return unresolvedManaged, nil
}
