package syncstrm

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
	v115open "qmediasync/internal/v115/openapi"

	"gorm.io/gorm"
)

var read115RootByPath = func(ctx context.Context, client *v115open.OpenClient, remote string) (*v115open.FileDetail, error) {
	return client.GetFsDetailByPath(ctx, remote)
}
var read115RootByID = func(ctx context.Context, client *v115open.OpenClient, id string) (*v115open.FileDetail, error) {
	return client.GetFsDetailByCid(ctx, id)
}

func detail115RootParts(detail *SyncFileCache) []v115open.FileDetailPath {
	return append(slices.Clone(detail.Paths), v115open.FileDetailPath{FileId: detail.FileId, Name: detail.FileName})
}

func (d *open115Driver) prepareRoot(ctx context.Context, remote, id string, expected []v115open.FileDetailPath) (*SyncFileCache, error) {
	if id == "0" && (remote == "/" || remote == "." || remote == "") {
		return &SyncFileCache{FileId: "0", FileType: v115open.TypeDir, SourceType: models.SourceType115}, nil
	}
	var detail *v115open.FileDetail
	var err error
	if len(expected) > 0 {
		detail, err = read115RootByID(ctx, d.client, id)
		if err == nil && detail != nil && detail.FileCategory == v115open.TypeDir {
			file := d.fileDetailCache(detail)
			if models.Same115RootNames(expected, detail115RootParts(file)) {
				return file, nil
			}
		}
		if err != nil && !v115open.IsAlreadyDeleted(err) {
			return nil, err
		}
		return d.findRootByComponents(ctx, expected)
	}
	detail, err = read115RootByPath(ctx, d.client, remote)
	if isFatalSyncError(err) {
		return nil, err
	}
	if id != "" && id != "0" && (err != nil || detail == nil || detail.FileId != id) {
		old, oldErr := read115RootByID(ctx, d.client, id)
		if oldErr == nil && old != nil && old.FileCategory == v115open.TypeDir {
			file := d.fileDetailCache(old)
			parts := detail115RootParts(file)
			if has115RootSeparators(parts) && normalizeStrmRemotePath(models.Raw115RootPath(parts)) == normalizeStrmRemotePath(remote) {
				return file, nil
			}
		}
		if oldErr != nil && !v115open.IsAlreadyDeleted(oldErr) {
			return nil, oldErr
		}
	}
	if err != nil {
		return nil, err
	}
	if detail == nil || detail.FileCategory != v115open.TypeDir || detail.FileId == "" {
		return nil, fmt.Errorf("115 同步根详情缺少目录身份：path=%q", remote)
	}
	return d.fileDetailCache(detail), nil
}

func has115RootSeparators(parts []v115open.FileDetailPath) bool {
	for _, part := range parts {
		if part.FileId != "0" && strings.ContainsAny(part.Name, "/\\") {
			return true
		}
	}
	return false
}

// 只在根已删除或移动后，沿配置中的真实组件寻找同路径的新目录。
func (d *open115Driver) findRootByComponents(ctx context.Context, expected []v115open.FileDetailPath) (*SyncFileCache, error) {
	parts := expected
	if len(parts) > 0 && parts[0].FileId == "0" {
		parts = parts[1:]
	}
	first := 0
	for first < len(parts) && !strings.ContainsAny(parts[first].Name, "/\\") {
		first++
	}
	parentID := "0"
	if first > 0 {
		prefix, err := read115RootByPath(ctx, d.client, models.Raw115RootPath(parts[:first]))
		if err != nil {
			return nil, err
		}
		if prefix == nil || prefix.FileCategory != v115open.TypeDir || prefix.FileId == "" || !models.Same115RootNames(parts[:first], detail115RootParts(d.fileDetailCache(prefix))) {
			return nil, fmt.Errorf("115 同步根祖先位置已变化：path=%q", models.Raw115RootPath(parts[:first]))
		}
		parentID = prefix.FileId
	}
	var found *SyncFileCache
	for i := first; i < len(parts); i++ {
		found = nil
		seen := make(map[string]struct{})
		limit := d.s.threadSettings.GetFileListPageSize()
		for offset := 0; ; offset += limit {
			resp, err := list115FilesPage(ctx, d.client, parentID, true, true, true, offset, limit)
			if err != nil {
				return nil, err
			}
			if resp == nil {
				return nil, fmt.Errorf("115 同步根子目录列表为空：parent_id=%q", parentID)
			}
			if err := validate115FilePageIdentities(resp.Data, int64(resp.Count), offset, limit, seen); err != nil {
				return nil, err
			}
			ancestors := make([]v115open.FileDetailPath, 0, len(resp.Path))
			for _, part := range resp.Path {
				ancestors = append(ancestors, v115open.FileDetailPath{FileId: part.FileId.String(), Name: part.Name})
			}
			if len(ancestors) == 0 || ancestors[len(ancestors)-1].FileId != parentID || !models.Same115RootNames(parts[:i], ancestors) {
				return nil, fmt.Errorf("115 同步根父目录位置不匹配：parent_id=%q", parentID)
			}
			for _, file := range resp.Data {
				if file.FileCategory == v115open.TypeDir && file.FileName == parts[i].Name && file.Aid == "1" {
					if file.Pid != parentID {
						return nil, fmt.Errorf("115 同步根候选父目录不匹配：file_id=%q，parent_id=%q，预期=%q", file.FileId, file.Pid, parentID)
					}
					found = &SyncFileCache{FileId: file.FileId, ParentId: parentID, FileName: file.FileName, FileType: v115open.TypeDir, SourceType: models.SourceType115, Paths: ancestors}
					break
				}
			}
			if found != nil || offset+len(resp.Data) >= resp.Count {
				break
			}
		}
		if found == nil {
			return nil, fmt.Errorf("115 同步根目录不存在：parent_id=%q，name=%q", parentID, parts[i].Name)
		}
		parentID = found.FileId
	}
	if found == nil {
		return nil, fmt.Errorf("115 同步根缺少可定位的目录组件")
	}
	return found, nil
}

func (s *SyncStrm) set115RootContext(sp *models.SyncPath) {
	s.root115Parts = sp.RootPathParts
	s.local115Root = ""
	if len(sp.RootPathParts) > 0 {
		s.local115Root = filepath.ToSlash(sp.GetFullLocalPath())
	}
}

func (s *SyncStrm) prepare115SyncRoot() error {
	if s.IsFile || s.Account.SourceType != models.SourceType115 || s.prepared115Root != nil {
		return nil
	}
	driver, ok := s.SyncDriver.(interface {
		prepareRoot(context.Context, string, string, []v115open.FileDetailPath) (*SyncFileCache, error)
	})
	if !ok {
		return nil
	}
	observedAt := time.Now().Unix()
	root, err := driver.prepareRoot(s.Context, s.SourcePath, s.SourcePathId, s.root115Parts)
	if err != nil {
		return err
	}
	parts := detail115RootParts(root)
	if has115RootSeparators(parts) && len(s.root115Parts) == 0 {
		s.releaseScope()
		sp := &models.SyncPath{SourceType: models.SourceType115, AccountId: s.Account.ID, BaseCid: root.FileId, RemotePath: models.Raw115RootPath(parts), LocalPath: s.TargetPath}
		if err := sp.Set115RootPaths(parts); err != nil {
			return err
		}
		if !s.TmpSyncPath {
			current, release, err := models.AcquireSyncPathConfigScope(s.Context, db.Db, s.SyncPathId, sp)
			if err != nil {
				return err
			}
			defer release()
			if current.SourceType != models.SourceType115 || current.AccountId != s.Account.ID || current.BaseCid != s.SourcePathId || !sameSourceDirectory(current.RemotePath, s.SourcePath) || filepath.Clean(current.LocalPath) != filepath.Clean(s.TargetPath) {
				return fmt.Errorf("同步根配置已变更，请重新启动同步")
			}
			if err := syncPositionTransaction(db.Db.WithContext(s.Context), true, func(tx *gorm.DB) error {
				return tx.Model(&models.SyncPath{}).Where("id = ?", s.SyncPathId).Updates(map[string]any{"root_paths_json": sp.RootPathsStr, "remote_root_id": root.FileId, "remote_path": sp.RemotePath}).Error
			}); err != nil {
				return err
			}
			release()
			models.NotifyStrmOriginsChanged()
		}
		s.SourcePath, s.SourcePathId, s.rootEvidenceBaseID = sp.RemotePath, root.FileId, root.FileId
		s.set115RootContext(sp)
	}
	s.prepared115Root, s.prepared115RootAt = root, observedAt
	s.prepared115BaseID = s.SourcePathId
	if s.scopeRelease == nil {
		if err := s.acquireScope(); err != nil {
			return err
		}
		return s.prepare115SyncRoot()
	}
	return nil
}

func (s *SyncStrm) local115ParentForRemote(remote string) string {
	if len(s.root115Parts) > 0 {
		root := strings.TrimPrefix(s.SourcePath, "/")
		remote = strings.TrimPrefix(remote, "/")
		if remote == root || strings.HasPrefix(remote, root+"/") {
			_, local := local115ParentPath(s.root115Parts)
			return filepath.ToSlash(filepath.Join(local, helpers.Local115Path(strings.TrimPrefix(strings.TrimPrefix(remote, root), "/"))))
		}
	}
	return helpers.Local115Path(remote)
}
