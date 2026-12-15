package openlist

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	posixpath "path"
	"slices"
	"strconv"
	"strings"
	"time"

	"qmediasync/internal/helpers"
)

type FileListItemInfo struct {
	Name        string            `json:"name"`
	Size        int64             `json:"size"`
	IsDir       bool              `json:"is_dir"`
	Modified    string            `json:"modified"`
	Created     string            `json:"created"`
	Sign        string            `json:"sign"`
	Thumb       string            `json:"thumb"`
	Type        int               `json:"type"`
	HashInfo    string            `json:"hashinfo"`
	ID          string            `json:"id"`
	HashInfoMap map[string]string `json:"hash_info"`
}

type FileListResp struct {
	Content  []FileListItemInfo `json:"content"`
	Total    int64              `json:"total"`
	Readme   string             `json:"readme"`
	Write    bool               `json:"write"`
	Provider string             `json:"provider"`
	Header   string             `json:"header"`
}

type FileDetail struct {
	Name        string            `json:"name"`
	Size        int64             `json:"size"`
	IsDir       bool              `json:"is_dir"`
	Modified    string            `json:"modified"`
	Created     string            `json:"created"`
	Sign        string            `json:"sign"`
	Thumb       string            `json:"thumb"`
	Type        int               `json:"type"`
	HashInfo    string            `json:"hashinfo"`
	ID          string            `json:"id"`
	HashInfoMap map[string]string `json:"hash_info"`
	RawURL      string            `json:"raw_url"`
	Readme      string            `json:"readme"`
	Header      string            `json:"header"`
	Provider    string            `json:"provider"`
}

// KnownHashes 只读取 OpenList hash_info 中算法名明确的哈希值；hashinfo 是供应商私有字段，不能猜测其格式。
func KnownHashes(hashInfo map[string]string) (sha1 string, md5 string) {
	for algorithm, value := range hashInfo {
		switch strings.ToLower(strings.TrimSpace(algorithm)) {
		case "sha1":
			sha1 = strings.TrimSpace(value)
		case "md5":
			md5 = strings.TrimSpace(value)
		}
	}
	return sha1, md5
}

type UploadResult struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	State    int     `json:"state"`
	Status   string  `json:"status"`
	Progress float64 `json:"progress"`
	Error    string  `json:"error"`
}

// 与 OpenList 上游依赖 OpenListTeam/tache 的 state.go iota 定义保持严格一致。
const (
	UploadTaskStatePending      = 0
	UploadTaskStateRunning      = 1
	UploadTaskStateSucceeded    = 2
	UploadTaskStateCanceling    = 3
	UploadTaskStateCanceled     = 4
	UploadTaskStateErrored      = 5
	UploadTaskStateFailing      = 6
	UploadTaskStateFailed       = 7
	UploadTaskStateWaitingRetry = 8
	UploadTaskStateBeforeRetry  = 9
)

var (
	// ErrUploadTaskIDMissing 表示 OpenList 接受异步上传但未返回任务 ID。
	ErrUploadTaskIDMissing = errors.New("OpenList 未返回有效的上传任务 ID")
	// ErrUploadTaskIDMismatch 表示 OpenList 返回的任务 ID 与请求查询的任务 ID 不一致。
	ErrUploadTaskIDMismatch = errors.New("OpenList 返回的上传任务 ID 与请求不一致")
	// ErrUploadTaskPermissionDenied 表示当前 OpenList 账号缺少任务查询权限，无法确认上传完成。
	ErrUploadTaskPermissionDenied = errors.New("OpenList 账号缺少上传任务查询权限（403），无法确认远端落盘完成")
	// ErrUploadTaskNotFound 表示 OpenList 任务队列中未找到对应任务。
	ErrUploadTaskNotFound = errors.New("OpenList 上传任务不存在，无法确认远端落盘完成")
	// ErrUploadTaskFailed 表示 OpenList 后台上传任务未成功完成。
	ErrUploadTaskFailed = errors.New("OpenList 后台上传任务失败")
	// ErrUploadTaskStalled 表示 OpenList 后台上传任务长时间无进度变化，避免永久占用上传槽位。
	ErrUploadTaskStalled = errors.New("OpenList 后台上传任务长时间无进度")
)

var defaultUploadTaskPollIntervals = []time.Duration{
	200 * time.Millisecond,
	1 * time.Second,
	2 * time.Second,
	5 * time.Second,
	10 * time.Second,
}

const defaultUploadTaskStallTimeout = 30 * time.Minute

type UploadTask struct {
	Task UploadResult `json:"task"`
}

type DirRep struct {
	Name     string `json:"name"`
	Modified string `json:"modified"`
}

func normalizeOpenListPath(path string) string {
	path = strings.ReplaceAll(path, "\\", "/")
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return path
}

func hasOpenListDotSegment(normalized string) bool {
	for segment := range strings.SplitSeq(normalized, "/") {
		if segment == "." || segment == ".." {
			return true
		}
	}
	return false
}

func validateOpenListDirPath(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("OpenList 目录路径不能为空")
	}
	normalized := normalizeOpenListPath(raw)
	if hasOpenListDotSegment(normalized) {
		return "", fmt.Errorf("OpenList 路径包含无效路径段")
	}
	return posixpath.Clean(normalized), nil
}

func validateOpenListTargetPath(raw string) (string, error) {
	cleaned, err := validateOpenListDirPath(raw)
	if err != nil {
		return "", err
	}
	if cleaned == "/" {
		return "", fmt.Errorf("禁止对 OpenList 根目录执行文件变更操作")
	}
	return cleaned, nil
}

func validateOpenListEntryName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		return fmt.Errorf("OpenList 操作目标名称无效")
	}
	return nil
}

func validateOpenListEntryNames(dir string, names []string) error {
	if len(names) == 0 {
		return fmt.Errorf("OpenList 操作目标名称列表不能为空")
	}
	for _, name := range names {
		if err := validateOpenListEntryName(name); err != nil {
			return err
		}
		if posixpath.Clean(posixpath.Join(dir, name)) == "/" {
			return fmt.Errorf("禁止对 OpenList 根目录执行文件变更操作")
		}
	}
	return nil
}

// DirList 获取目录列表（POST /api/fs/dirs）。
func (c *Client) DirList(ctx context.Context, path string, forceRoot bool) ([]DirRep, error) {
	path = normalizeOpenListPath(path)
	type fileListReq struct {
		Path      string `json:"path"`
		ForceRoot bool   `json:"force_root"`
	}
	reqData := &fileListReq{
		Path:      path,
		ForceRoot: forceRoot,
	}
	result := &Resp[[]DirRep]{}
	req := &openlistRequest{
		ctx:      ctx,
		method:   http.MethodPost,
		jsonBody: reqData,
		result:   result,
	}
	_, err := c.doRequest("/api/fs/dirs", req, nil)
	if err != nil {
		return nil, err
	}
	return result.Data, nil
}

// FileList 获取文件列表，默认刷新上游缓存。
func (c *Client) FileList(ctx context.Context, path string, page int, perPage int) (*FileListResp, error) {
	return c.FileListWithRefresh(ctx, path, page, perPage, true)
}

// FileListWithRefresh 获取文件列表并允许控制是否刷新上游缓存。
func (c *Client) FileListWithRefresh(ctx context.Context, path string, page int, perPage int, refresh bool) (*FileListResp, error) {
	path = normalizeOpenListPath(path)
	type fileListReq struct {
		Path     string `json:"path"`
		Page     int    `json:"page"`
		PerPage  int    `json:"per_page"`
		Refresh  bool   `json:"refresh"`
		Password string `json:"password"`
	}
	reqData := &fileListReq{
		Path:     path,
		Page:     page,
		PerPage:  perPage,
		Refresh:  refresh,
		Password: "",
	}
	result := &Resp[FileListResp]{}
	req := &openlistRequest{
		ctx:      ctx,
		method:   http.MethodPost,
		jsonBody: reqData,
		result:   result,
	}
	response, err := c.doRequest("/api/fs/list", req, nil)
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Data struct {
			Total   *int64          `json:"total"`
			Content json.RawMessage `json:"content"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body, &envelope); err != nil {
		return nil, err
	}
	if envelope.Data.Total == nil || *envelope.Data.Total < 0 || len(envelope.Data.Content) == 0 || (result.Data.Content == nil && *envelope.Data.Total != 0) {
		return nil, fmt.Errorf("OpenList 目录响应缺少完整 content 或 total")
	}
	return &result.Data, nil
}

// FileDetail 获取文件详情；需要响应取消时请使用 FileDetailContext。
func (c *Client) FileDetail(path string) (*FileDetail, error) {
	return c.FileDetailContext(context.Background(), path)
}

// FileDetailContext 查询文件详情并响应调用方取消。
func (c *Client) FileDetailContext(ctx context.Context, path string) (*FileDetail, error) {
	return c.fileDetailContext(ctx, path, nil)
}

// UploadFileDetailContext 查询上传结果，并在退出前等候已加入的认证保存。
func (c *Client) UploadFileDetailContext(ctx context.Context, path string) (*FileDetail, error) {
	options := c.defaultRequestConfig()
	options.waitAuthRefresh = true
	return c.fileDetailContext(ctx, path, options)
}

func (c *Client) fileDetailContext(ctx context.Context, path string, options *RequestConfig) (*FileDetail, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	path = normalizeOpenListPath(path)
	type fileListReq struct {
		Path string `json:"path"`
	}
	reqData := &fileListReq{
		Path: path,
	}
	result := &Resp[FileDetail]{}
	req := &openlistRequest{
		ctx:      ctx,
		method:   http.MethodPost,
		jsonBody: reqData,
		result:   result,
	}
	_, err := c.doRequest("/api/fs/get", req, options)
	if err != nil {
		return nil, err
	}
	return &result.Data, nil
}

// Upload 流式上传文件到 OpenList；需要响应取消时请使用 UploadContext。
func (c *Client) Upload(localFile string, remotePath string) (*UploadResult, error) {
	return c.UploadContext(context.Background(), localFile, remotePath)
}

// UploadContext 使用官方原生流式 PUT /api/fs/put 接口上传文件并响应调用方取消。
// 直接以 *os.File 配合 Content-Length 流式发送，零内存缓冲；发生 401 刷新认证时自动 Seek(0) 重传。
func (c *Client) UploadContext(ctx context.Context, localFile string, remotePath string) (*UploadResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	remotePath = normalizeOpenListPath(remotePath)

	file, err := os.Open(localFile)
	if err != nil {
		return nil, fmt.Errorf("打开本地文件失败：%w", err)
	}
	defer file.Close()

	stat, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("获取本地文件信息失败：%w", err)
	}
	if stat.IsDir() {
		return nil, fmt.Errorf("本地路径不是文件：%s", localFile)
	}

	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("OpenList 上传文件：%s，目标路径：%s", localFile, remotePath)
	}

	encodedPath := helpers.UrlEncode(remotePath)
	lastModified := strconv.FormatInt(stat.ModTime().UnixMilli(), 10)
	fileSize := stat.Size()

	headers := http.Header{}
	headers.Set("File-Path", encodedPath)
	headers.Set("As-Task", "true")
	headers.Set("Overwrite", "false")
	headers.Set("Last-Modified", lastModified)

	result := &Resp[UploadTask]{}
	req := &openlistRequest{
		ctx:           ctx,
		method:        http.MethodPut,
		headers:       headers,
		contentType:   "application/octet-stream",
		contentLength: fileSize,
		getBody: func() (io.ReadCloser, error) {
			if fileSize == 0 {
				return http.NoBody, nil
			}
			if _, err := file.Seek(0, io.SeekStart); err != nil {
				return nil, err
			}
			return io.NopCloser(file), nil
		},
		result:     result,
		uploadMeta: fmt.Sprintf("File-Path=%s，As-Task=true，Overwrite=false，Content-Length=%d，Last-Modified=%s", encodedPath, fileSize, lastModified),
	}
	options := MakeRequestConfig(0, 1, 300)
	options.waitAuthRefresh = true
	_, err = c.doRequest("/api/fs/put", req, options)
	if err != nil {
		return nil, err
	}
	if helpers.OpenListLog != nil {
		helpers.OpenListLog.Infof("OpenList 上传文件成功，上游任务 ID=%q", result.Data.Task.ID)
	}
	return &result.Data.Task, nil
}

// SetUploadTaskPollIntervals 覆盖当前客户端实例等待异步上传任务的轮询退避序列（主要用于测试）。
func (c *Client) SetUploadTaskPollIntervals(intervals []time.Duration) {
	if c == nil {
		return
	}
	c.stateMu.Lock()
	c.uploadTaskPollIntervals = slices.Clone(intervals)
	c.stateMu.Unlock()
}

func (c *Client) uploadTaskPollSchedule() []time.Duration {
	if c != nil {
		c.stateMu.RLock()
		custom := slices.Clone(c.uploadTaskPollIntervals)
		c.stateMu.RUnlock()
		if len(custom) > 0 {
			return custom
		}
	}
	if override := openlistTestUploadTaskPollOverride.Load(); override != nil && len(*override) > 0 {
		return slices.Clone(*override)
	}
	return defaultUploadTaskPollIntervals
}

// SetUploadTaskStallTimeout 覆盖当前客户端实例等待异步上传任务的无进度停滞超时（主要用于测试）。
func (c *Client) SetUploadTaskStallTimeout(timeout time.Duration) {
	if c == nil {
		return
	}
	c.stateMu.Lock()
	c.uploadTaskStallTimeout = timeout
	c.stateMu.Unlock()
}

func (c *Client) uploadTaskStallTimeoutValue() time.Duration {
	if c != nil {
		c.stateMu.RLock()
		custom := c.uploadTaskStallTimeout
		c.stateMu.RUnlock()
		if custom > 0 {
			return custom
		}
	}
	return defaultUploadTaskStallTimeout
}

// IsUploadTaskSucceeded 判断上传任务响应是否已处于明确成功终态；若为明确失败/取消终态则返回错误。
// 遵循 tache 状态机：仅 StateSucceeded(2) 为成功终态，仅 StateCanceled(4) 与 StateFailed(7) 为失败终态；
// StateErrored(5)、StateFailing(6)、StateCanceling(3)、StateWaitingRetry(8)、StateBeforeRetry(9) 均为中间过渡态。
func IsUploadTaskSucceeded(res *UploadResult) (bool, error) {
	if res == nil {
		return false, nil
	}
	errMsg := strings.TrimSpace(res.Error)
	statusLower := strings.ToLower(strings.TrimSpace(res.Status))
	switch res.State {
	case UploadTaskStateSucceeded:
		if errMsg != "" {
			return false, fmt.Errorf("%w：%s", ErrUploadTaskFailed, errMsg)
		}
		return true, nil
	case UploadTaskStateCanceled, UploadTaskStateFailed:
		detail := errMsg
		if detail == "" {
			detail = statusLower
		}
		if detail == "" {
			detail = fmt.Sprintf("state=%d", res.State)
		}
		return false, fmt.Errorf("%w：%s", ErrUploadTaskFailed, detail)
	case UploadTaskStateRunning, UploadTaskStateCanceling, UploadTaskStateErrored, UploadTaskStateFailing, UploadTaskStateWaitingRetry, UploadTaskStateBeforeRetry:
		return false, nil
	case UploadTaskStatePending:
		// 仅当未返回有效非零 state（0 为零值）时，兼容以明确终态 status 文本表达的结果。
		if statusLower == "succeeded" {
			if errMsg != "" {
				return false, fmt.Errorf("%w：%s", ErrUploadTaskFailed, errMsg)
			}
			return true, nil
		}
		switch statusLower {
		case "canceled", "cancelled", "failed":
			detail := errMsg
			if detail == "" {
				detail = statusLower
			}
			return false, fmt.Errorf("%w：%s", ErrUploadTaskFailed, detail)
		}
		return false, nil
	default:
		switch statusLower {
		case "canceled", "cancelled", "failed":
			detail := errMsg
			if detail == "" {
				detail = statusLower
			}
			return false, fmt.Errorf("%w：%s", ErrUploadTaskFailed, detail)
		}
		return false, nil
	}
}

// GetUploadTaskInfoContext 查询 OpenList 后台上传任务状态（POST /api/task/upload/info?tid=<id>）。
func (c *Client) GetUploadTaskInfoContext(ctx context.Context, taskID string) (*UploadResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, ErrUploadTaskIDMissing
	}
	result := &Resp[UploadResult]{}
	req := &openlistRequest{
		ctx:    ctx,
		method: http.MethodPost,
		query:  url.Values{"tid": []string{taskID}},
		result: result,
	}
	options := MakeRequestConfig(0, 1, 30)
	options.waitAuthRefresh = true
	if _, err := c.doRequest("/api/task/upload/info", req, options); err != nil {
		return nil, err
	}
	return &result.Data, nil
}

// WaitUploadTaskContext 轮询等待 OpenList 后台上传任务达到成功终态，响应 ctx 取消并在无查询权限或任务失败时报错。
func (c *Client) WaitUploadTaskContext(ctx context.Context, taskID string) (*UploadResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, ErrUploadTaskIDMissing
	}
	schedule := c.uploadTaskPollSchedule()
	stallTimeout := c.uploadTaskStallTimeoutValue()
	const (
		maxConsecutiveTransientErrs = 5
		maxConsecutiveNotFoundErrs  = 3
	)
	consecutiveErrs := 0
	notFoundErrs := 0
	var (
		hasProgressSnapshot bool
		lastState           int
		lastProgress        float64
		lastStatus          string
		lastProgressAt      time.Time
	)

	for attempt := 0; ; attempt++ {
		wait := schedule[min(attempt, len(schedule)-1)]
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		} else if err := ctx.Err(); err != nil {
			return nil, err
		}

		info, err := c.GetUploadTaskInfoContext(ctx, taskID)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, ErrTokenExpired) {
				return nil, err
			}
			if apiErr, ok := errors.AsType[*APIStatusError](err); ok {
				if apiErr.IsForbidden() {
					return nil, fmt.Errorf("%w：%w", ErrUploadTaskPermissionDenied, err)
				}
				if apiErr.IsNotFound() {
					notFoundErrs++
					if notFoundErrs >= maxConsecutiveNotFoundErrs {
						return nil, fmt.Errorf("%w：%w", ErrUploadTaskNotFound, err)
					}
					continue
				}
				isHTTP4xxFatal := apiErr.HTTPStatus >= 400 && apiErr.HTTPStatus < 500 && apiErr.HTTPStatus != http.StatusTooManyRequests
				isBiz4xxFatal := apiErr.BusinessCode >= 400 && apiErr.BusinessCode < 500 && apiErr.BusinessCode != http.StatusTooManyRequests
				if isHTTP4xxFatal || isBiz4xxFatal {
					return nil, err
				}
			}
			consecutiveErrs++
			if consecutiveErrs >= maxConsecutiveTransientErrs {
				return nil, fmt.Errorf("查询 OpenList 上传任务状态连续失败（%d 次）：%w", consecutiveErrs, err)
			}
			continue
		}

		returnedID := strings.TrimSpace(info.ID)
		if returnedID != taskID {
			return info, fmt.Errorf("%w：期望=%q，实际=%q", ErrUploadTaskIDMismatch, taskID, returnedID)
		}

		consecutiveErrs = 0
		notFoundErrs = 0
		succeeded, terminalErr := IsUploadTaskSucceeded(info)
		if terminalErr != nil {
			return info, terminalErr
		}
		if succeeded {
			return info, nil
		}

		now := time.Now()
		if !hasProgressSnapshot || info.State != lastState || info.Progress != lastProgress || info.Status != lastStatus {
			hasProgressSnapshot = true
			lastState = info.State
			lastProgress = info.Progress
			lastStatus = info.Status
			lastProgressAt = now
		} else if stallTimeout > 0 && now.Sub(lastProgressAt) >= stallTimeout {
			return info, fmt.Errorf("%w（任务 %s 已连续 %s 无状态或进度变化，state=%d，progress=%.2f）", ErrUploadTaskStalled, taskID, stallTimeout, info.State, info.Progress)
		}
	}
}

// GetRawUrl 获取文件直链；需要响应取消时请使用 GetRawUrlContext。
func (c *Client) GetRawUrl(filePath string) string {
	return c.GetRawUrlContext(context.Background(), filePath)
}

// GetRawUrlContext 获取文件直链并响应调用方取消。
func (c *Client) GetRawUrlContext(ctx context.Context, filePath string) string {
	fileDetail, err := c.FileDetailContext(ctx, filePath)
	if err != nil {
		if helpers.OpenListLog != nil {
			helpers.OpenListLog.Errorf("获取 OpenList 文件直链失败，路径=%q，错误类型=%T", filePath, err)
		}
		return ""
	}
	if fileDetail.RawURL == "" {
		if helpers.OpenListLog != nil {
			helpers.OpenListLog.Errorf("文件详情中未找到直链")
		}
		return ""
	}
	return fileDetail.RawURL
}

// Mkdir 创建目录；需要响应取消时请使用 MkdirContext。
func (c *Client) Mkdir(path string) error {
	return c.MkdirContext(context.Background(), path)
}

// MkdirContext 创建目录并响应调用方取消。
func (c *Client) MkdirContext(ctx context.Context, path string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	path = normalizeOpenListPath(path)
	type fileListReq struct {
		Path string `json:"path"`
	}
	reqData := &fileListReq{
		Path: path,
	}
	req := &openlistRequest{
		ctx:      ctx,
		method:   http.MethodPost,
		jsonBody: reqData,
	}
	_, err := c.doRequest("/api/fs/mkdir", req, nil)
	return err
}

// Move 移动文件；需要响应取消时请使用 MoveContext。
func (c *Client) Move(oldPath, newPath string, names []string) error {
	return c.MoveContext(context.Background(), oldPath, newPath, names)
}

// MoveContext 移动文件并响应调用方取消。
func (c *Client) MoveContext(ctx context.Context, oldPath, newPath string, names []string) error {
	_, err := c.MoveWithTasksContext(ctx, oldPath, newPath, names)
	return err
}

// MoveWithTasks 返回已创建的后台任务 ID；空列表表示同步完成。
func (c *Client) MoveWithTasks(oldPath, newPath string, names []string) ([]string, error) {
	return c.MoveWithTasksContext(context.Background(), oldPath, newPath, names)
}

// MoveWithTasksContext 移动文件并返回后台任务 ID，同时响应调用方取消。
func (c *Client) MoveWithTasksContext(ctx context.Context, oldPath, newPath string, names []string) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var err error
	oldPath, err = validateOpenListDirPath(oldPath)
	if err != nil {
		return nil, err
	}
	newPath, err = validateOpenListDirPath(newPath)
	if err != nil {
		return nil, err
	}
	if err := validateOpenListEntryNames(oldPath, names); err != nil {
		return nil, err
	}
	type fileListReq struct {
		OldPath string   `json:"src_dir"`
		NewPath string   `json:"dst_dir"`
		Names   []string `json:"names"`
	}
	reqData := &fileListReq{
		OldPath: oldPath,
		NewPath: newPath,
		Names:   names,
	}
	result := &Resp[struct {
		Tasks []struct {
			ID string `json:"id"`
		} `json:"tasks"`
	}]{}
	req := &openlistRequest{
		ctx:      ctx,
		method:   http.MethodPost,
		jsonBody: reqData,
		result:   result,
	}
	// 响应丢失时操作可能已生效，不自动重发写入；认证恢复沿用客户端逻辑。
	_, err = c.doRequest("/api/fs/move", req, MakeRequestConfig(0, 0, 0))
	if err != nil {
		return nil, err
	}
	if result.Code != http.StatusOK {
		return nil, fmt.Errorf("%s", result.Message)
	}
	taskIDs := make([]string, 0, len(result.Data.Tasks))
	for _, task := range result.Data.Tasks {
		taskIDs = append(taskIDs, task.ID)
	}
	return taskIDs, nil
}

// Copy 复制文件；需要响应取消时请使用 CopyContext。
func (c *Client) Copy(oldPath, newPath string, names []string) error {
	return c.CopyContext(context.Background(), oldPath, newPath, names)
}

// CopyContext 复制文件并响应调用方取消。
func (c *Client) CopyContext(ctx context.Context, oldPath, newPath string, names []string) error {
	_, err := c.CopyWithTasksContext(ctx, oldPath, newPath, names)
	return err
}

// CopyWithTasks 返回已创建的后台任务 ID；空列表表示同步完成。
func (c *Client) CopyWithTasks(oldPath, newPath string, names []string) ([]string, error) {
	return c.CopyWithTasksContext(context.Background(), oldPath, newPath, names)
}

// CopyWithTasksContext 复制文件并返回后台任务 ID，同时响应调用方取消。
func (c *Client) CopyWithTasksContext(ctx context.Context, oldPath, newPath string, names []string) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var err error
	oldPath, err = validateOpenListDirPath(oldPath)
	if err != nil {
		return nil, err
	}
	newPath, err = validateOpenListDirPath(newPath)
	if err != nil {
		return nil, err
	}
	if err := validateOpenListEntryNames(oldPath, names); err != nil {
		return nil, err
	}
	type fileListReq struct {
		OldPath string   `json:"src_dir"`
		NewPath string   `json:"dst_dir"`
		Names   []string `json:"names"`
	}
	reqData := &fileListReq{
		OldPath: oldPath,
		NewPath: newPath,
		Names:   names,
	}
	result := &Resp[struct {
		Tasks []struct {
			ID string `json:"id"`
		} `json:"tasks"`
	}]{}
	req := &openlistRequest{
		ctx:      ctx,
		method:   http.MethodPost,
		jsonBody: reqData,
		result:   result,
	}
	// 响应丢失时操作可能已生效，不自动重发写入；认证恢复沿用客户端逻辑。
	_, err = c.doRequest("/api/fs/copy", req, MakeRequestConfig(0, 0, 0))
	if err != nil {
		return nil, err
	}
	if result.Code != http.StatusOK {
		return nil, fmt.Errorf("%s", result.Message)
	}
	taskIDs := make([]string, 0, len(result.Data.Tasks))
	for _, task := range result.Data.Tasks {
		taskIDs = append(taskIDs, task.ID)
	}
	return taskIDs, nil
}

// RenameNoReplace 使用单文件接口拒绝已有同名目标，不改变刮削使用的 Rename 语义。
func (c *Client) RenameNoReplace(path, newName string) error {
	return c.RenameNoReplaceContext(context.Background(), path, newName)
}

// RenameNoReplaceContext 使用单文件接口拒绝已有同名目标并响应调用方取消。
func (c *Client) RenameNoReplaceContext(ctx context.Context, path, newName string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var err error
	path, err = validateOpenListTargetPath(path)
	if err != nil {
		return err
	}
	if err := validateOpenListEntryName(newName); err != nil {
		return err
	}
	data := struct {
		Path      string `json:"path"`
		Name      string `json:"name"`
		Overwrite bool   `json:"overwrite"`
	}{Path: path, Name: newName}
	result := &Resp[any]{}
	req := &openlistRequest{
		ctx:      ctx,
		method:   http.MethodPost,
		jsonBody: data,
		result:   result,
	}
	if _, err := c.doRequest("/api/fs/rename", req, MakeRequestConfig(0, 0, 0)); err != nil {
		return err
	}
	if result.Code != http.StatusOK {
		return fmt.Errorf("%s", result.Message)
	}
	return nil
}

// Rename 重命名文件或目录；需要响应取消时请使用 RenameContext。
func (c *Client) Rename(path, oldName, newName string) error {
	return c.RenameContext(context.Background(), path, oldName, newName)
}

// RenameContext 重命名文件或目录并响应调用方取消。
func (c *Client) RenameContext(ctx context.Context, path, oldName, newName string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var err error
	path, err = validateOpenListDirPath(path)
	if err != nil {
		return err
	}
	if err := validateOpenListEntryName(oldName); err != nil {
		return err
	}
	if err := validateOpenListEntryName(newName); err != nil {
		return err
	}
	if posixpath.Clean(posixpath.Join(path, oldName)) == "/" {
		return fmt.Errorf("禁止对 OpenList 根目录执行文件变更操作")
	}
	type fileListReq struct {
		SrcDir        string `json:"src_dir"`
		RenameObjects []struct {
			SrcName string `json:"src_name"`
			NewName string `json:"new_name"`
		} `json:"rename_objects"`
	}
	reqData := &fileListReq{
		SrcDir: path,
		RenameObjects: []struct {
			SrcName string `json:"src_name"`
			NewName string `json:"new_name"`
		}{
			{
				SrcName: oldName,
				NewName: newName,
			},
		},
	}
	result := &Resp[any]{}
	req := &openlistRequest{
		ctx:      ctx,
		method:   http.MethodPost,
		jsonBody: reqData,
		result:   result,
	}
	_, err = c.doRequest("/api/fs/batch_rename", req, nil)
	if err != nil {
		return err
	}
	if result.Code != http.StatusOK {
		return fmt.Errorf("%s", result.Message)
	}
	return nil
}

func (c *Client) Del(path string, names []string) error {
	return c.deleteFiles(context.Background(), path, names, nil)
}

// DelContext 单次删除明确文件；失败由上层核验身份后决定是否重试。
func (c *Client) DelContext(ctx context.Context, path string, names []string) error {
	options := MakeRequestConfig(0, 0, 0)
	options.skipAuthRetry = true
	return c.deleteFiles(ctx, path, names, options)
}

// DelNoRetryContext 单次删除文件或目录，不执行普通错误重试，仅保留单次 401 认证恢复。
func (c *Client) DelNoRetryContext(ctx context.Context, path string, names []string) error {
	return c.deleteFiles(ctx, path, names, MakeRequestConfig(0, 0, 0))
}

func (c *Client) deleteFiles(ctx context.Context, path string, names []string, options *RequestConfig) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var err error
	path, err = validateOpenListDirPath(path)
	if err != nil {
		return err
	}
	if err := validateOpenListEntryNames(path, names); err != nil {
		return err
	}
	type fileListReq struct {
		Dir   string   `json:"dir"`
		Names []string `json:"names"`
	}
	reqData := &fileListReq{
		Dir:   path,
		Names: names,
	}
	result := &Resp[any]{}
	req := &openlistRequest{
		ctx:      ctx,
		method:   http.MethodPost,
		jsonBody: reqData,
		result:   result,
	}
	_, err = c.doRequest("/api/fs/remove", req, options)
	if err != nil {
		return err
	}
	if result.Code != http.StatusOK {
		return fmt.Errorf("%s", result.Message)
	}
	return nil
}
