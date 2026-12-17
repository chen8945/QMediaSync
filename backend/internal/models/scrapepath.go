package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"

	"github.com/robfig/cron/v3"
	"gorm.io/gorm"
)

type MediaType string

const (
	MediaTypeMovie  MediaType = "movie"  // 电影
	MediaTypeTvShow MediaType = "tvshow" // 剧集
	MediaTypeOther  MediaType = "other"  // 其他，无法刮削
)

type RenameType string

const (
	RenameTypeHardSymlink RenameType = "hard_symlink" // 硬链接
	RenameTypeSoftSymlink RenameType = "soft_symlink" // 软链接
	RenameTypeMove        RenameType = "move"         // 移动
	RenameTypeCopy        RenameType = "copy"         // 复制
	RenameTypeSame        RenameType = "same"         // 不整理
)

type ScrapeFile struct {
	FileName string `json:"file_name"` // 文件名
	FileId   string `json:"file_id"`   // 文件 ID
	Pid      string `json:"pid"`       // 文件夹 ID
	Path     string `json:"path"`      // 文件路径
	PickCode string `json:"pick_code"` // 视频文件识别码
	IsDir    bool   `json:"is_dir"`    // 是否是目录
}

type ScrapeType string

const (
	ScrapeTypeOnly            ScrapeType = "only_scrape"       // 仅刮削
	ScrapeTypeScrapeAndRename ScrapeType = "scrape_and_rename" // 刮削和整理
	ScrapeTypeOnlyRename      ScrapeType = "only_rename"       // 仅整理
)

var SubtitleExtArr = []string{".ass", ".srt", ".ssa", ".vtt", ".sup", ".idx", ".sub"}
var ImageExtArr = []string{".jpg", ".png", ".jpeg", ".gif"}
var AllowdExtArr = append(SubtitleExtArr, append(ImageExtArr, []string{".nfo", ".mp3", ".flac", ".aas"}...)...)

// 刮削目录
// 开启分类最终路径为：DestPath/Category/文件夹名称模板/文件名称模板
// 关闭分类最终路径为：DestPath/文件夹名称模板/文件名称模板
type ScrapePath struct {
	BaseModel
	AccountId             uint       `json:"account_id" form:"account_id"`                                                                  // 账号 ID
	SourceType            SourceType `json:"source_type" form:"source_type"`                                                                // 同步路径类型
	MediaType             MediaType  `json:"media_type" form:"media_type"`                                                                  // 媒体类型
	SourcePath            string     `json:"source_path" form:"source_path"`                                                                // 源路径，绝对路径
	SourcePathId          string     `json:"source_path_id" form:"source_path_id"`                                                          // 源路径 ID，如果是 115 则是 FileId，如果是本地则为空字符串，如果是 OpenList 则是远程路径 ID
	DestPath              string     `json:"dest_path" form:"dest_path"`                                                                    // 目标路径，绝对路径
	DestPathId            string     `json:"dest_path_id" form:"dest_path_id"`                                                              // 目标路径 ID，如果是 115 则是 FileId，如果是本地则为空字符串，如果是 OpenList 则是远程路径 ID
	ScrapeType            ScrapeType `json:"scrape_type" form:"scrape_type"`                                                                // 刮削类型
	RenameType            RenameType `json:"rename_type" form:"rename_type"`                                                                // 重命名类型，非本地仅支持移动重命名
	FolderNameTemplate    string     `json:"folder_name_template" form:"folder_name_template"`                                              // 文件夹名称模板，支持{{title}}、{{year}}、{{season}}、{{episode}}
	FileNameTemplate      string     `json:"file_name_template" form:"file_name_template"`                                                  // 文件名称模板，支持{{title}}、{{year}}、{{season}}、{{episode}}
	DeletedKeyword        string     `json:"-" form:"-" gorm:"column:delete_keywords_json"`                                                 // 要删除的关键词，JSON 字符串数组，识别时会将数组中包含的关键字全部替换为空字符串
	DeleteKeyword         []string   `json:"delete_keyword" form:"delete_keyword" gorm:"-"`                                                 // 要删除的关键词，字符串数组，识别时会将数组中包含的关键字全部替换为空字符串
	EnableCategory        bool       `json:"enable_category" form:"enable_category" gorm:"column:category_enabled"`                         // 是否启用分类，开启时会根据分类名称创建文件夹
	VideoExt              string     `json:"-" form:"-" gorm:"column:video_exts_json"`                                                      // 视频文件扩展名，JSON 字符串数组，例如："[\"mp4\",\"mkv\",\"avi\"]"
	VideoExtList          []string   `json:"video_ext_list" form:"video_ext_list" gorm:"-"`                                                 // 视频文件扩展名列表，字符串数组，例如：["mp4","mkv","avi"]
	MinVideoSizeBytes     int64      `json:"min_video_size_bytes" form:"min_video_size_bytes" gorm:"column:min_video_size_bytes;default:0"` // 最小视频文件大小，单位字节，默认值为 0，即不限制最小文件大小
	ExcludeNoImageActor   bool       `json:"exclude_no_image_actor" form:"exclude_no_image_actor"`                                          // 是否排除没有图片的演员，开启时会将没有图片的演员从演员列表中排除
	EnableAi              AiAction   `json:"enable_ai" form:"enable_ai" gorm:"column:ai_mode"`                                              // 是否启用 AI 识别，开启时会使用 AI 识别视频文件的元数据
	AiPrompt              string     `json:"ai_prompt" form:"ai_prompt"`                                                                    // AI 识别提示词，用于自定义 AI 识别的元数据
	ForceDeleteSourcePath bool       `json:"force_delete_source_path" form:"force_delete_source_path"`                                      // 是否强制删除源路径，开启时会强制删除源路径下的所有文件，包括子目录
	EnableCron            bool       `json:"enable_cron" form:"enable_cron" gorm:"column:cron_enabled;default:false"`                       // 是否启用定时任务，开启时会根据定时任务规则定时刮削
	CronExpression        string     `json:"cron_expression" form:"cron_expression"`                                                        // Cron 表达式（如：0 3 * * *）
	CronDescription       string     `json:"cron_description" form:"cron_description"`                                                      // Cron 表达式描述（如：每天 3 点）
	LastCronRunAt         int64      `json:"last_cron_run_at" form:"last_cron_run_at" gorm:"column:last_cron_run_at"`                       // 上次执行时间（Unix 毫秒）
	NextCronRunAt         int64      `json:"next_cron_run_at" form:"next_cron_run_at" gorm:"column:next_cron_run_at"`                       // 下次执行时间（Unix 毫秒）
	EnableFanartTv        bool       `json:"enable_fanart_tv" form:"enable_fanart_tv" gorm:"column:fanart_tv_enabled"`                      // 是否启用 fanart.tv，开启时会从 fanart.tv 下载高清图
	IsScraping            bool       `json:"is_scraping" form:"is_scraping"`                                                                // 是否正在刮削
	MaxThreads            int        `json:"max_threads" form:"max_threads"`                                                                // 刮削最大线程数，默认值为 5
	IsTaskRunning         int        `json:"is_running" form:"-" gorm:"-"`                                                                  // 是否正在运行
	NextRunAt             int64      `json:"next_run_at" form:"-" gorm:"-"`                                                                 // 下次定时执行时间（UTC Unix 毫秒，列表响应现场计算）
	LastScrapeAt          int64      `json:"last_scrape_at" form:"-" gorm:"-"`                                                              // 最近刮削时间（UTC Unix 毫秒，列表响应聚合计算）
	ScrapeSuccessCount    int64      `json:"scrape_success_count" form:"-" gorm:"-"`                                                        // 刮削成功数量（列表响应聚合计算）
	ScrapeFailedCount     int64      `json:"scrape_failed_count" form:"-" gorm:"-"`                                                         // 刮削失败数量（列表响应聚合计算）
}

type ScrapeStrmPath struct {
	BaseModel
	ScrapePathID uint `json:"scrape_path_id" form:"scrape_path_id" gorm:"uniqueIndex:idx_scrape_strm_paths_pair"`                       // 刮削目录 ID
	StrmPathID   uint `json:"strm_path_id" form:"strm_path_id" gorm:"column:sync_path_id;uniqueIndex:idx_scrape_strm_paths_pair;index"` // 同步目录 ID
}

// 添加或者编辑同步目录
// 不能编辑同步源类型、网盘账号、媒体类型
func (m *ScrapePath) Save() error {
	return m.SaveWithDB(db.Db)
}

// SaveWithDB 在调用方事务中保存刮削目录，可与后台待办结果一同提交。
func (m *ScrapePath) SaveWithDB(handle *gorm.DB) error {
	// 转换媒体文件扩展名列表为 JSON 字符串
	if len(m.VideoExtList) == 0 {
		m.VideoExtList = slices.Clone(helpers.DefaultStrmVideoExts)
	}
	mediaExt, err := json.Marshal(m.VideoExtList)
	if err != nil {
		helpers.AppLogger.Errorf("转换视频文件扩展名列表失败：%v", err)
		return err
	}
	m.VideoExt = string(mediaExt)
	// 转换要删除的关键词列表为 JSON 字符串
	if len(m.DeleteKeyword) > 0 {
		keyword, err := json.Marshal(m.DeleteKeyword)
		if err != nil {
			helpers.AppLogger.Errorf("转换要删除的关键词列表失败：%v", err)
			return err
		}
		m.DeletedKeyword = string(keyword)
	} else {
		m.DeletedKeyword = ""
	}

	// 处理 cron 相关字段
	if m.CronExpression != "" {
		// 解析 cron 表达式为描述
		m.CronDescription = m.ParseCronDescription(m.CronExpression)
		// 计算下次执行时间
		nextRun, err := m.GetNextCronRun(m.CronExpression)
		if err == nil {
			m.NextCronRunAt = nextRun.UTC().UnixMilli()
		}
	} else {
		m.NextCronRunAt = 0
	}

	if m.ID == 0 {
		if m.MaxThreads > DEFAULT_LOCAL_MAX_THREADS {
			if m.SourceType != SourceTypeLocal || currentScrapeSettingsForModel().TmdbApiKey == "" {
				// 非本地且没有 TMDB API Key 时，最大线程数只能使用默认值
				m.MaxThreads = DEFAULT_LOCAL_MAX_THREADS
			}
		}
		err := handle.Save(m).Error
		if err != nil {
			helpers.AppLogger.Errorf("添加刮削目录失败：%v", err)
			return err
		}
	} else {
		// 先读取旧数据
		isUpdateCategory := false
		var oldScrapePath ScrapePath
		err := handle.First(&oldScrapePath, m.ID).Error
		if err != nil {
			return err
		}
		if err := oldScrapePath.Decode(); err != nil {
			return err
		}
		if oldScrapePath.DestPathId != m.DestPathId {
			isUpdateCategory = true
		}
		// 特定情况下，只能改小，不能改大
		helpers.AppLogger.Debugf("旧最大线程数：%d", oldScrapePath.MaxThreads)
		helpers.AppLogger.Debugf("新最大线程数：%d", m.MaxThreads)
		helpers.AppLogger.Debugf("是否本地目录：%s", m.SourceType)
		if m.MaxThreads > DEFAULT_LOCAL_MAX_THREADS {
			if oldScrapePath.SourceType != SourceTypeLocal || currentScrapeSettingsForModel().TmdbApiKey == "" {
				// 非本地且没有 TMDB API Key 时，最大线程数只能使用默认值
				m.MaxThreads = DEFAULT_LOCAL_MAX_THREADS
			}
		}
		helpers.AppLogger.Debugf("最大线程数：%d", m.MaxThreads)
		// 只能更新部分字段
		updates := map[string]any{
			"scrape_type":              m.ScrapeType,
			"rename_type":              m.RenameType,
			"source_path":              m.SourcePath,
			"source_path_id":           m.SourcePathId,
			"dest_path":                m.DestPath,
			"dest_path_id":             m.DestPathId,
			"file_name_template":       m.FileNameTemplate,
			"folder_name_template":     m.FolderNameTemplate,
			"delete_keywords_json":     m.DeletedKeyword,
			"category_enabled":         m.EnableCategory,
			"video_exts_json":          m.VideoExt,
			"min_video_size_bytes":     m.MinVideoSizeBytes,
			"ai_prompt":                m.AiPrompt,
			"ai_mode":                  m.EnableAi,
			"exclude_no_image_actor":   m.ExcludeNoImageActor,
			"force_delete_source_path": m.ForceDeleteSourcePath,
			"fanart_tv_enabled":        m.EnableFanartTv,
			"max_threads":              m.MaxThreads,
			"cron_enabled":             m.EnableCron,
			"cron_expression":          m.CronExpression,
			"cron_description":         m.CronDescription,
		}

		// 如果提供了 cron 表达式，则更新 next_cron_run_at
		if m.CronExpression != "" {
			nextRun, err := m.GetNextCronRun(m.CronExpression)
			if err == nil {
				updates["next_cron_run_at"] = nextRun.UTC().UnixMilli()
			}
		}
		helpers.AppLogger.Debugf("更新的数据：%+v", updates)
		if oldScrapePath.ScrapeType != ScrapeTypeOnly && m.ScrapeType == ScrapeTypeOnly {
			updates["dest_path"] = m.SourcePath
		}
		err = handle.Model(&ScrapePath{}).Where("id = ?", m.ID).Updates(updates).Error
		if err != nil {
			helpers.AppLogger.Errorf("更新刮削目录失败：%v", err)
			return err
		}
		// 如果改变了目标目录，则需要重建 Category
		if isUpdateCategory {
			// 将 ScrapePathCategory 表相关的 dest_dir_id 字段清空
			if err := handle.Model(&ScrapePathCategory{}).Where("scrape_path_id = ?", m.ID).Update("dest_dir_id", "").Error; err != nil {
				return err
			}
		}
	}
	return nil
}

func (sp *ScrapePath) GetAccount() (*Account, error) {
	return GetAccountById(sp.AccountId)
}

// BuildScrapeRootPath 计算该刮削目录对应的本地刮削临时根目录路径（不做磁盘或网络 I/O）。
func (sp *ScrapePath) BuildScrapeRootPath() string {
	subDir := "电影或其他"
	if sp.MediaType == MediaTypeTvShow {
		subDir = "电视剧"
	}
	return filepath.Join(helpers.ConfigDir, "tmp", "刮削临时文件", fmt.Sprintf("%d", sp.ID), subDir)
}

func (sp *ScrapePath) GetMaxThreads() int {
	if sp.MaxThreads <= 0 {
		return DEFAULT_LOCAL_MAX_THREADS
	}
	return sp.MaxThreads
}

func (sp *ScrapePath) IsVideoFile(filename string) bool {
	ext := strings.ToLower(filepath.Ext(filename))
	for _, videoExt := range sp.VideoExtList {
		if ext == strings.ToLower(videoExt) {
			return true
		}
	}
	return false
}

func (sp *ScrapePath) MakeScrapeMediaFile(path, pathId, fileName, fileId, pickCode string) *ScrapeMediaFile {
	mediaFile := &ScrapeMediaFile{
		ScrapePathId:   sp.ID,
		MediaType:      sp.MediaType,
		SourceType:     sp.SourceType,
		ScrapeType:     sp.ScrapeType,
		RenameType:     sp.RenameType,
		SourcePath:     sp.SourcePath,
		SourcePathId:   sp.SourcePathId,
		DestPath:       sp.DestPath,
		DestPathId:     sp.DestPathId,
		Path:           path,
		PathId:         pathId,
		VideoFilename:  fileName,
		VideoFileId:    fileId,
		VideoPickCode:  pickCode,
		Status:         ScrapeMediaStatusScanned,
		EnableCategory: sp.EnableCategory,
		SeasonNumber:   -1,
		EpisodeNumber:  -1,
		AudioCodec:     make([]*AudioCodec, 0),
		SubtitleCodec:  make([]*Subtitle, 0),
		TvshowFiles:    make([]*MediaMetaFiles, 0),
		SeasonFiles:    make([]*MediaMetaFiles, 0),
		ImageFiles:     make([]*MediaMetaFiles, 0),
		SubtitleFiles:  make([]*MediaMetaFiles, 0),
	}
	// 电视剧默认没有季目录，后续通过识别来判断是否有季目录
	if sp.MediaType == MediaTypeTvShow {
		mediaFile.TvshowPath = path
		mediaFile.TvshowPathId = pathId
		mediaFile.Path = ""
		mediaFile.PathId = ""
	}
	return mediaFile
}

func (sp *ScrapePath) CheckFileIsAllowed(fileName string, fileSize int64) bool {
	fileExt := filepath.Ext(fileName)
	if !sp.IsVideoFile(fileName) && !slices.Contains(AllowdExtArr, fileExt) {
		helpers.AppLogger.Debugf("非视频或元数据文件不需要处理：%s", fileName)
		return false // 如果不需要处理，则跳过
	}
	if sp.IsVideoFile(fileName) && sp.MinVideoSizeBytes > 0 && fileSize < sp.MinVideoSizeBytes {
		if logger := helpers.AppLogger; logger != nil && logger.Level() <= helpers.LogLevelDebug {
			logger.Debugf("视频文件 %s 大小低于最小要求（%s），不需要处理", fileName, helpers.FormatBytesBelow(fileSize, sp.MinVideoSizeBytes))
		}
		return false // 如果不需要处理，则跳过
	}
	return true
}

// 打开或关闭定时任务
func (sp *ScrapePath) ToggleCron() error {
	if sp.EnableCron {
		sp.EnableCron = false
	} else {
		sp.EnableCron = true
	}
	return db.Db.Model(&ScrapePath{}).Where("id = ?", sp.ID).Updates(map[string]any{
		"cron_enabled": sp.EnableCron,
	}).Error
}

// 验证 Cron 表达式是否有效
func (sp *ScrapePath) ValidateCronExpression(cronExpr string) bool {
	if cronExpr == "" {
		return false
	}
	_, err := cron.ParseStandard(cronExpr)
	return err == nil
}

// 解析 Cron 表达式为人类可读的描述
func (sp *ScrapePath) ParseCronDescription(cronExpr string) string {
	if cronExpr == "" {
		return ""
	}

	parts := strings.Split(cronExpr, " ")
	if len(parts) != 5 {
		return "无效的 Cron 表达式"
	}

	minute := parts[0]
	hour := parts[1]
	day := parts[2]
	month := parts[3]
	weekday := parts[4]

	var desc strings.Builder

	// 处理分钟
	if minute == "*" {
		desc.WriteString("每分钟")
	} else if strings.Contains(minute, "*/") {
		interval := strings.TrimPrefix(minute, "*/")
		desc.WriteString(fmt.Sprintf("每 %s 分钟", interval))
	} else {
		desc.WriteString(fmt.Sprintf("%s 分", minute))
	}

	// 处理小时
	if hour == "*" {
		desc.WriteString("每小时")
	} else if strings.Contains(hour, "*/") {
		interval := strings.TrimPrefix(hour, "*/")
		desc.WriteString(fmt.Sprintf("每 %s 小时", interval))
	} else {
		hourInt, _ := strconv.Atoi(hour)
		if hourInt >= 0 && hourInt < 6 {
			desc.WriteString(fmt.Sprintf("凌晨 %s 点", hour))
		} else if hourInt >= 6 && hourInt < 9 {
			desc.WriteString(fmt.Sprintf("早上 %s 点", hour))
		} else if hourInt >= 9 && hourInt < 12 {
			desc.WriteString(fmt.Sprintf("上午 %s 点", hour))
		} else if hourInt >= 12 && hourInt < 14 {
			desc.WriteString(fmt.Sprintf("中午 %s 点", hour))
		} else if hourInt >= 14 && hourInt < 18 {
			desc.WriteString(fmt.Sprintf("下午 %s 点", hour))
		} else if hourInt >= 18 && hourInt < 22 {
			desc.WriteString(fmt.Sprintf("晚上 %s 点", hour))
		} else {
			desc.WriteString(fmt.Sprintf("深夜 %s 点", hour))
		}
	}

	// 处理日期
	if day == "*" {
		desc.WriteString("每天")
	} else if strings.Contains(day, ",") {
		days := strings.Split(day, ",")
		desc.WriteString(fmt.Sprintf("每月 %s 号", strings.Join(days, "、")))
	} else if strings.Contains(day, "-") {
		rangeParts := strings.Split(day, "-")
		if len(rangeParts) == 2 {
			desc.WriteString(fmt.Sprintf("每月 %s-%s 号", rangeParts[0], rangeParts[1]))
		}
	} else if day != "*" {
		desc.WriteString(fmt.Sprintf("每月 %s 号", day))
	}

	// 处理月份
	if month == "*" {
		// 不特别说明，表示每月
	} else if strings.Contains(month, ",") {
		months := strings.Split(month, ",")
		monthNames := []string{"1 月", "2 月", "3 月", "4 月", "5 月", "6 月", "7 月", "8 月", "9 月", "10 月", "11 月", "12 月"}
		var selectedMonths []string
		for _, m := range months {
			mInt, _ := strconv.Atoi(m)
			if mInt >= 1 && mInt <= 12 {
				selectedMonths = append(selectedMonths, monthNames[mInt-1])
			}
		}
		if len(selectedMonths) > 0 {
			desc.WriteString(fmt.Sprintf("（%s）", strings.Join(selectedMonths, "、")))
		}
	}

	// 处理星期
	weekdayNames := []string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}
	if weekday == "*" {
		// 不特别说明，表示每天
	} else if strings.Contains(weekday, ",") {
		weekdays := strings.Split(weekday, ",")
		var selectedDays []string
		for _, w := range weekdays {
			wInt, _ := strconv.Atoi(w)
			if wInt >= 0 && wInt <= 6 {
				selectedDays = append(selectedDays, weekdayNames[wInt])
			}
		}
		if len(selectedDays) > 0 {
			desc.WriteString(fmt.Sprintf("（%s）", strings.Join(selectedDays, "、")))
		}
	} else if strings.Contains(weekday, "-") {
		rangeParts := strings.Split(weekday, "-")
		if len(rangeParts) == 2 {
			startInt, _ := strconv.Atoi(rangeParts[0])
			endInt, _ := strconv.Atoi(rangeParts[1])
			if startInt >= 0 && endInt <= 6 && startInt <= endInt {
				var selectedDays []string
				for i := startInt; i <= endInt; i++ {
					selectedDays = append(selectedDays, weekdayNames[i])
				}
				if len(selectedDays) > 0 {
					desc.WriteString(fmt.Sprintf("（%s）", strings.Join(selectedDays, "、")))
				}
			}
		}
	} else if weekday != "*" {
		wInt, _ := strconv.Atoi(weekday)
		if wInt >= 0 && wInt <= 6 {
			desc.WriteString(fmt.Sprintf("（%s）", weekdayNames[wInt]))
		}
	}

	result := desc.String()
	if result == "" || result == "每分钟每小时" {
		return "每分钟"
	}

	return result
}

// 获取下次执行时间
func (sp *ScrapePath) GetNextCronRun(cronExpr string) (time.Time, error) {
	if cronExpr == "" {
		return time.Time{}, fmt.Errorf("Cron 表达式为空")
	}

	schedule, err := cron.ParseStandard(cronExpr)
	if err != nil {
		return time.Time{}, err
	}

	return schedule.Next(time.Now()), nil
}

// 更新 Cron 表达式
func (sp *ScrapePath) UpdateCronExpression(cronExpr string) error {
	if cronExpr == "" {
		return fmt.Errorf("Cron 表达式不能为空")
	}

	// 验证 Cron 表达式
	if !sp.ValidateCronExpression(cronExpr) {
		return fmt.Errorf("无效的 Cron 表达式")
	}

	// 解析描述
	description := sp.ParseCronDescription(cronExpr)

	// 获取下次执行时间
	nextRun, err := sp.GetNextCronRun(cronExpr)
	if err != nil {
		return fmt.Errorf("获取下次执行时间失败：%v", err)
	}

	// 更新数据库
	nextRunMs := nextRun.UTC().UnixMilli()
	if err := db.Db.Model(&ScrapePath{}).Where("id = ?", sp.ID).Updates(map[string]any{
		"cron_expression":  cronExpr,
		"cron_description": description,
		"next_cron_run_at": nextRunMs,
		"cron_enabled":     true,
	}).Error; err != nil {
		return err
	}
	sp.CronExpression = cronExpr
	sp.CronDescription = description
	sp.NextCronRunAt = nextRunMs
	sp.EnableCron = true
	return nil
}

func (sp *ScrapePath) GetAllScrapePathCategory() map[uint]string {
	if !sp.EnableCategory {
		return nil
	}
	var spcs []*ScrapePathCategory
	db.Db.Model(&ScrapePathCategory{}).Where("scrape_path_id = ?", sp.ID).Find(&spcs)
	if len(spcs) == 0 {
		return nil
	}
	categoryMap := make(map[uint]string)
	for _, spc := range spcs {
		categoryMap[spc.ID] = spc.FileId
	}
	return categoryMap
}

func (sp *ScrapePath) GetMovieRealName(sm *ScrapeMediaFile, name string, filetype string) string {
	if filetype == "nfo" {
		return fmt.Sprintf("%s.nfo", sm.NewVideoBaseName)
	}
	if sm.ScrapeType == ScrapeTypeOnly {
		return fmt.Sprintf("%s-%s", sm.NewVideoBaseName, name)
	} else {
		return name
	}
}

func (sp *ScrapePath) GetRelatStrmPath() []*ScrapeStrmPath {
	return GetRelatStrmPathByScrapePathID(sp.ID)
}

func (sp *ScrapePath) SaveStrmPath(ids []uint) error {
	return db.Db.Transaction(func(tx *gorm.DB) error {
		// 删除旧关联
		if err := tx.Where("scrape_path_id = ?", sp.ID).Delete(&ScrapeStrmPath{}).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		// 保存关联的同步目录（按原顺序去重，避免违反唯一索引）
		seen := make(map[uint]struct{}, len(ids))
		scrapeStrmPaths := make([]*ScrapeStrmPath, 0, len(ids))
		for _, id := range ids {
			if id == 0 {
				continue
			}
			if _, exists := seen[id]; exists {
				continue
			}
			seen[id] = struct{}{}
			scrapeStrmPaths = append(scrapeStrmPaths, &ScrapeStrmPath{
				ScrapePathID: sp.ID,
				StrmPathID:   id,
			})
		}
		if len(scrapeStrmPaths) == 0 {
			return nil
		}
		return tx.CreateInBatches(scrapeStrmPaths, 500).Error
	})
}

func (sp *ScrapePath) GetSyncPathes() []*SyncPath {
	var scrapeStrmPaths []*ScrapeStrmPath
	if err := db.Db.Where("scrape_path_id = ?", sp.ID).Find(&scrapeStrmPaths).Error; err != nil {
		return nil
	}
	var syncPathes []*SyncPath
	for _, sp := range scrapeStrmPaths {
		syncPath := GetSyncPathById(sp.StrmPathID)
		syncPathes = append(syncPathes, syncPath)
	}
	return syncPathes
}

func normalizeScrapeSyncPath(value string) string {
	if value == "" {
		return ""
	}
	normalized := strings.ReplaceAll(filepath.ToSlash(value), "\\", "/")
	if normalized == "." {
		return "/"
	}
	if !strings.HasPrefix(normalized, "/") {
		normalized = "/" + normalized
	}
	normalized = pathpkg.Clean(normalized)
	if normalized == "." {
		return "/"
	}
	return normalized
}

// GetSyncPathByPath 返回远端路径最长前缀匹配的关联同步目录。
func (sp *ScrapePath) GetSyncPathByPath(path string) *SyncPath {
	syncPath, err := sp.GetSyncPathByPathContext(context.Background(), path)
	if err != nil {
		helpers.AppLogger.Errorf("查询刮削目录关联的 STRM 同步目录失败：%v", err)
	}
	return syncPath
}

// GetSyncPathByPathContext 查找关联同步目录，并返回查询失败或取消的原因。
func (sp *ScrapePath) GetSyncPathByPathContext(ctx context.Context, path string) (*SyncPath, error) {
	var syncPaths []*SyncPath
	if err := db.Db.WithContext(ctx).Model(&SyncPath{}).Select("sync_paths.*").
		Joins("JOIN scrape_strm_paths ON scrape_strm_paths.sync_path_id = sync_paths.id").
		Where("scrape_strm_paths.scrape_path_id = ?", sp.ID).
		Order("scrape_strm_paths.id").Find(&syncPaths).Error; err != nil {
		return nil, fmt.Errorf("查询关联的 STRM 同步目录失败：%w", err)
	}
	normalizedPath := normalizeScrapeSyncPath(path)
	if normalizedPath == "" {
		return nil, nil
	}
	var bestMatch *SyncPath
	bestLen := -1
	for _, syncPath := range syncPaths {
		remotePath := normalizeScrapeSyncPath(syncPath.RemotePath)
		if remotePath == "" {
			continue
		}
		if remotePath == "/" || normalizedPath == remotePath || strings.HasPrefix(normalizedPath, remotePath+"/") {
			if len(remotePath) > bestLen {
				bestMatch = syncPath
				bestLen = len(remotePath)
			}
			continue
		}
		if helpers.AppLogger != nil {
			helpers.AppLogger.Debugf("路径 %s 不匹配同步目录 %s", normalizedPath, remotePath)
		}
	}
	if bestMatch != nil {
		bestMatch.ParseVideoAndMetaExt()
		return bestMatch, nil
	}
	return nil, nil
}

func (sp *ScrapePath) Decode() error {
	// 解码 JSON 字符串
	if sp.VideoExt != "" {
		err := json.Unmarshal([]byte(sp.VideoExt), &sp.VideoExtList)
		if err != nil {
			return fmt.Errorf("转换视频文件扩展名列表失败：%w", err)
		}
	} else {
		sp.VideoExtList = slices.Clone(helpers.DefaultStrmVideoExts)
	}
	// 解码 JSON 字符串
	if sp.DeletedKeyword != "" {
		err := json.Unmarshal([]byte(sp.DeletedKeyword), &sp.DeleteKeyword)
		if err != nil {
			return fmt.Errorf("转换要删除的关键词列表失败：%w", err)
		}
	} else {
		sp.DeleteKeyword = []string{}
	}
	return nil
}

func GetScrapePathCategoryById(id uint) *ScrapePathCategory {
	var spc ScrapePathCategory
	if err := db.Db.Where("id = ?", id).First(&spc).Error; err != nil {
		return nil
	}
	return &spc
}

// ReadScrapePaths 查询刮削目录列表，并保留数据库与存储数据解码错误。
func ReadScrapePaths(ctx context.Context, sourceType string) ([]*ScrapePath, error) {
	var scrapePaths []*ScrapePath
	query := db.Db.WithContext(ctx).Model(&ScrapePath{}).Order("id DESC")
	if sourceType != "" {
		query = query.Where("source_type = ?", sourceType)
	}
	if err := query.Find(&scrapePaths).Error; err != nil {
		return nil, err
	}
	var decodeErr error
	for _, scrapePath := range scrapePaths {
		// 列表保留未设置扩展名时的空数组；详情使用全局默认值。
		scrapePath.VideoExtList = []string{}
		if scrapePath.VideoExt != "" {
			if err := json.Unmarshal([]byte(scrapePath.VideoExt), &scrapePath.VideoExtList); err != nil {
				decodeErr = errors.Join(decodeErr, fmt.Errorf("转换视频文件扩展名列表失败：%w", err))
			}
		}
		scrapePath.DeleteKeyword = []string{}
		if scrapePath.DeletedKeyword != "" {
			if err := json.Unmarshal([]byte(scrapePath.DeletedKeyword), &scrapePath.DeleteKeyword); err != nil {
				decodeErr = errors.Join(decodeErr, fmt.Errorf("转换要删除的关键词列表失败：%w", err))
			}
		}
	}
	return scrapePaths, decodeErr
}

// 查询刮削目录列表，不需要分页。
func GetScrapePathes(sourceType string) []*ScrapePath {
	scrapePaths, err := ReadScrapePaths(context.Background(), sourceType)
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("读取刮削目录列表失败：%v", err)
		}
	}
	return scrapePaths
}

// ReadScrapePath 查询刮削目录详情；不存在、数据库与解码错误由调用方区分。
func ReadScrapePath(ctx context.Context, id uint) (*ScrapePath, error) {
	var scrapePath ScrapePath
	if err := db.Db.WithContext(ctx).Where("id = ?", id).First(&scrapePath).Error; err != nil {
		return nil, err
	}
	if err := scrapePath.Decode(); err != nil {
		return nil, err
	}
	return &scrapePath, nil
}

// 查询刮削目录详情。
func GetScrapePathByID(id uint) *ScrapePath {
	scrapePath, err := ReadScrapePath(context.Background(), id)
	if err != nil {
		if helpers.AppLogger != nil {
			helpers.AppLogger.Errorf("读取刮削目录失败：%v", err)
		}
		return nil
	}
	return scrapePath
}

// 删除刮削目录
func DeleteScrapePath(id uint) error {
	return DeleteScrapePathWithDB(db.Db, id)
}

// DeleteScrapePathWithDB 在指定事务中删除刮削目录及其全部刮削记录、关联关系和不再被引用的媒体元数据。
func DeleteScrapePathWithDB(handle *gorm.DB, id uint) error {
	if handle == nil {
		return errors.New("数据库连接为空")
	}
	return handle.Transaction(func(tx *gorm.DB) error {
		if err := tx.Delete(&ScrapePath{}, id).Error; err != nil {
			if helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("删除刮削目录失败：%v", err)
			}
			return err
		}
		for _, model := range []any{
			&ScrapePathCategory{},
			&ScrapeStrmPath{},
			&SyncPathScrapePath{},
		} {
			if !tx.Migrator().HasTable(model) {
				continue
			}
			if err := tx.Where("scrape_path_id = ?", id).Delete(model).Error; err != nil {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Errorf("删除刮削目录关联记录失败：%v", err)
				}
				return err
			}
		}

		mediaIDs := make([]uint, 0)
		seasonIDs := make([]uint, 0)
		episodeIDs := make([]uint, 0)
		seenMedia := make(map[uint]struct{})
		seenSeason := make(map[uint]struct{})
		seenEpisode := make(map[uint]struct{})

		if tx.Migrator().HasTable(&ScrapeMediaFile{}) {
			var files []ScrapeMediaFile
			if err := tx.Select("media_id", "media_season_id", "media_episode_id").
				Where("scrape_path_id = ?", id).
				Find(&files).Error; err != nil {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Errorf("查询刮削目录关联文件失败：%v", err)
				}
				return err
			}
			for _, f := range files {
				collectPositiveUint(&mediaIDs, seenMedia, f.MediaId)
				collectPositiveUint(&seasonIDs, seenSeason, f.MediaSeasonId)
				collectPositiveUint(&episodeIDs, seenEpisode, f.MediaEpisodeId)
			}
			// 删除该刮削目录下全部状态的刮削记录（含 renamed、rename_failed、ignore、renaming、rollbacking 等）。
			if err := tx.Where("scrape_path_id = ?", id).Delete(&ScrapeMediaFile{}).Error; err != nil {
				if helpers.AppLogger != nil {
					helpers.AppLogger.Errorf("删除刮削目录文件失败：%v", err)
				}
				return err
			}
		}

		if tx.Migrator().HasTable(&MediaEpisode{}) {
			var ids []uint
			if err := tx.Model(&MediaEpisode{}).Where("scrape_path_id = ?", id).Pluck("id", &ids).Error; err != nil {
				return err
			}
			for _, eid := range ids {
				collectPositiveUint(&episodeIDs, seenEpisode, eid)
			}
		}
		if tx.Migrator().HasTable(&MediaSeason{}) {
			var ids []uint
			if err := tx.Model(&MediaSeason{}).Where("scrape_path_id = ?", id).Pluck("id", &ids).Error; err != nil {
				return err
			}
			for _, sid := range ids {
				collectPositiveUint(&seasonIDs, seenSeason, sid)
			}
		}
		if tx.Migrator().HasTable(&Media{}) {
			var ids []uint
			if err := tx.Model(&Media{}).Where("scrape_path_id = ?", id).Pluck("id", &ids).Error; err != nil {
				return err
			}
			for _, mid := range ids {
				collectPositiveUint(&mediaIDs, seenMedia, mid)
			}
		}

		if _, _, _, err := DeleteUnreferencedScrapeMetadataTx(tx, mediaIDs, seasonIDs, episodeIDs); err != nil {
			if helpers.AppLogger != nil {
				helpers.AppLogger.Errorf("删除无引用刮削媒体元数据失败：%v", err)
			}
			return err
		}
		return nil
	})
}

// 将整理中和刮削中改为未执行
func ResetScrapePathStatus() {
	updateData := make(map[string]any)
	updateData["is_scraping"] = false
	err := db.Db.Model(&ScrapePath{}).Where("is_scraping = ?", true).Updates(updateData).Error
	if err != nil {
		helpers.AppLogger.Errorf("重置所有刮削目录状态失败：%v", err)
	} else {
		helpers.AppLogger.Debugf("重置所有刮削目录状态成功")
	}
}

// 查询刮削目录关联的 STRM 同步目录
func GetRelatStrmPathByScrapePathID(id uint) []*ScrapeStrmPath {
	var scrapeStrmPaths []*ScrapeStrmPath
	err := db.Db.Model(&ScrapeStrmPath{}).Where("scrape_path_id = ?", id).Find(&scrapeStrmPaths).Error
	if err != nil {
		helpers.AppLogger.Errorf("查询关联同步目录失败：%v", err)
		return nil
	}
	return scrapeStrmPaths
}
