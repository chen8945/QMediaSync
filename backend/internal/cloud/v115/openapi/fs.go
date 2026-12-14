package v115open

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	stdpath "path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	cloudtypes "qmediasync/internal/cloudkit/types"
	"qmediasync/internal/helpers"
)

type FileType = cloudtypes.FileType

const (
	TypeFile = cloudtypes.TypeFile
	TypeDir  = cloudtypes.TypeDir
)

type FileParentPath struct {
	Name   string      `json:"name"` // 父目录名
	FileId json.Number `json:"cid"`
}

type FileDetailPath = cloudtypes.PathSegment

type File struct {
	FileId       string      `json:"fid"`  // 文件 ID
	Aid          string      `json:"aid"`  // 文件的状态，aid 的别名。1 正常，7 删除（回收站），120 彻底删除
	Pid          string      `json:"pid"`  // 父文件夹 ID
	FileCategory FileType    `json:"fc"`   // 文件类型 0 文件夹 1 文件
	FileName     string      `json:"fn"`   // 文件名
	PickCode     string      `json:"pc"`   // 文件提取码
	Utime        int64       `json:"upt"`  // 修改时间
	Ptime        int64       `json:"uppt"` // 上传时间
	Sha1         string      `json:"sha1"` // 文件 SHA1
	FileSize     int64       `json:"fs"`   // 文件大小
	Fta          string      `json:"fta"`  // 文件状态 0/2 未上传完成，1 已上传完成
	Ico          string      `json:"ico"`  // 文件后缀名
	VImg         string      `json:"v_img"`
	Thumbnail    string      `json:"thumb"`     // 图片缩略图
	Uo           string      `json:"uo"`        // 原图地址
	PlayLong     json.Number `json:"play_long"` // 视频时长，-1 表示正在统计，其他值是时长，单位秒
}

// ModifiedAt 返回 115 列表响应中的官方修改时间，缺失时回退上传时间。
func (f File) ModifiedAt() int64 {
	if f.Utime > 0 {
		return f.Utime
	}
	return f.Ptime
}

type FileListResp struct {
	Order *string `json:"order,omitempty"`
	IsAsc *int    `json:"is_asc,omitempty"`
	RespBaseBool[[]File]
	Count    int              `json:"count"`
	SysCount int              `json:"sys_count"`
	Limit    json.Number      `json:"limit"`
	Offset   json.Number      `json:"offset"`
	Path     []FileParentPath `json:"path"`
	PathStr  string           `json:"path_str"` // 完整路径字符串
}

type FileDetail struct {
	Count        json.Number      `json:"count"`          // 包含文件总数量
	FileSize     string           `json:"size"`           // 文件夹或文件大小，字符串如："10 GB"
	FileSizeByte int64            `json:"size_byte"`      // 大小的字节表示
	FolderCount  json.Number      `json:"folder_count"`   // 子文件夹的数量
	PlayLong     json.Number      `json:"play_long"`      // 视频时长，-1 表示正在统计，其他值是时长，单位秒
	ShowPlayLong json.Number      `json:"show_play_long"` // 是否展示视频时长
	Ptime        string           `json:"ptime"`          // 上传时间
	Utime        string           `json:"utime"`          // 修改时间
	FileName     string           `json:"file_name"`      // 文件名称
	PickCode     string           `json:"pick_code"`      // 提取码
	Sha1         string           `json:"sha1"`           // 文件的 SHA1 值，秒传用
	FileId       string           `json:"file_id"`        // 文件 ID
	OpenTime     json.Number      `json:"open_time"`      // 文件最近打开时间
	IsMark       string           `json:"is_mark"`        // 是否星标
	FileCategory FileType         `json:"file_category"`  // 类型，1-文件，0-文件夹
	Paths        []FileDetailPath `json:"paths"`          // 父目录
	Path         string           `json:"path"`           // 完整路径
}

// ModifiedAt 返回 115 详情响应中的官方修改时间，缺失或无效时回退上传时间。
func (d FileDetail) ModifiedAt() int64 {
	if mtime := helpers.StringToInt64(d.Utime); mtime > 0 {
		return mtime
	}
	return helpers.StringToInt64(d.Ptime)
}

type MkDirData struct {
	FileName string `json:"file_name"`
	FileId   string `json:"file_id"`
}

type FileListOptions struct {
	// CustomOrder 为空保持旧行为；0 跟随网盘，1 文件夹置顶，2 混排。
	CustomOrder *int
	Order       string
	Asc         string
}

// CopyCandidate 是复制响应中可解析的候选身份，调用方仍须核对目标目录和文件内容。
type CopyCandidate struct {
	FileID   string
	PickCode string
}

// CopyResult 保留复制接口的原始 data；官方尚未约定数组元素的完整结构。
type CopyResult struct {
	Candidates []CopyCandidate
	Data       json.RawMessage
}

func (d *FileDetail) GetFullPath() string {
	// 生成完整路径
	baseDir := make([]string, 0, len(d.Paths))
	for _, item := range d.Paths {
		if item.FileId == "0" {
			baseDir = append(baseDir, "")
		} else {
			baseDir = append(baseDir, item.Name)
		}
	}
	return strings.Join(baseDir, "/")
}

// 查询文件（夹）列表
// 要查询的父目录 CID，0 是根目录
// showCur bool true-只显示当前目录下的列表，false-查询当前目录以及子目录内的所有列表
// offset 和 limit 搭配实现分页，limit 最大 1150
func (c *OpenClient) GetFsList(
	ctx context.Context,
	fileId string,
	showCur, includeDirWhenFiltering, showDir bool,
	offset, limit int,
) (*FileListResp, error) {
	return c.GetFsListWithOptions(ctx, fileId, showCur, includeDirWhenFiltering, showDir, offset, limit, FileListOptions{})
}

func (c *OpenClient) GetFsListWithOptions(
	ctx context.Context,
	fileId string,
	showCur, includeDirWhenFiltering, showDir bool,
	offset, limit int,
	options FileListOptions,
) (*FileListResp, error) {
	data := make(map[string]string)
	data["cid"] = fileId
	if limit != 0 {
		data["limit"] = helpers.IntToString(limit)
	}
	if offset != 0 {
		data["offset"] = helpers.IntToString(offset)
	}
	// 是否只显示当前目录下的列表
	if showCur {
		data["cur"] = "1"
	}
	// 筛选时包含目录；stdir=1 不保证只返回目录。
	if includeDirWhenFiltering {
		data["stdir"] = "1"
	}
	// 是否在文件列表中显示文件夹
	if showDir {
		data["show_dir"] = "1"
	}
	if options.CustomOrder != nil && (*options.CustomOrder < 0 || *options.CustomOrder > 2) {
		return nil, fmt.Errorf("custom_order 必须为 0、1 或 2")
	}
	if options.CustomOrder != nil && *options.CustomOrder == 0 && (options.Order != "" || options.Asc != "") {
		return nil, fmt.Errorf("跟随网盘时不能指定排序字段或方向")
	}
	if options.Order != "" {
		data["o"] = options.Order
	}
	if options.Asc != "" {
		data["asc"] = options.Asc
	}
	if options.CustomOrder != nil {
		data["custom_order"] = strconv.Itoa(*options.CustomOrder)
	} else if options.Order != "" || options.Asc != "" {
		// 显式启用自定义排序，否则 115 会沿用网盘记忆规则。
		data["custom_order"] = "1"
	}
	url := fmt.Sprintf("%s/open/ufile/files", OPEN_BASE_URL)
	req := newOpenAPIRequest(http.MethodGet).setQueryParams(data)
	_, respBytes, err := c.doAuthRequest(ctx, url, req, MakeRequestConfig(3, 1, 15), nil)
	if err != nil {
		helpers.V115Log.Errorf("调用 115 文件列表接口失败：错误类型=%T", err)
		return nil, err
	}
	// 解码
	respData := FileListResp{}
	jsonErr := json.Unmarshal(respBytes, &respData)
	if jsonErr != nil {
		jsonErr = helpers.WithLogSecrets(jsonErr, requestLogSecrets(req)...)
		helpers.V115Log.Errorf("解析文件列表接口响应失败，原因=%q", helpers.SafeLogError(jsonErr))
		return nil, jsonErr
	}
	if !respData.State || respData.Code != 0 || respData.Errno != 0 {
		return nil, helpers.WithLogSecrets(NewOpenAPIResponseError(respData.Code, respData.Errno, respData.Message, respData.Error, "115 文件列表请求失败"), requestLogSecrets(req)...)
	}
	var envelope struct {
		Count *int            `json:"count"`
		Data  json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(respBytes, &envelope); err != nil {
		return nil, err
	}
	if envelope.Count == nil || *envelope.Count < 0 || len(envelope.Data) == 0 || (respData.Data == nil && *envelope.Count != 0) {
		return nil, fmt.Errorf("115 目录响应缺少完整 data 或 count")
	}
	// 生成路径字符串
	pathStr := make([]string, 0, len(respData.Path))
	for _, item := range respData.Path {
		if item.FileId == "0" {
			continue
		}
		pathStr = append(pathStr, item.Name)
	}
	respData.PathStr = filepath.ToSlash(filepath.Join(pathStr...))
	pathStr = nil
	return &respData, nil
}

// 根据路径查询详情
// POST 域名 + /open/folder/get_info
func (c *OpenClient) GetFsDetailByPath(ctx context.Context, path string) (*FileDetail, error) {
	// 先将路径中的反斜杠替换为正斜杠并规整路径，拦截根目录查询。
	normalized := strings.ReplaceAll(path, "\\", "/")
	cleaned := stdpath.Clean("/" + normalized)
	if cleaned == "/" {
		return nil, fmt.Errorf("不能查询根目录的详情")
	}
	path = cleaned
	data := make(map[string]string)
	data["path"] = path
	helpers.V115Log.Infof("调用文件详情接口，path：%s", path)
	url := fmt.Sprintf("%s/open/folder/get_info", OPEN_BASE_URL)
	req := newOpenAPIRequest(http.MethodPost).setFormData(data)
	_, bodyBytes, err := c.doAuthRequest(ctx, url, req, MakeRequestConfig(3, 1, 60), nil)
	if err != nil {
		err = deletionDetailAbsenceError(bodyBytes, err)
		if !c.playback || !IsAlreadyDeleted(err) {
			helpers.V115Log.Errorf("调用文件详情接口失败：错误类型=%T", err)
		}
		return nil, err
	}
	var resp struct {
		State   json.RawMessage `json:"state"`
		Code    int             `json:"code"`
		Errno   int             `json:"errno"`
		Message string          `json:"message"`
		Error   string          `json:"error"`
		Data    json.RawMessage `json:"data"`
	}
	bodyErr := json.Unmarshal(bodyBytes, &resp)
	if bodyErr != nil {
		bodyErr = helpers.WithLogSecrets(bodyErr, requestLogSecrets(req)...)
		helpers.V115Log.Errorf("解析文件详情接口响应失败，原因=%q", helpers.SafeLogError(bodyErr))
		return nil, bodyErr
	}
	state := strings.TrimSpace(string(resp.State))
	if (state != "true" && state != "1") || resp.Code != 0 || resp.Errno != 0 {
		err := helpers.WithLogSecrets(NewOpenAPIResponseError(resp.Code, resp.Errno, resp.Message, resp.Error, "115 文件详情未成功"), requestLogSecrets(req)...)
		return nil, deletionDetailAbsenceError(bodyBytes, err)
	}
	// 路径查询可能成功返回空数组，只能要求调用方补查，不能据此确认删除。
	if len(resp.Data) > 0 && resp.Data[0] == '[' {
		var items []json.RawMessage
		if err := json.Unmarshal(resp.Data, &items); err != nil {
			return nil, fmt.Errorf("解析 115 文件详情失败：%w", err)
		}
		if len(items) == 0 {
			return nil, ErrEmptyPathDetail
		}
		return nil, fmt.Errorf("115 文件详情格式错误")
	}
	respData := &FileDetail{}
	if err := json.Unmarshal(resp.Data, respData); err != nil {
		return nil, fmt.Errorf("解析 115 文件详情失败：%w", err)
	}
	if respData.FileId == "" {
		return nil, fmt.Errorf("115 返回空数据")
	}
	// 拼接 Path
	pathStr := make([]string, 0, len(respData.Paths))
	for _, item := range respData.Paths {
		if item.FileId == "0" {
			continue
		}
		pathStr = append(pathStr, item.Name)
	}
	respData.Path = filepath.ToSlash(filepath.Join(pathStr...))
	return respData, nil
}

// 根据 CID 查询详情
// GET 域名 + /open/folder/get_info
func (c *OpenClient) GetFsDetailByCid(ctx context.Context, fileId string) (*FileDetail, error) {
	return c.getFsDetailByCid(ctx, fileId, false)
}

// GetFsDetailByCidForDeletion 查询删除目标原 ID，明确不存在时直接返回缺失错误。
func (c *OpenClient) GetFsDetailByCidForDeletion(ctx context.Context, fileID string) (*FileDetail, error) {
	return c.getFsDetailByCid(ctx, fileID, true)
}

func (c *OpenClient) getFsDetailByCid(ctx context.Context, fileId string, forDeletion bool) (*FileDetail, error) {
	if fileId == "" {
		return nil, fmt.Errorf("文件 ID 不能为空")
	}
	data := make(map[string]string)
	data["file_id"] = fileId
	url := fmt.Sprintf("%s/open/folder/get_info", OPEN_BASE_URL)
	req := newOpenAPIRequest(http.MethodGet).setQueryParams(data)
	var respData *FileDetail = &FileDetail{}
	options := MakeRequestConfig(3, 1, 60)
	if forDeletion {
		options.DeletionDetail = true
		options.RetryIf = func(err error) bool { return !IsAlreadyDeleted(err) }
	}
	_, bodyBytes, err := c.doAuthRequest(ctx, url, req, options, respData)
	if err != nil {
		if forDeletion {
			err = deletionDetailAbsenceError(bodyBytes, err)
		}
		if (!c.playback && !forDeletion) || !IsAlreadyDeleted(err) {
			helpers.V115Log.Errorf("调用文件详情接口失败：错误类型=%T", err)
		}
		return nil, err
	}
	resp := &RespBaseBool[json.RawMessage]{}
	// helpers.V115Log.Debugf("调用文件详情接口，fileId：%s => %s", fileId, string(bodyBytes))
	bodyErr := json.Unmarshal(bodyBytes, resp)
	if bodyErr != nil {
		bodyErr = helpers.WithLogSecrets(bodyErr, requestLogSecrets(req)...)
		helpers.V115Log.Errorf("解析文件详情接口响应失败，原因=%q", helpers.SafeLogError(bodyErr))
		return respData, bodyErr
	}
	if !resp.State || resp.Code != 0 || resp.Errno != 0 {
		// helpers.V115Log.Errorf("文件 %s 不存在：%v", fileId, err)
		err := helpers.WithLogSecrets(NewOpenAPIResponseError(resp.Code, resp.Errno, resp.Message, resp.Error, "115 文件详情未成功"), requestLogSecrets(req)...)
		if forDeletion {
			err = deletionDetailAbsenceError(bodyBytes, err)
		}
		return nil, err
	}
	if respData.FileId == "" {
		return nil, fmt.Errorf("115 返回空数据")
	}
	// 拼接 Path
	pathStr := make([]string, 0, len(respData.Paths))
	for _, item := range respData.Paths {
		if item.FileId == "0" {
			continue
		}
		pathStr = append(pathStr, item.Name)
	}
	respData.Path = filepath.ToSlash(filepath.Join(pathStr...))
	// helpers.AppLogger.Infof("文件 %s 详情中的文件名：%s", fileId, respData.FileName)
	return respData, nil
}

// 删除缺失必须有明确失败标记，矛盾或不完整响应不能保留可匹配的 absent 错误链。
func deletionDetailAbsenceError(body []byte, err error) error {
	if !IsAlreadyDeleted(err) {
		return err
	}
	var response struct {
		State json.RawMessage `json:"state"`
		Code  int             `json:"code"`
		Errno int             `json:"errno"`
	}
	if jsonErr := json.Unmarshal(body, &response); jsonErr != nil {
		return fmt.Errorf("115 网盘未能确认文件是否已删除：%w", jsonErr)
	}
	state := strings.TrimSpace(string(response.State))
	if (state != "false" && state != "0") ||
		(response.Code != 0 && response.Errno != 0 && response.Code != response.Errno) {
		return fmt.Errorf("115 网盘返回的删除结果不明确，需要重新确认")
	}
	return err
}

func isPositive115NumericID(value string) bool {
	if value == "" || strings.Trim(value, "0") == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

func normalizeMutable115FileID(fileID string) (string, error) {
	trimmed := strings.TrimSpace(fileID)
	if !isPositive115NumericID(trimmed) {
		return "", fmt.Errorf("115 操作文件 ID 无效或指向根目录")
	}
	return trimmed, nil
}

func normalizeMutable115FileIDs(fileIDs []string) ([]string, error) {
	if len(fileIDs) == 0 {
		return nil, fmt.Errorf("115 操作文件 ID 列表不能为空")
	}
	normalized := make([]string, 0, len(fileIDs))
	for _, id := range fileIDs {
		trimmed, err := normalizeMutable115FileID(id)
		if err != nil {
			return nil, err
		}
		normalized = append(normalized, trimmed)
	}
	return normalized, nil
}

// 重命名
// Path：POST 域名 + /open/ufile/update
func (c *OpenClient) ReName(ctx context.Context, fileId string, newName string) (bool, error) {
	normalizedID, err := normalizeMutable115FileID(fileId)
	if err != nil {
		return false, err
	}
	data := make(map[string]string)
	data["file_id"] = normalizedID
	data["file_name"] = newName
	url := fmt.Sprintf("%s/open/ufile/update", OPEN_BASE_URL)
	req := newOpenAPIRequest(http.MethodPost).setFormData(data)
	respData := RespBaseBool[any]{}
	_, respBytes, err := c.doAuthRequest(ctx, url, req, MakeRequestConfig(0, 0, 0), nil)
	if err != nil {
		helpers.V115Log.Errorf("调用文件更新接口失败：错误类型=%T", err)
		return false, err
	}
	jsonErr := json.Unmarshal(respBytes, &respData)
	if jsonErr != nil {
		helpers.V115Log.Errorf("重命名 %s => %s 失败，原因=%q", normalizedID, newName, helpers.SafeLogError(jsonErr, requestLogSecrets(req)...))
		return false, helpers.WithLogSecrets(jsonErr, requestLogSecrets(req)...)
	}
	if !respData.State || respData.Code != 0 || respData.Errno != 0 {
		helpers.V115Log.Errorf("重命名 %s => %s 失败", normalizedID, newName)
		return false, helpers.WithLogSecrets(NewOpenAPIResponseError(respData.Code, respData.Errno, respData.Message, respData.Error, "115 重命名文件失败"), requestLogSecrets(req)...)
	}

	return respData.State, nil
}

// 批量移动文件（夹）
// POST 域名 + /open/ufile/move
// 多个文件用半角逗号分隔
func (c *OpenClient) Move(ctx context.Context, fileIds []string, toFileId string) (bool, error) {
	normalizedIDs, err := normalizeMutable115FileIDs(fileIds)
	if err != nil {
		return false, err
	}
	toFileId = strings.TrimSpace(toFileId)
	if toFileId == "" {
		return false, fmt.Errorf("115 目标目录 ID 不能为空")
	}
	data := make(map[string]string)
	data["file_ids"] = strings.Join(normalizedIDs, ",")
	data["to_cid"] = toFileId
	url := fmt.Sprintf("%s/open/ufile/move", OPEN_BASE_URL)
	req := newOpenAPIRequest(http.MethodPost).setFormData(data)
	respData := RespBaseBool[any]{}
	_, respBytes, err := c.doAuthRequest(ctx, url, req, MakeRequestConfig(0, 0, 0), nil)
	if err != nil {
		helpers.V115Log.Errorf("调用文件移动接口失败：错误类型=%T", err)
		return false, err
	}
	jsonErr := json.Unmarshal(respBytes, &respData)
	if jsonErr != nil {
		helpers.V115Log.Errorf("移动文件失败：%+v => %s，原因=%q", normalizedIDs, toFileId, helpers.SafeLogError(jsonErr, requestLogSecrets(req)...))
		return false, helpers.WithLogSecrets(jsonErr, requestLogSecrets(req)...)
	}
	if !respData.State || respData.Code != 0 || respData.Errno != 0 {
		helpers.V115Log.Errorf("移动文件失败：%+v => %s", normalizedIDs, toFileId)
		return false, helpers.WithLogSecrets(NewOpenAPIResponseError(respData.Code, respData.Errno, respData.Message, respData.Error, "115 移动文件失败"), requestLogSecrets(req)...)
	}
	return respData.State, nil
}

// 批量复制文件（夹）
// POST 域名 + /open/ufile/copy
// 多个文件用半角逗号分隔
func (c *OpenClient) Copy(ctx context.Context, fileIds []string, toFileId string, overwrite bool) (bool, error) {
	resp, err := c.copyFiles(ctx, fileIds, toFileId, overwrite)
	if err != nil {
		return false, err
	}
	return resp.State, nil
}

// CopyWithResult 复制文件并保留候选新文件身份，allowDuplicates 为 true 时发送 nodupli=0。
func (c *OpenClient) CopyWithResult(ctx context.Context, fileIDs []string, targetID string, allowDuplicates bool) (*CopyResult, error) {
	resp, err := c.copyFiles(ctx, fileIDs, targetID, allowDuplicates)
	if err != nil {
		return nil, err
	}
	result := &CopyResult{Data: resp.Data}
	var entries []json.RawMessage
	if err := json.Unmarshal(resp.Data, &entries); err != nil {
		return result, nil
	}
	for _, entry := range entries {
		var fields struct {
			FileID   json.RawMessage `json:"file_id"`
			PickCode string          `json:"pick_code"`
		}
		candidate := CopyCandidate{}
		if err := json.Unmarshal(entry, &fields); err == nil && len(fields.FileID) > 0 {
			candidate.FileID = copyFileID(fields.FileID)
			candidate.PickCode = fields.PickCode
		} else {
			candidate.FileID = copyFileID(entry)
		}
		if candidate.FileID != "" {
			result.Candidates = append(result.Candidates, candidate)
		}
	}
	return result, nil
}

func copyFileID(raw json.RawMessage) string {
	var id json.Number
	if err := json.Unmarshal(raw, &id); err != nil {
		return ""
	}
	value := id.String()
	if !isPositive115NumericID(value) {
		return ""
	}
	return value
}

func (c *OpenClient) copyFiles(ctx context.Context, fileIDs []string, targetID string, allowDuplicates bool) (*RespBaseBool[json.RawMessage], error) {
	normalizedIDs, err := normalizeMutable115FileIDs(fileIDs)
	if err != nil {
		return nil, err
	}
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		return nil, fmt.Errorf("复制目标目录 ID 不能为空")
	}
	data := make(map[string]string)
	data["file_id"] = strings.Join(normalizedIDs, ",")
	data["pid"] = targetID
	if allowDuplicates {
		data["nodupli"] = "0"
	} else {
		data["nodupli"] = "1"
	}
	url := fmt.Sprintf("%s/open/ufile/copy", OPEN_BASE_URL)
	req := newOpenAPIRequest(http.MethodPost).setFormData(data)
	respData := RespBaseBool[json.RawMessage]{}
	_, respBytes, err := c.doAuthRequest(ctx, url, req, MakeRequestConfig(0, 0, 0), nil)
	secrets := requestLogSecrets(req)
	if err != nil {
		helpers.V115Log.Errorf("调用文件复制接口失败：错误类型=%T", err)
		return nil, err
	}
	jsonErr := json.Unmarshal(respBytes, &respData)
	if jsonErr != nil {
		return nil, helpers.WithLogSecrets(jsonErr, secrets...)
	}
	if !respData.State || respData.Code != 0 || respData.Errno != 0 {
		return nil, helpers.WithLogSecrets(NewOpenAPIResponseError(respData.Code, respData.Errno, respData.Message, respData.Error, "115 文件复制失败"), secrets...)
	}
	return &respData, nil
}

// 批量删除文件（夹）
// POST 域名 + /open/ufile/delete
// 多个文件用半角逗号分隔
func (c *OpenClient) Del(ctx context.Context, fileIds []string, parentFileId string) (bool, error) {
	return c.deleteFiles(ctx, fileIds, parentFileId, MakeRequestConfig(0, 0, 0))
}

// DelOnce 只发送一次删除；未知结果必须由调用方核验原身份后重试。
func (c *OpenClient) DelOnce(ctx context.Context, fileIds []string, parentFileId string) (bool, error) {
	options := DefaultRequestConfig()
	options.MaxRetries = 0
	return c.deleteFiles(ctx, fileIds, parentFileId, options)
}

// DelOnceGuarded 在队列等待结束后重新核验再发送一次删除，核验失败时不发送。
// beforeDelete 不得等待同一个 115 请求队列，避免占用 worker 后相互等待。
func (c *OpenClient) DelOnceGuarded(ctx context.Context, fileIDs []string, parentID string, beforeDelete func() error) (bool, error) {
	options := DefaultRequestConfig()
	options.MaxRetries = 0
	options.BeforeSend = beforeDelete
	options.RetryIf = func(error) bool { return false }
	return c.deleteFiles(ctx, fileIDs, parentID, options)
}

func (c *OpenClient) deleteFiles(ctx context.Context, fileIds []string, parentFileId string, options *RequestConfig) (ok bool, err error) {
	normalizedIDs, err := normalizeMutable115FileIDs(fileIds)
	if err != nil {
		return false, err
	}
	started := time.Now()
	data := make(map[string]string)
	data["file_ids"] = strings.Join(normalizedIDs, ",")
	if parentFileId != "" {
		data["parent_id"] = parentFileId
	}
	url := fmt.Sprintf("%s/open/ufile/delete", OPEN_BASE_URL)
	req := newOpenAPIRequest(http.MethodPost).setFormData(data)
	respData := RespBaseBool[any]{}
	response, respBytes, err := c.doAuthRequest(ctx, url, req, options, nil)
	defer func() { err = helpers.WithLogSecrets(err, requestLogSecrets(req)...) }()
	// 只记录数值和固定类别，不把上游错误消息、URL 或响应正文带入诊断。
	defer func() {
		if err == nil || helpers.V115Log == nil || c.playback && IsAlreadyDeleted(err) {
			return
		}
		var diagnostic RespBaseBool[json.RawMessage]
		parsed := len(respBytes) > 0 && json.Unmarshal(respBytes, &diagnostic) == nil
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		apiErr, isAPI := errors.AsType[*OpenAPIError](err)
		if isAPI {
			if status == 0 {
				status = apiErr.HTTPStatus
			}
			if !parsed {
				diagnostic.Code = apiErr.Code
			}
		}
		networkErr, network := errors.AsType[net.Error](err)
		category := "请求失败或发送前拒绝"
		switch {
		case errors.Is(err, context.Canceled):
			category = "已取消"
		case errors.Is(err, context.DeadlineExceeded) || network && networkErr.Timeout():
			category = "超时"
		case status == 429 || IsRateLimited(err):
			category = "限流"
		case status != 0 && (status < 200 || status >= 300):
			category = "HTTP 错误"
		case network:
			category = "网络错误"
		case len(respBytes) > 0 && !parsed:
			category = "响应解析失败"
		case IsDeletionBusy(err):
			category = "上一项删除尚未完成"
		case isAPI || parsed:
			category = "业务拒绝"
		}
		helpers.V115Log.Errorf("115 删除诊断：调用文件删除接口失败，账号=%d，file_ids=%.512q，parent_id=%.128q，类别=%s，HTTP=%d，响应可解析=%t，state=%t，code=%d，errno=%d，耗时_ms=%d",
			c.AccountId, strings.Join(fileIds, ","), parentFileId, category, status, parsed, diagnostic.State, diagnostic.Code, diagnostic.Errno, time.Since(started).Milliseconds())
	}()
	if err != nil {
		return false, err
	}
	if response == nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return false, fmt.Errorf("115 删除响应 HTTP 状态异常")
	}
	jsonErr := json.Unmarshal(respBytes, &respData)
	if jsonErr != nil {
		return false, jsonErr
	}
	if !respData.State || respData.Code != 0 || respData.Errno != 0 {
		return false, NewOpenAPIResponseError(respData.Code, respData.Errno, respData.Message, respData.Error, "115 未确认删除成功")
	}
	return respData.State, nil
}

// 新建文件夹
// POST 域名 + /open/folder/add
func (c *OpenClient) MkDir(ctx context.Context, parentFileId string, fileName string) (string, error) {
	data := make(map[string]string)
	data["file_name"] = fileName
	data["pid"] = parentFileId
	url := fmt.Sprintf("%s/open/folder/add", OPEN_BASE_URL)
	req := newOpenAPIRequest(http.MethodPost).setFormData(data)
	respData := &MkDirData{}
	_, respBytes, err := c.doAuthRequest(ctx, url, req, MakeRequestConfig(0, 0, 0), respData)
	if err != nil {
		helpers.V115Log.Errorf("调用新建文件夹接口失败：错误类型=%T", err)
		return "", err
	}
	resp := RespBaseBool[json.RawMessage]{}
	jsonErr := json.Unmarshal(respBytes, &resp)
	if jsonErr != nil {
		helpers.V115Log.Errorf("解析新建文件夹响应失败，原因=%q", helpers.SafeLogError(jsonErr, requestLogSecrets(req)...))
		return "", helpers.WithLogSecrets(jsonErr, requestLogSecrets(req)...)
	}
	if !resp.State || resp.Code != 0 || resp.Errno != 0 {
		helpers.V115Log.Errorf("新建文件夹失败")
		return "", helpers.WithLogSecrets(NewOpenAPIResponseError(resp.Code, resp.Errno, resp.Message, resp.Error, "115 新建文件夹失败"), requestLogSecrets(req)...)
	}
	if strings.TrimSpace(respData.FileId) == "" {
		helpers.V115Log.Errorf("新建文件夹失败：返回目录 ID 为空")
		return "", helpers.WithLogSecrets(fmt.Errorf("115 新建文件夹未返回有效目录 ID"), requestLogSecrets(req)...)
	}
	return respData.FileId, nil
}
