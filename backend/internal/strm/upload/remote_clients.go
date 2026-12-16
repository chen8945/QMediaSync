package directoryupload

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	pathpkg "path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"qmediasync/internal/cloud/baidupan"
	"qmediasync/internal/cloud/clients"
	"qmediasync/internal/cloud/openlist"
	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/helpers"
	"qmediasync/internal/models"
)

// RemoteDirectory 是目录监控上传目标目录。
type RemoteDirectory struct {
	ID   string
	Path string
}

// RemoteFile 是目录监控上传前检查到的远端文件。
type RemoteFile struct {
	ID       string
	PickCode string
	SHA1     string
	MD5      string
	Name     string
	Path     string
	Size     int64
	Mtime    int64
}

// RemoteClient 封装目录监控创建上传任务前需要的远端能力。
type RemoteClient interface {
	EnsureDir(ctx context.Context, rule *models.DirectoryUploadRule, relativeDir string) (RemoteDirectory, error)
	FindFile(ctx context.Context, parentID string, fileName string) (*RemoteFile, error)
	DeleteFile(ctx context.Context, parentID string, fileID string) error
}

type remoteDirCacheEntry struct {
	dirID     string
	expiresAt time.Time
}

type remoteDirCache struct {
	mu         sync.Mutex
	now        func() time.Time
	ttl        time.Duration
	maxEntries int
	entries    map[string]remoteDirCacheEntry
}

func newRemoteDirCache(now func() time.Time, ttl time.Duration) *remoteDirCache {
	return newRemoteDirCacheWithLimit(now, ttl, defaultRemoteDirCacheMaxEntries)
}

func newRemoteDirCacheWithLimit(now func() time.Time, ttl time.Duration, maxEntries int) *remoteDirCache {
	if now == nil {
		now = time.Now
	}
	if ttl <= 0 {
		ttl = defaultRemoteDirCacheTTL
	}
	if maxEntries <= 0 {
		maxEntries = defaultRemoteDirCacheMaxEntries
	}
	return &remoteDirCache{
		now:        now,
		ttl:        ttl,
		maxEntries: maxEntries,
		entries:    make(map[string]remoteDirCacheEntry),
	}
}

func (cache *remoteDirCache) Get(accountID uint, remotePath string) (string, bool) {
	if cache == nil || accountID == 0 || remotePath == "" {
		return "", false
	}
	key := fmt.Sprintf("%d:%s", accountID, remotePath)
	now := cache.now()
	cache.mu.Lock()
	defer cache.mu.Unlock()
	entry, ok := cache.entries[key]
	if !ok {
		return "", false
	}
	if !entry.expiresAt.IsZero() && now.After(entry.expiresAt) {
		delete(cache.entries, key)
		return "", false
	}
	return entry.dirID, entry.dirID != ""
}

func (cache *remoteDirCache) Set(accountID uint, remotePath string, dirID string) {
	if cache == nil || accountID == 0 || remotePath == "" || dirID == "" {
		return
	}
	key := fmt.Sprintf("%d:%s", accountID, remotePath)
	now := cache.now()
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if _, exists := cache.entries[key]; !exists && cache.maxEntries > 0 && len(cache.entries) >= cache.maxEntries {
		cache.pruneExpiredLocked(now)
		for len(cache.entries) >= cache.maxEntries {
			var oldestKey string
			var oldestExp time.Time
			first := true
			for k, e := range cache.entries {
				if first || e.expiresAt.Before(oldestExp) {
					oldestKey = k
					oldestExp = e.expiresAt
					first = false
				}
			}
			if first {
				break
			}
			delete(cache.entries, oldestKey)
		}
	}
	cache.entries[key] = remoteDirCacheEntry{
		dirID:     dirID,
		expiresAt: now.Add(cache.ttl),
	}
}

func (cache *remoteDirCache) PruneExpired(now time.Time) {
	if cache == nil {
		return
	}
	if now.IsZero() {
		now = cache.now()
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.pruneExpiredLocked(now)
}

func (cache *remoteDirCache) pruneExpiredLocked(now time.Time) {
	for key, entry := range cache.entries {
		if !entry.expiresAt.IsZero() && now.After(entry.expiresAt) {
			delete(cache.entries, key)
		}
	}
}

func hasRemoteFile(remoteFile *RemoteFile) bool {
	if remoteFile == nil {
		return false
	}
	return strings.TrimSpace(remoteFile.ID) != "" ||
		strings.TrimSpace(remoteFile.Path) != "" ||
		strings.TrimSpace(remoteFile.Name) != ""
}

func remoteFileDeleteTarget(sourceType models.SourceType, remoteFile *RemoteFile, remoteFilePath string, fileName string) string {
	switch sourceType {
	case models.SourceTypeBaiduPan:
		if remoteFile != nil && remoteFile.Path != "" {
			return remoteFile.Path
		}
		return remoteFilePath
	case models.SourceTypeOpenList:
		if remoteFile != nil && remoteFile.Name != "" {
			return remoteFile.Name
		}
		return fileName
	default:
		if remoteFile != nil {
			return strings.TrimSpace(remoteFile.ID)
		}
		return ""
	}
}

func isSameRemoteFile(remoteFile *RemoteFile, localPath string, size int64) bool {
	if !hasRemoteFile(remoteFile) {
		return false
	}
	if remoteFile.Size != size {
		return false
	}
	remoteSHA1 := strings.TrimSpace(remoteFile.SHA1)
	remoteMD5 := strings.TrimSpace(remoteFile.MD5)
	if remoteSHA1 == "" && remoteMD5 == "" {
		return false
	}
	if remoteSHA1 != "" {
		localSHA1, err := helpers.FileSHA1(localPath)
		if err != nil || !strings.EqualFold(remoteSHA1, localSHA1) {
			return false
		}
	}
	if remoteMD5 != "" {
		localMD5, err := fileMD5(localPath)
		if err != nil || !strings.EqualFold(remoteMD5, localMD5) {
			return false
		}
	}
	return true
}

func fileMD5(localPath string) (string, error) {
	file, err := os.Open(localPath)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hasher := md5.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func newRemoteClient(ctx context.Context, rule *models.DirectoryUploadRule, cache *remoteDirCache) (RemoteClient, error) {
	if rule == nil {
		return nil, errors.New("目录监控规则为空")
	}
	account, err := models.GetAccountByIDContext(ctx, rule.AccountId)
	if err != nil {
		return nil, fmt.Errorf("获取网盘账号失败：%w", err)
	}
	if account == nil {
		return nil, fmt.Errorf("账号不存在：%d", rule.AccountId)
	}
	sourceType := rule.SourceType
	if sourceType == "" {
		sourceType = account.SourceType
	}
	if sourceType != "" && account.SourceType != "" && sourceType != account.SourceType {
		return nil, fmt.Errorf("目录监控规则来源类型（%s）与账号 %d 类型（%s）不一致", sourceType, account.ID, account.SourceType)
	}
	switch sourceType {
	case models.SourceType115:
		client := clients.Get115Client(account)
		if client == nil {
			return nil, fmt.Errorf("账号 %d 未初始化 115 客户端", rule.AccountId)
		}
		return &open115RemoteClient{client: client, cache: cache}, nil
	case models.SourceTypeBaiduPan:
		client := clients.GetBaiDuPanClient(account)
		if client == nil {
			return nil, fmt.Errorf("账号 %d 未初始化百度网盘客户端", rule.AccountId)
		}
		return &baiduPanRemoteClient{client: client, cache: cache}, nil
	case models.SourceTypeOpenList:
		client := clients.GetOpenListClient(account)
		if client == nil {
			return nil, fmt.Errorf("账号 %d 未初始化 OpenList 客户端", rule.AccountId)
		}
		return &openListRemoteClient{client: client, cache: cache}, nil
	default:
		return nil, fmt.Errorf("不支持的目录监控网盘来源类型：%s", sourceType)
	}
}

type open115RemoteClient struct {
	client *v115open.OpenClient
	cache  *remoteDirCache
}

func (client *open115RemoteClient) EnsureDir(ctx context.Context, rule *models.DirectoryUploadRule, relativeDir string) (RemoteDirectory, error) {
	if client == nil || client.client == nil {
		return RemoteDirectory{}, errors.New("115 远端客户端为空")
	}
	if rule == nil {
		return RemoteDirectory{}, errors.New("目录监控规则为空")
	}
	parentID := rule.RemoteRootId
	if parentID == "" {
		return RemoteDirectory{}, errors.New("远端根目录 ID 为空")
	}
	rootPath := rule.RemoteRootPath
	if strings.TrimSpace(rootPath) == "" {
		rootPath = "/"
	}
	relativeDir = strings.Trim(filepath.ToSlash(relativeDir), "/")
	if relativeDir == "" || relativeDir == "." {
		return RemoteDirectory{ID: parentID, Path: cleanRemoteFilePath(rootPath, "")}, nil
	}

	currentPath := strings.TrimSuffix(cleanRemoteFilePath(rootPath, ""), "/")
	if currentPath == "." {
		currentPath = "/"
	}
	for segment := range strings.SplitSeq(relativeDir, "/") {
		if segment == "" || segment == "." {
			continue
		}
		nextPath := joinRemoteFilePath(currentPath, segment)
		if cachedID, ok := client.cache.Get(rule.AccountId, nextPath); ok {
			parentID = cachedID
			currentPath = nextPath
			continue
		}
		detail, err := client.client.GetFsDetailByPath(ctx, nextPath)
		if err == nil && detail != nil && detail.FileId != "" {
			if detail.FileCategory != v115open.TypeDir {
				return RemoteDirectory{}, fmt.Errorf("远端路径 %s 已存在同名文件", nextPath)
			}
			client.cache.Set(rule.AccountId, nextPath, detail.FileId)
			parentID = detail.FileId
			currentPath = nextPath
			continue
		}
		if err != nil && ctx.Err() != nil {
			return RemoteDirectory{}, ctx.Err()
		}
		createdID, err := client.client.MkDir(ctx, parentID, segment)
		if err != nil {
			if ctx.Err() != nil {
				return RemoteDirectory{}, ctx.Err()
			}
			if existing, recheckErr := client.client.GetFsDetailByPath(ctx, nextPath); recheckErr == nil && existing != nil && existing.FileId != "" {
				if existing.FileCategory != v115open.TypeDir {
					return RemoteDirectory{}, fmt.Errorf("远端路径 %s 已存在同名文件", nextPath)
				}
				client.cache.Set(rule.AccountId, nextPath, existing.FileId)
				parentID = existing.FileId
				currentPath = nextPath
				continue
			}
			return RemoteDirectory{}, fmt.Errorf("创建远端目录 %s 失败：%w", nextPath, err)
		}
		client.cache.Set(rule.AccountId, nextPath, createdID)
		parentID = createdID
		currentPath = nextPath
	}
	return RemoteDirectory{ID: parentID, Path: currentPath}, nil
}

func (client *open115RemoteClient) FindFile(ctx context.Context, parentID string, fileName string) (*RemoteFile, error) {
	if client == nil || client.client == nil {
		return nil, errors.New("115 远端客户端为空")
	}
	if parentID == "" || fileName == "" {
		return nil, nil
	}
	const pageSize = 1150
	for offset := 0; ; offset += pageSize {
		resp, err := client.client.GetFsList(ctx, parentID, true, false, false, offset, pageSize)
		if err != nil {
			return nil, err
		}
		if resp == nil || len(resp.Data) == 0 {
			return nil, nil
		}
		for _, item := range resp.Data {
			if item.FileName != fileName {
				continue
			}
			if item.FileCategory != v115open.TypeFile {
				return nil, fmt.Errorf("%w：远端目标路径已存在同名目录：%s", errStableFileNoRetry, fileName)
			}
			return &RemoteFile{
				ID:       item.FileId,
				PickCode: item.PickCode,
				SHA1:     item.Sha1,
				Size:     item.FileSize,
				Mtime:    helpers.UnixSecondsToMillis(max(item.ModifiedAt(), 0)),
			}, nil
		}
		if len(resp.Data) < pageSize {
			return nil, nil
		}
	}
}

func (client *open115RemoteClient) DeleteFile(ctx context.Context, parentID string, fileID string) error {
	if client == nil || client.client == nil {
		return errors.New("115 远端客户端为空")
	}
	if parentID == "" || fileID == "" {
		return errors.New("远端文件信息为空")
	}
	success, err := client.client.Del(ctx, []string{fileID}, parentID)
	if err != nil {
		return err
	}
	if !success {
		return errors.New("115 删除接口返回失败")
	}
	return nil
}

type baiduPanRemoteClient struct {
	client *baidupan.Client
	cache  *remoteDirCache
}

func (client *baiduPanRemoteClient) EnsureDir(ctx context.Context, rule *models.DirectoryUploadRule, relativeDir string) (RemoteDirectory, error) {
	if client == nil || client.client == nil {
		return RemoteDirectory{}, errors.New("百度网盘远端客户端为空")
	}
	if rule == nil {
		return RemoteDirectory{}, errors.New("目录监控规则为空")
	}
	if strings.TrimSpace(rule.RemoteRootPath) == "" {
		return RemoteDirectory{}, errors.New("远端上传根目录不能为空")
	}
	targetPath := cleanRemoteFilePath(rule.RemoteRootPath, relativeDir)
	if cachedPath, ok := client.cache.Get(rule.AccountId, targetPath); ok {
		return RemoteDirectory{ID: cachedPath, Path: cachedPath}, nil
	}
	exists, err := client.client.PathExists(ctx, targetPath)
	if err == nil && exists {
		client.cache.Set(rule.AccountId, targetPath, targetPath)
		return RemoteDirectory{ID: targetPath, Path: targetPath}, nil
	}
	if err != nil {
		if ctx.Err() != nil {
			return RemoteDirectory{}, ctx.Err()
		}
		if !isBaiduPathAbsentError(err) {
			return RemoteDirectory{}, fmt.Errorf("检查远端目录 %s 失败：%w", targetPath, err)
		}
	}
	if targetPath != "/" {
		if mkErr := client.client.Mkdir(ctx, targetPath); mkErr != nil {
			if !isBaiduAlreadyExistsError(mkErr) {
				return RemoteDirectory{}, fmt.Errorf("创建远端目录 %s 失败：%w", targetPath, mkErr)
			}
			existsAfter, checkErr := client.client.PathExists(ctx, targetPath)
			if checkErr != nil {
				if ctx.Err() != nil {
					return RemoteDirectory{}, ctx.Err()
				}
				if !isBaiduPathAbsentError(checkErr) {
					return RemoteDirectory{}, fmt.Errorf("复核远端目录 %s 失败：%w", targetPath, checkErr)
				}
				return RemoteDirectory{}, fmt.Errorf("%w：远端路径 %s 已存在同名非目录条目", errStableFileNoRetry, targetPath)
			}
			if !existsAfter {
				return RemoteDirectory{}, fmt.Errorf("%w：远端路径 %s 已存在同名非目录条目", errStableFileNoRetry, targetPath)
			}
		}
	}
	client.cache.Set(rule.AccountId, targetPath, targetPath)
	return RemoteDirectory{ID: targetPath, Path: targetPath}, nil
}

func (client *baiduPanRemoteClient) FindFile(ctx context.Context, parentPath string, fileName string) (*RemoteFile, error) {
	if client == nil || client.client == nil {
		return nil, errors.New("百度网盘远端客户端为空")
	}
	if strings.TrimSpace(parentPath) == "" || fileName == "" {
		return nil, nil
	}
	const pageSize = 1000
	for start := 0; ; start += pageSize {
		items, err := client.client.GetFileList(ctx, parentPath, 0, 1, int32(start), pageSize)
		if err != nil {
			if isBaiduPathAbsentError(err) {
				return nil, nil
			}
			return nil, err
		}
		if len(items) == 0 {
			return nil, nil
		}
		for _, item := range items {
			if item == nil || item.ServerFilename != fileName {
				continue
			}
			if item.IsDir != 0 {
				return nil, fmt.Errorf("%w：远端目标路径已存在同名目录：%s", errStableFileNoRetry, joinRemoteFilePath(parentPath, fileName))
			}
			fileID := ""
			if item.FsId > 0 {
				fileID = strconv.FormatUint(item.FsId, 10)
			}
			filePath := item.Path
			if filePath == "" {
				filePath = joinRemoteFilePath(parentPath, fileName)
			}
			sizeBytes, err := baidupan.SafeFileSize(item.Size)
			if err != nil {
				return nil, err
			}
			mtimeMs, err := baidupan.SafeUnixSecondsToMilli(item.ServerMtime)
			if err != nil {
				return nil, err
			}
			return &RemoteFile{
				ID:    fileID,
				Name:  item.ServerFilename,
				Path:  filePath,
				Size:  sizeBytes,
				Mtime: mtimeMs,
			}, nil
		}
		if len(items) < pageSize {
			return nil, nil
		}
	}
}

func (client *baiduPanRemoteClient) DeleteFile(ctx context.Context, parentPath string, fileTarget string) error {
	if client == nil || client.client == nil {
		return errors.New("百度网盘远端客户端为空")
	}
	targetPath := fileTarget
	if targetPath == "" || strings.TrimSpace(targetPath) == "" {
		return errors.New("远端文件信息为空")
	}
	if !strings.HasPrefix(targetPath, "/") {
		if strings.TrimSpace(parentPath) == "" {
			return errors.New("远端文件信息为空")
		}
		targetPath = joinRemoteFilePath(parentPath, targetPath)
	}
	return client.client.Del(ctx, []string{targetPath})
}

func isBaiduPathAbsentError(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := errors.AsType[*baidupan.TokenInvalidError](err); ok {
		return false
	}
	if apiErr, ok := errors.AsType[*baidupan.APIError](err); ok && apiErr != nil {
		switch apiErr.Errno {
		case -9, -3, 31066:
			return true
		}
	}
	return false
}

func isBaiduAlreadyExistsError(err error) bool {
	if apiErr, ok := errors.AsType[*baidupan.APIError](err); ok && apiErr != nil {
		return apiErr.Errno == -8 || apiErr.Errno == 31061
	}
	return false
}

type openListRemoteClient struct {
	client *openlist.Client
	cache  *remoteDirCache
}

func (client *openListRemoteClient) EnsureDir(ctx context.Context, rule *models.DirectoryUploadRule, relativeDir string) (RemoteDirectory, error) {
	if client == nil || client.client == nil {
		return RemoteDirectory{}, errors.New("OpenList 远端客户端为空")
	}
	if rule == nil {
		return RemoteDirectory{}, errors.New("目录监控规则为空")
	}
	if strings.TrimSpace(rule.RemoteRootPath) == "" {
		return RemoteDirectory{}, errors.New("远端上传根目录不能为空")
	}
	rootPath := cleanRemoteFilePath(rule.RemoteRootPath, "")
	targetPath := joinRemoteFilePath(rootPath, relativeDir)
	if cachedPath, ok := client.cache.Get(rule.AccountId, targetPath); ok {
		return RemoteDirectory{ID: cachedPath, Path: cachedPath}, nil
	}
	if targetPath == "/" {
		client.cache.Set(rule.AccountId, "/", "/")
		return RemoteDirectory{ID: "/", Path: "/"}, nil
	}
	exists, err := client.ensureOpenListExistingDir(ctx, targetPath)
	if err != nil {
		return RemoteDirectory{}, err
	}
	if exists {
		client.cache.Set(rule.AccountId, targetPath, targetPath)
		return RemoteDirectory{ID: targetPath, Path: targetPath}, nil
	}
	if rootPath != "/" {
		if err := client.ensureSingleDir(ctx, rule.AccountId, rootPath); err != nil {
			return RemoteDirectory{}, err
		}
	}
	currentPath := rootPath
	cleanRel := strings.Trim(filepath.ToSlash(relativeDir), "/")
	if cleanRel != "" && cleanRel != "." {
		for segment := range strings.SplitSeq(cleanRel, "/") {
			if segment == "" || segment == "." {
				continue
			}
			nextPath := joinRemoteFilePath(currentPath, segment)
			if err := client.ensureSingleDir(ctx, rule.AccountId, nextPath); err != nil {
				return RemoteDirectory{}, err
			}
			currentPath = nextPath
		}
	}
	return RemoteDirectory{ID: currentPath, Path: currentPath}, nil
}

func (client *openListRemoteClient) ensureOpenListExistingDir(ctx context.Context, dirPath string) (bool, error) {
	detail, err := client.client.FileDetailContext(ctx, dirPath)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if errors.Is(err, openlist.ErrTokenExpired) {
			return false, err
		}
		return false, nil
	}
	if detail == nil || detail.Name == "" {
		return false, nil
	}
	if !detail.IsDir {
		return false, fmt.Errorf("远端路径 %s 已存在同名文件", dirPath)
	}
	return true, nil
}

func (client *openListRemoteClient) ensureSingleDir(ctx context.Context, accountID uint, dirPath string) error {
	if _, ok := client.cache.Get(accountID, dirPath); ok {
		return nil
	}
	exists, err := client.ensureOpenListExistingDir(ctx, dirPath)
	if err != nil {
		return err
	}
	if exists {
		client.cache.Set(accountID, dirPath, dirPath)
		return nil
	}
	if mkErr := client.client.MkdirContext(ctx, dirPath); mkErr != nil {
		if existsAfter, checkErr := client.ensureOpenListExistingDir(ctx, dirPath); checkErr == nil && existsAfter {
			client.cache.Set(accountID, dirPath, dirPath)
			return nil
		}
		return fmt.Errorf("创建远端目录 %s 失败：%w", dirPath, mkErr)
	}
	client.cache.Set(accountID, dirPath, dirPath)
	return nil
}

func (client *openListRemoteClient) FindFile(ctx context.Context, parentPath string, fileName string) (*RemoteFile, error) {
	if client == nil || client.client == nil {
		return nil, errors.New("OpenList 远端客户端为空")
	}
	if strings.TrimSpace(parentPath) == "" || fileName == "" {
		return nil, nil
	}
	const pageSize = 200
	for page := 1; ; page++ {
		resp, err := client.client.FileList(ctx, parentPath, page, pageSize)
		if err != nil {
			return nil, err
		}
		if resp == nil || len(resp.Content) == 0 {
			return nil, nil
		}
		for _, item := range resp.Content {
			if item.Name != fileName {
				continue
			}
			if item.IsDir {
				return nil, fmt.Errorf("%w：远端目标路径已存在同名目录：%s", errStableFileNoRetry, joinRemoteFilePath(parentPath, fileName))
			}
			sha1, md5Sum := openlist.KnownHashes(item.HashInfoMap)
			var mtime int64
			if parsedMs, parseErr := helpers.ParseRFC3339UnixMilli(item.Modified); parseErr == nil {
				mtime = parsedMs
			}
			return &RemoteFile{
				ID:    strings.TrimSpace(item.ID),
				Name:  item.Name,
				Path:  joinRemoteFilePath(parentPath, item.Name),
				SHA1:  sha1,
				MD5:   md5Sum,
				Size:  item.Size,
				Mtime: mtime,
			}, nil
		}
		if resp.Total <= int64(page*pageSize) || len(resp.Content) < pageSize {
			return nil, nil
		}
	}
}

func (client *openListRemoteClient) DeleteFile(ctx context.Context, parentPath string, fileTarget string) error {
	if client == nil || client.client == nil {
		return errors.New("OpenList 远端客户端为空")
	}
	fileName := fileTarget
	if strings.Contains(fileName, "/") {
		fileName = pathpkg.Base(fileName)
	}
	if strings.TrimSpace(parentPath) == "" || fileName == "" || strings.TrimSpace(fileName) == "" || fileName == "." || fileName == "/" {
		return errors.New("远端文件信息为空")
	}
	return client.client.DelContext(ctx, parentPath, []string{fileName})
}
