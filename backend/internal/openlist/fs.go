package openlist

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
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

//	{
//	    "name": "Alist V3.md",
//	    "size": 2618,
//	    "is_dir": false,
//	    "modified": "2024-05-17T16:05:36.4651534+08:00",
//	    "created": "2024-05-17T16:05:29.2001008+08:00",
//	    "sign": "",
//	    "thumb": "",
//	    "type": 4,
//	    "hashinfo": "null",
//	    "hash_info": null,
//	    "raw_url": "http://127.0.0.1:5244/p/local/Alist%20V3.md",
//	    "readme": "",
//	    "header": "",
//	    "provider": "Local",
//	    "related": null
//	  }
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

//	"task": {
//	      "id": "sdH2LbjyWRk",
//	      "name": "upload animated_zoom.gif to [/data](/openlist)",
//	      "state": 0,
//	      "status": "uploading",
//	      "progress": 0,
//	      "error": ""
//	    }
type UploadResult struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	State    int    `json:"state"`
	Status   string `json:"status"`
	Progress int    `json:"progress"`
	Error    string `json:"error"`
}

type UploadTask struct {
	Task UploadResult `json:"task"`
}

type DirRep struct {
	Name     string `json:"name"`
	Modified string `json:"modified"`
}

// 文件夹列表
// /api/fs/dirs
func (c *Client) DirList(ctx context.Context, path string, forceRoot bool) ([]DirRep, error) {
	path = strings.ReplaceAll(path, "\\", "/")
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	type fileListReq struct {
		Path      string `json:"path"`
		ForceRoot bool   `json:"force_root"`
	}
	reqData := &fileListReq{
		Path:      path,
		ForceRoot: forceRoot,
	}
	result := &Resp[[]DirRep]{}
	req := c.client.R().SetContext(ctx).SetBody(reqData).SetMethod(http.MethodPost).SetResult(result)
	_, err := c.doRequest("/api/fs/dirs", req, nil)
	if err != nil {
		return nil, err
	}
	return result.Data, nil
}

// 文件列表
func (c *Client) FileList(ctx context.Context, path string, page int, perPage int) (*FileListResp, error) {
	return c.FileListWithRefresh(ctx, path, page, perPage, true)
}

func (c *Client) FileListWithRefresh(ctx context.Context, path string, page int, perPage int, refresh bool) (*FileListResp, error) {
	path = strings.ReplaceAll(path, "\\", "/")
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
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
	req := c.client.R().SetBody(reqData).SetMethod(http.MethodPost).SetResult(result)
	req.SetContext(ctx)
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
	if err := json.Unmarshal(response.Bytes(), &envelope); err != nil {
		return nil, err
	}
	if envelope.Data.Total == nil || *envelope.Data.Total < 0 || len(envelope.Data.Content) == 0 || (result.Data.Content == nil && *envelope.Data.Total != 0) {
		return nil, fmt.Errorf("OpenList 目录响应缺少完整 content 或 total")
	}
	return &result.Data, nil
}

// 文件详情
func (c *Client) FileDetail(path string) (*FileDetail, error) {
	return c.FileDetailContext(context.Background(), path)
}

// FileDetailContext 查询文件详情并响应调用方取消。
func (c *Client) FileDetailContext(ctx context.Context, path string) (*FileDetail, error) {
	return c.fileDetailContext(ctx, path, nil)
}

// UploadFileDetailContext 查询上传结果，并在退出前等候已加入的认证保存。
func (c *Client) UploadFileDetailContext(ctx context.Context, path string) (*FileDetail, error) {
	options := DefaultRequestConfig()
	options.waitAuthRefresh = true
	return c.fileDetailContext(ctx, path, options)
}

func (c *Client) fileDetailContext(ctx context.Context, path string, options *RequestConfig) (*FileDetail, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	path = strings.ReplaceAll(path, "\\", "/")
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	type fileListReq struct {
		Path string `json:"path"`
	}
	reqData := &fileListReq{
		Path: path,
	}
	result := &Resp[FileDetail]{}
	req := c.client.R().SetContext(ctx).SetBody(reqData).SetMethod(http.MethodPost).SetResult(result)
	_, err := c.doRequest("/api/fs/get", req, options)
	if err != nil {
		return nil, err
	}
	return &result.Data, nil
}

// 上传
func (c *Client) Upload(localFile string, remotePath string) (*UploadResult, error) {
	return c.UploadContext(context.Background(), localFile, remotePath)
}

// UploadContext 沿用上传协议并响应调用方取消。
func (c *Client) UploadContext(ctx context.Context, localFile string, remotePath string) (*UploadResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	remotePath = strings.ReplaceAll(remotePath, "\\", "/")
	if !strings.HasPrefix(remotePath, "/") {
		remotePath = "/" + remotePath
	}
	// info, _ := os.Stat(localFile)
	helpers.AppLogger.Infof("OpenList 上传文件：%s，目标路径：%s", localFile, remotePath)
	result := &Resp[UploadTask]{}
	req := c.client.R().SetContext(ctx)
	req.SetFile("file", localFile)
	// 对远程路径进行 URL 编码
	encodedPath := helpers.UrlEncode(remotePath)
	req.Header.Add("File-Path", encodedPath)
	req.Header.Add("As-Task", "true")
	req.Header.Add("overwrite", "false")
	req.Header.Add("Content-Type", "multipart/form-data")
	req.SetMethod(http.MethodPut).SetResult(&result)
	options := MakeRequestConfig(0, 1, 300)
	options.waitAuthRefresh = true
	_, err := c.doRequest("/api/fs/form", req, options)
	if err != nil {
		return nil, err
	}
	helpers.OpenListLog.Infof("OpenList 上传文件成功，上游任务 ID=%q", result.Data.Task.ID)
	return &result.Data.Task, nil
}

func (c *Client) UploadUseHttp(filePath string, remotePath string) (uploadResult *UploadResult, err error) {
	var status int
	var code *int
	state := c.snapshot()
	secrets := requestLogSecrets(state, nil)
	defer func() {
		c.logRequestFailure(http.MethodPut, "/api/fs/form", status, code, err, state, secrets...)
		err = helpers.WithLogSecrets(err, secrets...)
	}()
	remotePath = strings.ReplaceAll(remotePath, "\\", "/")
	if !strings.HasPrefix(remotePath, "/") {
		remotePath = "/" + remotePath
	}
	// info, _ := os.Stat(filePath)
	// 打开本地文件
	file, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("打开本地文件失败：%w", err)
	}
	defer file.Close()

	fileName := filepath.Base(filePath)
	// URL 编码远程路径（保留斜杠，避免转义）
	encodedPath := helpers.UrlEncode(remotePath)
	// 构造上传请求 URL
	state = c.snapshot()
	secrets = append(secrets, requestLogSecrets(state, nil)...)
	reqURL := strings.TrimRight(state.baseURL, "/") + "/api/fs/form"

	// 创建 multipart/form-data 请求体
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	// 添加文件字段（字段名"file"需与服务端一致）
	formFile, err := writer.CreateFormFile("file", fileName)
	if err != nil {
		return nil, fmt.Errorf("创建表单文件失败：%w", err)
	}
	// 复制文件内容到表单
	if _, copyErr := io.Copy(formFile, file); copyErr != nil {
		return nil, fmt.Errorf("复制文件到表单失败：%w", copyErr)
	}
	// 关闭 writer，确保边界符正确写入
	if closeErr := writer.Close(); closeErr != nil {
		return nil, fmt.Errorf("关闭表单写入器失败：%w", closeErr)
	}

	// 构造 HTTP 请求
	req, err := http.NewRequest("PUT", reqURL, body)
	if err != nil {
		return nil, fmt.Errorf("创建上传请求失败：%w", err)
	}
	// 设置请求头（Authorization、Content-Type、file-path）
	req.Header.Set("Authorization", state.accessToken)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("File-Path", encodedPath)
	if helpers.ConfiguredLogLevel() == helpers.LogLevelDebug {
		label := fmt.Sprintf("OpenList PUT /api/fs/form，账号=%d", state.accountID)
		helpers.OpenListLog.SensitiveDebugText(label+" 请求地址", reqURL, secrets...)
		helpers.OpenListLog.SensitiveDebugText(label+" multipart 参数（不记录文件内容）", fmt.Sprintf("文件=%s，File-Path=%s，字节=%d", filePath, encodedPath, body.Len()), secrets...)
	}
	// 延长上传超时（大文件上传可能需要更长时间，此处设 5 分钟）
	req.Close = true
	client := &http.Client{
		Timeout: 5 * time.Minute,
	}
	// 发送上传请求
	resp, err := client.Do(req)
	if resp != nil {
		status = resp.StatusCode
	}
	if err != nil {
		if resp != nil {
			helpers.OpenListLog.Debugf("OpenList PUT /api/fs/form 响应正文未读取，HTTP=%d", resp.StatusCode)
		}
		return nil, fmt.Errorf("发送上传请求失败：%w", err)
	}
	defer resp.Body.Close()

	// 读取响应体
	respBody, err := io.ReadAll(resp.Body)
	if helpers.ConfiguredLogLevel() == helpers.LogLevelDebug {
		responseLabel := fmt.Sprintf("OpenList PUT /api/fs/form，账号=%d 响应", state.accountID)
		if err != nil {
			responseLabel += "（读取失败时已取得的内容）"
		}
		helpers.OpenListLog.SensitiveDebugText(responseLabel, string(respBody), secrets...)
	}
	if err != nil {
		return nil, fmt.Errorf("读取上传响应失败：%w", err)
	}
	source, apiPath := requestLogLocation(reqURL, secrets)
	helpers.OpenListLog.Infof("OpenList 上传文件响应，账号=%d，来源=%q，接口路径=%q，HTTP=%d", state.accountID, source, apiPath, resp.StatusCode)
	// 解析上传响应
	result := &Resp[UploadTask]{}
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("解析上传响应失败：%w", err)
	}
	var envelope struct {
		Code *int `json:"code"`
	}
	if json.Unmarshal(respBody, &envelope) == nil {
		code = envelope.Code
	}

	// 检查上传结果
	if resp.StatusCode != http.StatusOK || result.Code != 200 {
		return nil, fmt.Errorf("上传失败，HTTP 状态码：%d，错误码：%d，消息：%s",
			resp.StatusCode, result.Code, result.Message)
	}

	helpers.OpenListLog.Infof("OpenList 上传文件成功，上游任务 ID=%q", result.Data.Task.ID)
	return &result.Data.Task, nil
}

// GetRawUrl 获取文件直链；需要响应取消时请使用 GetRawUrlContext。
func (c *Client) GetRawUrl(filePath string) string {
	return c.GetRawUrlContext(context.Background(), filePath)
}

// GetRawUrlContext 获取文件直链并响应调用方取消。
func (c *Client) GetRawUrlContext(ctx context.Context, filePath string) string {
	fileDetail, err := c.FileDetailContext(ctx, filePath)
	if err != nil {
		helpers.OpenListLog.Errorf("获取 OpenList 文件直链失败，路径=%q，错误类型=%T", filePath, err)
		return ""
	}
	if fileDetail.RawURL == "" {
		helpers.OpenListLog.Errorf("文件详情中未找到直链")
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
	path = strings.ReplaceAll(path, "\\", "/")
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	type fileListReq struct {
		Path string `json:"path"`
	}
	reqData := &fileListReq{
		Path: path,
	}
	req := c.client.R().SetContext(ctx).SetBody(reqData).SetMethod(http.MethodPost)
	_, err := c.doRequest("/api/fs/mkdir", req, nil)
	if err != nil {
		return err
	}
	return nil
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
	oldPath = strings.ReplaceAll(oldPath, "\\", "/")
	if !strings.HasPrefix(oldPath, "/") {
		oldPath = "/" + oldPath
	}
	newPath = strings.ReplaceAll(newPath, "\\", "/")
	if !strings.HasPrefix(newPath, "/") {
		newPath = "/" + newPath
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
	req := c.client.R().SetContext(ctx).SetBody(reqData).SetMethod(http.MethodPost).SetResult(result)
	// 响应丢失时操作可能已生效，不自动重发写入；认证恢复沿用客户端逻辑。
	_, err := c.doRequest("/api/fs/move", req, MakeRequestConfig(0, 0, 0))
	if err != nil {
		return nil, err
	}
	if result.Code != 200 {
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
	oldPath = strings.ReplaceAll(oldPath, "\\", "/")
	if !strings.HasPrefix(oldPath, "/") {
		oldPath = "/" + oldPath
	}
	newPath = strings.ReplaceAll(newPath, "\\", "/")
	if !strings.HasPrefix(newPath, "/") {
		newPath = "/" + newPath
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
	req := c.client.R().SetContext(ctx).SetBody(reqData).SetMethod(http.MethodPost).SetResult(result)
	// 响应丢失时操作可能已生效，不自动重发写入；认证恢复沿用客户端逻辑。
	_, err := c.doRequest("/api/fs/copy", req, MakeRequestConfig(0, 0, 0))
	if err != nil {
		return nil, err
	}
	if result.Code != 200 {
		return nil, fmt.Errorf("%s", result.Message)
	}
	taskIDs := make([]string, 0, len(result.Data.Tasks))
	for _, task := range result.Data.Tasks {
		taskIDs = append(taskIDs, task.ID)
	}
	return taskIDs, nil
}

// RenameNoReplace 使用单文件接口拒绝已有同名目标，不改变刮削使用的 Rename 语义。
// ponytail: 上游先检查再改名；跨客户端的原子不覆盖保证需由存储驱动实现。
func (c *Client) RenameNoReplace(path, newName string) error {
	return c.RenameNoReplaceContext(context.Background(), path, newName)
}

// RenameNoReplaceContext 使用单文件接口拒绝已有同名目标并响应调用方取消。
func (c *Client) RenameNoReplaceContext(ctx context.Context, path, newName string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	path = strings.ReplaceAll(path, "\\", "/")
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	data := struct {
		Path      string `json:"path"`
		Name      string `json:"name"`
		Overwrite bool   `json:"overwrite"`
	}{Path: path, Name: newName}
	result := &Resp[any]{}
	req := c.client.R().SetContext(ctx).SetBody(data).SetMethod(http.MethodPost).SetResult(result)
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
	path = strings.ReplaceAll(path, "\\", "/")
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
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
	req := c.client.R().SetContext(ctx).SetBody(reqData).SetMethod(http.MethodPost).SetResult(result)
	_, err := c.doRequest("/api/fs/batch_rename", req, nil)
	if err != nil {
		return err
	}
	if result.Code != 200 {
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

func (c *Client) deleteFiles(ctx context.Context, path string, names []string, options *RequestConfig) error {
	if ctx == nil {
		ctx = context.Background()
	}
	path = strings.ReplaceAll(path, "\\", "/")
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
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
	req := c.client.R().SetContext(ctx).SetBody(reqData).SetMethod(http.MethodPost).SetResult(result)
	_, err := c.doRequest("/api/fs/remove", req, options)
	if err != nil {
		return err
	}
	if result.Code != 200 {
		return fmt.Errorf("%s", result.Message)
	}
	return nil
}
