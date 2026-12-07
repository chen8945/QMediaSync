package models

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
	"qmediasync/internal/notificationmanager"
	"qmediasync/internal/tmdb"

	"github.com/flosch/pongo2/v6"
	"gorm.io/gorm"
)

var (
	// ErrScrapeMediaAmbiguous 表示名称与年份匹配到多个候选媒体。
	ErrScrapeMediaAmbiguous = errors.New("multiple matching media")
	// ErrScrapeMediaNotFound 表示上游查询未找到匹配媒体。
	ErrScrapeMediaNotFound = errors.New("matching media not found")
)

// ScrapeTMDBError 保留重新刮削的上游原因及调用时的凭据，供边界分类和安全诊断。
type ScrapeTMDBError struct {
	Cause   error
	Secrets []string
}

func (e *ScrapeTMDBError) Error() string { return e.Cause.Error() }
func (e *ScrapeTMDBError) Unwrap() error { return e.Cause }

type ScrapeMediaStatus string

const (
	ScrapeMediaStatusUnscanned    ScrapeMediaStatus = "unscanned"     // 未识别
	ScrapeMediaStatusScanned      ScrapeMediaStatus = "scanned"       // 已识别，未刮削
	ScrapeMediaStatusScraping     ScrapeMediaStatus = "scraping"      // 正在刮削
	ScrapeMediaStatusScraped      ScrapeMediaStatus = "scraped"       // 已刮削，未重命名
	ScrapeMediaStatusRenaming     ScrapeMediaStatus = "renaming"      // 正在重命名
	ScrapeMediaStatusRenamed      ScrapeMediaStatus = "renamed"       // 已重命名
	ScrapeMediaStatusRenameFailed ScrapeMediaStatus = "rename_failed" // 重命名失败
	ScrapeMediaStatusIgnore       ScrapeMediaStatus = "ignore"        // 忽略
	ScrapeMediaStatusScrapeFailed ScrapeMediaStatus = "scrape_failed" // 刮削失败
	ScrapeMediaStatusRollbacking  ScrapeMediaStatus = "rollbacking"   // 回滚中
)

type TmdbGender int

const (
	TmdbGenderUnknown TmdbGender = 0 // 未知
	TmdbGenderFemale  TmdbGender = 1 // 女性
	TmdbGenderMale    TmdbGender = 2 // 男性
	TmdbGenderOther   TmdbGender = 3 // 其他
)

// ResolutionLevel 分辨率等级常量
const (
	ResolutionSD   = "SD"   // 标清
	ResolutionHD   = "HD"   // 720p
	ResolutionFHD  = "FHD"  // 1080p
	ResolutionQHD  = "QHD"  // 1440p
	ResolutionUHD  = "UHD"  // 2160p
	ResolutionFUHD = "FUHD" // 4320p
)

// 分辨率阈值
const (
	Height720p  = 720
	Height1080p = 1080
	Height1440p = 1440
	Height2160p = 2160
	Height4320p = 4320
)

type VideoCodec struct {
	StreamIndex       int     `json:"stream_index"`        // 视频流索引
	Codec             string  `json:"codec"`               // 视频编码
	Micodec           string  `json:"micodec"`             // 视频编码，例如：hevc
	Bitrate           int64   `json:"bitrate"`             // 视频码率，单位：bps
	Width             int64   `json:"width"`               // 视频宽度
	Height            int64   `json:"height"`              // 视频高度
	Duration          string  `json:"duration"`            // 视频时长，格式：00:00:00.000
	DurationInSeconds int64   `json:"duration_in_seconds"` // 视频时长，单位：秒
	DurationInMinutes int64   `json:"duration_in_minutes"` // 视频时长，单位：分
	AspectRatio       float64 `json:"aspect_ratio"`        // 视频宽高比
	Aspect            string  `json:"aspect"`              // 视频宽高比，格式：16:9
	Framerate         string  `json:"framerate"`           // 视频帧率，格式：25.000
	Scantype          string  `json:"scantype"`            // 视频扫描类型
	PixelFormat       string  `json:"pixel_format"`        // 视频像素格式
	Default           string  `json:"default"`             // 默认视频
	Forced            string  `json:"forced"`              // 强制视频
}

type AudioCodec struct {
	StreamIndex  int    `json:"stream_index"`  // 视频流索引
	Codec        string `json:"codec"`         // 音频编码
	Micodec      string `json:"micodec"`       // 音频编码，例如：aac
	Bitrate      int64  `json:"bitrate"`       // 音频码率，单位：bps
	SamplingRate int64  `json:"sampling_rate"` // 音频采样率，单位：kHz
	Channels     int64  `json:"channels"`      // 音频通道数
	Language     string `json:"language"`      // 音频语言
	Scantype     string `json:"scantype"`      // 音频扫描类型
	Default      string `json:"default"`       // 默认音频
	Forced       string `json:"forced"`        // 强制音频
}

type Subtitle struct {
	StreamIndex int    `json:"stream_index"` // 视频流索引
	Title       string `json:"title"`        // 字幕标题
	Language    string `json:"language"`     // 字幕语言
	Codec       string `json:"codec"`        // 字幕编码
	Micodec     string `json:"micodec"`      // 字幕编码，例如：srt
	Scantype    string `json:"scantype"`     // 字幕扫描类型
	Default     string `json:"default"`      // 默认字幕
	Forced      string `json:"forced"`       // 强制字幕
}

type MediaFiles struct {
	NfoPath          string            `json:"nfo_path"`                            // NFO 信息文件路径，相对于 SyncPath.LocalPath + SyncPath.RemotePath 的相对路径
	NfoFileName      string            `json:"nfo_file_name"`                       // NFO 信息文件名
	NfoFileId        string            `json:"nfo_file_id"`                         // NFO 信息文件 ID
	NfoPickCode      string            `json:"nfo_pick_code"`                       // NFO 信息文件选择码
	ImageFiles       []*MediaMetaFiles `json:"image_files" gorm:"-"`                // 图片文件列表，JSON 数组
	ImageFilesJson   string            `json:"-"`                                   // 图片文件列表 JSON 字符串
	SubtitleFiles    []*MediaMetaFiles `json:"subtitle_files" gorm:"-"`             // 字幕文件列表
	SubtitleFileJson string            `json:"-" gorm:"column:subtitle_files_json"` // SubtitleFiles 的 JSON 字符串
}

type TmdbInfo struct {
	MovieDetail  *tmdb.MovieDetail         `json:"movie_detail"`  // 电影详细信息
	TvShowDetail *tmdb.TvDetail            `json:"tvshow_detail"` // 剧集详细信息
	Credits      *tmdb.PepolesRes          `json:"credits"`       // 演职员信息
	Images       *tmdb.Images              `json:"images"`        // 图片信息
	ReleasesDate []tmdb.ReleasesDateResult `json:"releases_date"` // 发布日期信息
}

type MediaMetaFiles struct {
	FileName string `json:"file_name"` // 文件名
	FileId   string `json:"file_id"`   // 文件 ID
	PickCode string `json:"pick_code"` // 识别码
}

type WillDeleteFile struct {
	FullFilePath string
}

type MoveNewFileToSourceFile struct {
	FileId       string `json:"file_id"`        // 文件 ID
	PathId       string `json:"path_id"`        // 路径 ID
	FileFullPath string `json:"file_full_path"` // 文件完整路径
}

// 待刮削的视频文件列表
// 会收集已存在 NFO，图片，字幕文件，以及视频文件的 ffprobe 信息
type ScrapeMediaFile struct {
	BaseModel
	MediaFiles
	ScrapePathId         uint              `gorm:"index" json:"scrape_path_id"`                          // 同步路径 ID
	MediaType            MediaType         `gorm:"index" json:"media_type"`                              // 媒体类型
	SourceType           SourceType        `gorm:"index" json:"source_type"`                             // 来源类型
	ScrapeType           ScrapeType        `gorm:"index" json:"scrape_type"`                             // 刮削类型
	RenameType           RenameType        `gorm:"index" json:"rename_type"`                             // 重命名类型
	EnableCategory       bool              `gorm:"column:category_enabled;index" json:"enable_category"` // 是否启用二级分类
	SourcePath           string            `gorm:"index" json:"source_path"`                             // 来源路径
	SourcePathId         string            `gorm:"index" json:"source_path_id"`                          // 来源路径 ID
	DestPath             string            `gorm:"index" json:"dest_path"`                               // 目标路径
	DestPathId           string            `gorm:"index" json:"dest_path_id"`                            // 目标路径 ID
	MediaId              uint              `gorm:"index" json:"media_id"`                                // 媒体 ID
	MediaSeasonId        uint              `gorm:"index" json:"media_season_id"`                         // 季 ID
	MediaEpisodeId       uint              `gorm:"index" json:"media_episode_id"`                        // 集 ID
	Name                 string            `json:"name"`                                                 // TMDB 名称，如果没有 Media 数据则使用该字段
	Year                 int               `json:"year"`                                                 // TMDB 年份，如果没有 Media 数据则使用该字段
	TmdbId               int64             `json:"tmdb_id"`                                              // TMDB ID，如果没有 Media 数据则使用该字段
	SeasonNumber         int               `json:"season_number"`                                        // 季编号，例如：S01E01 中的 S01
	EpisodeNumber        int               `json:"episode_number"`                                       // 集编号，例如：S01E01 中的 E01
	Path                 string            `json:"path"`                                                 // 媒体文件夹路径，相对 ScrapePath.SourcePath 的路径
	PathId               string            `json:"path_id"`                                              // 媒体文件夹路径 ID，本地类型是绝对路径，网盘类型是文件 ID
	TvshowPath           string            `json:"tvshow_path"`                                          // 电视剧路径，相对 ScrapePath.SourcePath 的路径
	TvshowPathId         string            `json:"tvshow_path_id" gorm:"index:idx_batch_no_tvshow"`      // 电视剧路径 ID，本地类型是绝对路径，网盘类型是文件 ID
	VideoFilename        string            `gorm:"column:video_file_name" json:"video_filename"`         // 视频文件名，相对于 SyncPath.LocalPath + SyncPath.RemotePath 的相对路径
	VideoFileId          string            `json:"video_file_id"`                                        // 视频文件 ID，本地类型是绝对路径，网盘类型是文件 ID
	VideoPickCode        string            `json:"video_pick_code"`                                      // 视频文件 PickCode
	TvshowFiles          []*MediaMetaFiles `json:"tvshow_files" gorm:"-"`                                // 剧集文件列表
	TvshowFilesJson      string            `json:"-"`                                                    // 剧集文件列表 JSON 字符串
	SeasonFiles          []*MediaMetaFiles `json:"season_files" gorm:"-"`                                // 季文件列表
	SeasonFilesJson      string            `json:"-"`                                                    // 季文件列表 JSON 字符串
	Resolution           string            `json:"resolution"`                                           // 分辨率
	ResolutionLevel      string            `json:"resolution_level"`                                     // 分辨率等级
	IsHDR                bool              `json:"is_hdr"`                                               // 是否 HDR
	VideoCodec           *VideoCodec       `json:"video_codec" gorm:"-"`                                 // 视频编码，使用 ffprobe 提取
	AudioCodec           []*AudioCodec     `json:"audio_codec" gorm:"-"`                                 // 音频编码，使用 ffprobe 提取
	SubtitleCodec        []*Subtitle       `json:"subtitle_codec" gorm:"-"`                              // 内封字幕流，使用 ffprobe 提取
	VideoCodecJson       string            `json:"-"`                                                    // 视频编码 JSON 字符串
	AudioCodecJson       string            `json:"-"`                                                    // 音频编码 JSON 字符串
	SubtitleCodecJson    string            `json:"-"`                                                    // 内封字幕流 JSON 字符串
	Status               ScrapeMediaStatus `json:"status"`                                               // 媒体状态
	FailedReason         string            `gorm:"column:failure_reason" json:"failed_reason"`           // 刮削失败原因
	ScanTime             int64             `gorm:"column:scanned_at" json:"scan_time"`                   // 识别时间
	ScrapeTime           int64             `gorm:"column:scraped_at" json:"scrape_time"`                 // 刮削时间
	RenameTime           int64             `gorm:"column:renamed_at" json:"rename_time"`                 // 重命名时间
	CategoryName         string            `json:"category_name"`                                        // 分类名称
	ScrapePathCategoryId uint              `json:"scrape_path_category_id"`                              // 分类目录 ID
	NewPathName          string            `json:"new_path_name"`                                        // 新路径名称，不含二级分类
	NewSeasonPathName    string            `json:"new_season_path_name"`                                 // 新季路径名称
	NewPathId            string            `json:"new_path_id"`                                          // 新路径 ID
	NewSeasonPathId      string            `json:"new_season_path_id"`                                   // 新季路径 ID
	NewVideoBaseName     string            `json:"new_video_base_name"`                                  // 新视频文件名（不含扩展名）
	VideoExt             string            `json:"video_ext"`                                            // 视频文件扩展名
	ReScrapeTime         int64             `gorm:"column:re_scraped_at" json:"re_scrape_time"`           // 重新刮削时间
	IsReScrape           bool              `gorm:"column:re_scrape_needed" json:"is_re_scrape"`          // 是否重新刮削
	BatchNo              string            `json:"batch_no" gorm:"index:idx_batch_no_tvshow"`            // 批次号（同一次扫描共用同一个批次）
	TvIsRename           bool              `gorm:"column:tv_renamed" json:"tv_is_rename"`                // 是否重命名剧集
	SeasonIsRename       bool              `gorm:"column:season_renamed" json:"season_is_rename"`        // 是否重命名季
	Media                *Media            `json:"-" gorm:"-"`                                           // 影视剧信息
	MediaSeason          *MediaSeason      `json:"-" gorm:"-"`                                           // 季信息
	MediaEpisode         *MediaEpisode     `json:"-" gorm:"-"`                                           // 集信息
	ScrapeRootPath       string            `json:"scrape_root_path" gorm:"-"`                            // 刮削根目录
}

func (sm *ScrapeMediaFile) Save() error {
	err := sm.save()
	if err != nil {
		helpers.AppLogger.Errorf("保存待刮削的视频文件出错：%v", err)
	}
	return err
}

func (sm *ScrapeMediaFile) save() error {
	// 转换字幕文件列表为 JSON 字符串
	if len(sm.SubtitleFiles) > 0 {
		sm.SubtitleFileJson = helpers.JsonString(sm.SubtitleFiles)
	}
	// 转换图片文件列表为 JSON 字符串
	if len(sm.ImageFiles) > 0 {
		sm.ImageFilesJson = helpers.JsonString(sm.ImageFiles)
	}
	// 编码视频编码
	if sm.VideoCodec != nil {
		sm.VideoCodecJson = helpers.JsonString(sm.VideoCodec)
	}
	// 编码音频编码
	if len(sm.AudioCodec) > 0 {
		sm.AudioCodecJson = helpers.JsonString(sm.AudioCodec)
	}
	// 编码内封字幕流
	if len(sm.SubtitleCodec) > 0 {
		sm.SubtitleCodecJson = helpers.JsonString(sm.SubtitleCodec)
	}
	// 编码剧集文件列表
	if len(sm.TvshowFiles) > 0 {
		sm.TvshowFilesJson = helpers.JsonString(sm.TvshowFiles)
	}
	// 编码季文件列表
	if len(sm.SeasonFiles) > 0 {
		sm.SeasonFilesJson = helpers.JsonString(sm.SeasonFiles)
	}
	// 提交写入请求（同步）
	return db.Db.Save(sm).Error
}

func (sm *ScrapeMediaFile) DecodeJson() {
	// 解码剧集文件列表 JSON 字符串
	if sm.TvshowFilesJson != "" {
		tvshowFiles, err := helpers.StringJson[[]*MediaMetaFiles](sm.TvshowFilesJson)
		if err != nil {
			helpers.AppLogger.Errorf("解码剧集文件列表失败：%v", err)
		}
		sm.TvshowFiles = tvshowFiles
	}
	// 解码季文件列表 JSON 字符串
	if sm.SeasonFilesJson != "" {
		seasonFiles, err := helpers.StringJson[[]*MediaMetaFiles](sm.SeasonFilesJson)
		if err != nil {
			helpers.AppLogger.Errorf("解码季文件列表失败：%v", err)
		}
		sm.SeasonFiles = seasonFiles
	}
	// 解码视频编码 JSON 字符串
	if sm.VideoCodecJson != "" {
		videoCodec, err := helpers.StringJson[*VideoCodec](sm.VideoCodecJson)
		if err != nil {
			helpers.AppLogger.Errorf("解码视频编码失败：%v", err)
		}
		sm.VideoCodec = videoCodec
	}
	// 解码音频编码 JSON 字符串
	if sm.AudioCodecJson != "" {
		audioCodec, err := helpers.StringJson[[]*AudioCodec](sm.AudioCodecJson)
		if err != nil {
			helpers.AppLogger.Errorf("解码音频编码失败：%v", err)
		}
		sm.AudioCodec = audioCodec
	}
	// 解码内封字幕流 JSON 字符串
	if sm.SubtitleCodecJson != "" {
		subtitleCodec, err := helpers.StringJson[[]*Subtitle](sm.SubtitleCodecJson)
		if err != nil {
			helpers.AppLogger.Errorf("解码内封字幕流失败：%v", err)
		}
		sm.SubtitleCodec = subtitleCodec
	}
	// 解码图片文件列表 JSON 字符串
	if sm.ImageFilesJson != "" {
		imageFiles, err := helpers.StringJson[[]*MediaMetaFiles](sm.ImageFilesJson)
		if err != nil {
			helpers.AppLogger.Errorf("解码图片文件列表失败：%v", err)
		}
		sm.ImageFiles = imageFiles
	}
	// 解码外挂字幕文件列表 JSON 字符串
	if sm.SubtitleFileJson != "" {
		subtitleFiles, err := helpers.StringJson[[]*MediaMetaFiles](sm.SubtitleFileJson)
		if err != nil {
			helpers.AppLogger.Errorf("解码外挂字幕文件列表失败：%v", err)
		}
		sm.SubtitleFiles = subtitleFiles
	}
}

// 查询关联的数据
func (sm *ScrapeMediaFile) QueryRelation() {
	if err := sm.queryRelation(); err != nil {
		helpers.AppLogger.Errorf("查询刮削关联数据失败：%v", err)
	}
}

func (sm *ScrapeMediaFile) queryRelation() error {
	var relationErr error
	// 查询 Media 表
	if sm.MediaId > 0 {
		media, err := GetMediaById(sm.MediaId)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			relationErr = errors.Join(relationErr, err)
		}
		sm.Media = media
	}
	// 如果是剧集则查询季和集的表
	if sm.MediaType == MediaTypeTvShow {
		if sm.MediaSeasonId > 0 {
			// 查询季表
			season, err := GetMediaSeasonById(sm.MediaSeasonId)
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				relationErr = errors.Join(relationErr, err)
			}
			sm.MediaSeason = season
		}
		if sm.MediaEpisodeId > 0 {
			// 查询集表
			episode, err := GetMediaEpisodeById(sm.MediaEpisodeId)
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				relationErr = errors.Join(relationErr, err)
			}
			sm.MediaEpisode = episode
		}
	}

	return relationErr
}

// 状态改为失败
func (sm *ScrapeMediaFile) Failed(reason string) {
	sm.Status = ScrapeMediaStatusScrapeFailed
	sm.FailedReason = reason
	sm.ScrapeTime = time.Now().Unix()
	// 保存到数据库
	updateData := make(map[string]any)
	updateData["status"] = sm.Status
	updateData["failure_reason"] = sm.FailedReason
	updateData["scraped_at"] = sm.ScrapeTime
	// 提交写入请求（同步）
	if err := db.Db.Model(&ScrapeMediaFile{}).Where("id = ?", sm.ID).Updates(updateData).Error; err != nil {
		helpers.AppLogger.Errorf("更新刮削媒体失败：id=%d %v", sm.ID, err)
	}
	notif := &Notification{
		Type:      ScrapeError,
		Title:     fmt.Sprintf("❌ %s 刮削失败", sm.Name),
		Content:   fmt.Sprintf("失败原因：%s\n⏰ 时间：%s", sm.FailedReason, time.Now().Format("2006-01-02 15:04:05")),
		Timestamp: time.Now(),
		Priority:  NormalPriority,
	}
	if notificationmanager.GlobalEnhancedNotificationManager != nil {
		notificationmanager.GlobalEnhancedNotificationManager.EnqueueNotification(notif)
	}
}

// 状态改为已识别
func (sm *ScrapeMediaFile) Scanned() {
	sm.Status = ScrapeMediaStatusScanned
	sm.ScanTime = time.Now().Unix()
	updateData := make(map[string]any)
	updateData["status"] = sm.Status
	updateData["failure_reason"] = ""
	updateData["scanned_at"] = sm.ScanTime
	// 提交写入请求（同步）
	if err := db.Db.Model(&ScrapeMediaFile{}).Where("id = ?", sm.ID).Updates(updateData).Error; err != nil {
		helpers.AppLogger.Errorf("更新刮削媒体失败：id=%d %v", sm.ID, err)
	}
}

// 状态改为正在刮削
func (sm *ScrapeMediaFile) Scraping() {
	sm.Status = ScrapeMediaStatusScraping
	// 保存到数据库
	updateData := make(map[string]any)
	updateData["status"] = sm.Status
	// 提交写入请求（同步）
	if err := db.Db.Model(&ScrapeMediaFile{}).Where("id = ?", sm.ID).Updates(updateData).Error; err != nil {
		helpers.AppLogger.Errorf("更新刮削媒体失败：id=%d %v", sm.ID, err)
	}
}

// 状态改为刮削完成
func (sm *ScrapeMediaFile) ScrapeFinish() {
	sm.Status = ScrapeMediaStatusScraped
	sm.ScrapeTime = time.Now().Unix()
	sm.FailedReason = ""
	sm.IsReScrape = false
	// 保存到数据库
	updateData := make(map[string]any)
	updateData["status"] = sm.Status
	updateData["scraped_at"] = sm.ScrapeTime
	updateData["failure_reason"] = sm.FailedReason
	updateData["new_path_name"] = sm.NewPathName
	updateData["new_video_base_name"] = sm.NewVideoBaseName
	updateData["video_ext"] = sm.VideoExt
	updateData["new_season_path_name"] = sm.NewSeasonPathName
	updateData["re_scrape_needed"] = sm.IsReScrape
	if err := db.Db.Model(&ScrapeMediaFile{}).Where("id = ?", sm.ID).Updates(updateData).Error; err != nil {
		helpers.AppLogger.Errorf("更新刮削媒体失败：id=%d %v", sm.ID, err)
	}
	sm.Media.Status = MediaStatusScraped
	sm.Media.Save()
}

func (sm *ScrapeMediaFile) StatusScrapeFinish() {
	sm.Status = ScrapeMediaStatusScraped
	sm.RenameTime = time.Now().Unix()
	// 保存到数据库
	updateData := make(map[string]any)
	updateData["status"] = sm.Status
	// 提交写入请求（同步）
	if err := db.Db.Model(&ScrapeMediaFile{}).Where("id = ?", sm.ID).Updates(updateData).Error; err != nil {
		helpers.AppLogger.Errorf("更新刮削媒体失败：id=%d %v", sm.ID, err)
	}
}

func (sm *ScrapeMediaFile) Renaming() {
	sm.Status = ScrapeMediaStatusRenaming
	// 保存到数据库
	updateData := make(map[string]any)
	updateData["status"] = sm.Status
	if err := db.Db.Model(&ScrapeMediaFile{}).Where("id = ?", sm.ID).Updates(updateData).Error; err != nil {
		helpers.AppLogger.Errorf("更新刮削媒体失败：id=%d %v", sm.ID, err)
	}
}

func (sm *ScrapeMediaFile) StatusFinish() {
	sm.Status = ScrapeMediaStatusRenamed
	sm.RenameTime = time.Now().Unix()
	// 保存到数据库
	updateData := make(map[string]any)
	updateData["status"] = sm.Status
	updateData["renamed_at"] = sm.RenameTime
	if err := db.Db.Model(&ScrapeMediaFile{}).Where("id = ?", sm.ID).Updates(updateData).Error; err != nil {
		helpers.AppLogger.Errorf("更新刮削媒体失败：id=%d %v", sm.ID, err)
	}
}

func (sm *ScrapeMediaFile) RenameFailed(reason string) {
	sm.Status = ScrapeMediaStatusRenameFailed
	sm.FailedReason = reason
	sm.RenameTime = time.Now().Unix()
	// 保存到数据库
	updateData := make(map[string]any)
	updateData["status"] = sm.Status
	updateData["failure_reason"] = sm.FailedReason
	updateData["renamed_at"] = sm.RenameTime
	if err := db.Db.Model(&ScrapeMediaFile{}).Where("id = ?", sm.ID).Updates(updateData).Error; err != nil {
		helpers.AppLogger.Errorf("更新刮削媒体失败：id=%d %v", sm.ID, err)
	}
	notif := &Notification{
		Type:      ScrapeError,
		Title:     fmt.Sprintf("❌ %s 整理失败", sm.Name),
		Content:   fmt.Sprintf("失败原因：%s\n⏰ 时间：%s", sm.FailedReason, time.Now().Format("2006-01-02 15:04:05")),
		Timestamp: time.Now(),
		Priority:  NormalPriority,
	}
	if notificationmanager.GlobalEnhancedNotificationManager != nil {
		notificationmanager.GlobalEnhancedNotificationManager.EnqueueNotification(notif)
	}
}

func (sm *ScrapeMediaFile) RemoveMovieTmpFile(sp *ScrapePath, task *DbUploadTask) {
	if sp.ScrapeType == ScrapeTypeOnlyRename {
		return
	}
	sourcepath := sm.GetTmpFullMoviePath()
	e := 0
	if sp.ScrapeType == ScrapeTypeOnly {
		// 仅刮削模式下，检查文件使用文件名
		imageList := []string{"poster.jpg", "clearlogo.jpg", "clearart.jpg", "square.jpg", "logo.jpg", "fanart.jpg", "backdrop.jpg", "background.jpg", "4kbackground.jpg", "thumb.jpg", "banner.jpg", "disc.jpg"}
		for _, image := range imageList {
			n := sp.GetMovieRealName(sm, image, "image")
			imageFile := filepath.Join(sourcepath, n)
			// 判断文件是否存在
			if helpers.PathExists(imageFile) {
				e++
			}
		}
		// 判断 NFO 文件是否存在
		nfo := sp.GetMovieRealName(sm, "nfo", "nfo")
		nfoFile := filepath.Join(sourcepath, nfo)
		if helpers.PathExists(nfoFile) {
			e++
		}
	} else {
		// 检查目录是否为空
		dirEntries, _ := os.ReadDir(sourcepath)
		if len(dirEntries) > 0 {
			e++
		}
	}
	if e == 0 {
		if sourcepath != sp.SourcePathId {
			if helpers.PathExists(sourcepath) {
				// 删除目录
				os.Remove(sourcepath)
				helpers.AppLogger.Infof("删除电影 %s 的刮削临时目录 %s 成功", sm.Name, sourcepath)
			}
		}
	} else {
		helpers.AppLogger.Warnf("电影 %s 的刮削临时目录下还有其他文件，不能删除整个目录 %s", sm.Name, sourcepath)
		return
	}
}

func (sm *ScrapeMediaFile) RemoveTvShowTmpFile(sp *ScrapePath, task *DbUploadTask) {
	// 查询电视剧下的所有集
	// 检查是否有未完成整理的集
	// 检查是否全部上传完成
	episodeMediaFiles := GetAllEpisodeByTvshow(sm.TmdbId, sm.BatchNo)
	helpers.AppLogger.Infof("电视剧 %s 共包含 %d 集", sm.Name, len(episodeMediaFiles))
	// 使用集 ID 查询上传任务是否完成
	allUploaded := true
	for _, episodeMedia := range episodeMediaFiles {
		if slices.Contains([]ScrapeMediaStatus{ScrapeMediaStatusScanned, ScrapeMediaStatusScraped, ScrapeMediaStatusScraping, ScrapeMediaStatusRenaming}, episodeMedia.Status) {
			allUploaded = false
			helpers.AppLogger.Infof("电视剧 %s 季 %d 集 %d 的状态：%s，未完成整理", episodeMedia.Name, episodeMedia.SeasonNumber, episodeMedia.EpisodeNumber, episodeMedia.Status)
			break
		} else {
			// helpers.AppLogger.Infof("电视剧 %s 季 %d 集 %d 的状态：%s，已整理或整理失败", episodeMedia.Name, episodeMedia.SeasonNumber, episodeMedia.EpisodeNumber, episodeMedia.Status)
		}
		count := GetUnFinishUploadTaskCountByScrapeMediaId(episodeMedia.ID)
		// helpers.AppLogger.Infof("电视剧 %s 季 %d 集 %d 的状态：%s，剩余未上传完成的文件数量：%d", episodeMedia.Name, episodeMedia.SeasonNumber, episodeMedia.EpisodeNumber, episodeMedia.Status, count)
		if count > 0 {
			allUploaded = false
			break
		}
	}
	if !allUploaded {
		helpers.AppLogger.Infof("电视剧 %s 还有未完成上传的集，不能删除刮削临时目录", sm.Name)
		return
	}
	// 检查电视剧目录是否可以删除
	tvShowPath := sm.GetTmpFullTvshowPath()
	// 检查电视剧目录是否为空
	dirEntries, _ := os.ReadDir(tvShowPath)
	if len(dirEntries) == 0 {
		os.RemoveAll(tvShowPath)
		helpers.AppLogger.Infof("删除电视剧 %s 的刮削临时目录 %s 成功", sm.Name, tvShowPath)
	} else {
		helpers.AppLogger.Warnf("电视剧 %s 的刮削临时目录 %s 下还有其他文件，不能删除整个目录", sm.Name, tvShowPath)
		return
	}
}

// 状态改为完成
// 上传完成以后，只处理自己
func (sm *ScrapeMediaFile) RemoveTmpFiles(task *DbUploadTask) {
	if task != nil {
		os.Remove(task.LocalFullPath)
		helpers.AppLogger.Infof("删除影视剧 %s 的刮削临时文件 %s 成功", sm.Name, task.LocalFullPath)
		if task.IsSeasonOrTvshowFile {
			return
		}
	}
	// 检查来源目录是否为空，如果是空则删除
	sp := GetScrapePathByID(sm.ScrapePathId)
	if sp == nil {
		helpers.AppLogger.Errorf("获取刮削路径失败：id=%d", sm.ScrapePathId)
		return
	}
	sp.Init()
	sm.ScrapeRootPath = sp.ScrapeRootPath
	// 清理临时文件
	if sm.MediaType != MediaTypeTvShow {
		sm.RemoveMovieTmpFile(sp, task)
	} else {
		sm.RemoveTvShowTmpFile(sp, task)
	}
}

// 源文件不存在则标记为成功
// 目标文件已存在则标记为成功
func (sm *ScrapeMediaFile) FinishFromRenaming() error {
	if sm.Status != ScrapeMediaStatusRenaming && sm.Status != ScrapeMediaStatusScraped {
		return nil
	}
	sm.Status = ScrapeMediaStatusRenamed
	sm.RenameTime = time.Now().Unix()
	return sm.save()
}

func (sm *ScrapeMediaFile) isNewTemplateSyntax(template string) bool {
	hasIf := strings.Contains(template, "{% if")
	hasVariable := strings.Contains(template, "{{") && strings.Contains(template, "}}")
	return hasIf || hasVariable
}

func (sm *ScrapeMediaFile) buildTemplateContext() pongo2.Context {
	ctx := pongo2.Context{
		"title":         sm.Name,
		"year":          sm.Year,
		"tmdbid":        sm.TmdbId,
		"videoFormat":   sm.Resolution,
		"edition":       sm.ResolutionLevel,
		"fileExt":       sm.VideoExt,
		"original_name": sm.VideoFilename,
	}

	if sm.Media != nil {
		ctx["original_title"] = sm.Media.OriginalName
		ctx["original_language"] = sm.Media.OriginalLanguage
		ctx["imdbid"] = sm.Media.ImdbId
		ctx["runtime"] = sm.Media.Runtime
		ctx["overview"] = sm.Media.Overview
		ctx["vote_average"] = sm.Media.VoteAverage

		if sm.VideoCodec != nil {
			ctx["videoCodec"] = sm.VideoCodec.Codec
		}

		if len(sm.AudioCodec) > 0 {
			ctx["audioCodec"] = sm.AudioCodec[0].Codec
		}

		actorCount := len(sm.Media.Actors)
		if actorCount >= 3 {
			ctx["actors"] = "多人演员"
		} else if actorCount > 1 {
			actorNames := make([]string, 0)
			for _, actor := range sm.Media.Actors {
				actorNames = append(actorNames, actor.Name)
			}
			ctx["actors"] = strings.Join(actorNames, ", ")
		} else if actorCount == 1 {
			ctx["actors"] = sm.Media.Actors[0].Name
		} else {
			ctx["actors"] = ""
		}
		// {{actor}} 是历史文档中的写法，取值与 {{actors}} 相同
		ctx["actor"] = ctx["actors"]

		if sm.Media.Num != "" {
			ctx["num"] = sm.Media.Num
		}
	}

	if sm.MediaType == MediaTypeTvShow {
		ctx["season"] = sm.SeasonNumber
		ctx["episode"] = sm.EpisodeNumber

		if sm.SeasonNumber >= 0 && sm.EpisodeNumber > 0 {
			ctx["season_episode"] = fmt.Sprintf("S%02dE%02d", sm.SeasonNumber, sm.EpisodeNumber)
		}

		if sm.MediaEpisode != nil {
			ctx["episode_title"] = sm.MediaEpisode.EpisodeName
		}

		if sm.MediaSeason != nil {
			ctx["season_year"] = sm.MediaSeason.Year
		} else if sm.MediaEpisode != nil {
			ctx["season_year"] = sm.MediaEpisode.Year
		}
	}

	return ctx
}

func (sm *ScrapeMediaFile) renderNewTemplate(template string) string {
	ctx := sm.buildTemplateContext()
	tpl, err := pongo2.FromString(template)
	if err != nil {
		helpers.AppLogger.Errorf("新模板解析失败：%v", err)
		return ""
	}
	out, err := tpl.Execute(ctx)
	if err != nil {
		helpers.AppLogger.Errorf("新模板渲染失败：%v", err)
		return ""
	}
	return out
}

// 单花括号的变量占位符，只匹配纯字母和下划线，避免误伤 {tmdbid-157336} 这类输出
var templateVarPattern = regexp.MustCompile(`\{[A-Za-z_]+\}`)

// replaceNewSyntaxVars 用新语法的变量取值补齐旧语法里残留的单花括号变量，例如 {videoFormat}。
// 旧语法专有的格式（{tmdb_id}、{bitrate}、{season_number} 等）在此之前已经替换完成，
// 这里只处理仍然残留的占位符，取不到值的占位符原样返回。
func (sm *ScrapeMediaFile) replaceNewSyntaxVars(name string) string {
	ctx := sm.buildTemplateContext()
	return templateVarPattern.ReplaceAllStringFunc(name, func(placeholder string) string {
		value, ok := ctx[strings.Trim(placeholder, "{}")]
		if !ok {
			return placeholder
		}
		return formatTemplateValue(value)
	})
}

// formatTemplateValue 将模板变量取值格式化为字符串，浮点数与新语法（pongo2）的输出保持一致
func formatTemplateValue(value any) string {
	if number, ok := value.(float64); ok {
		return fmt.Sprintf("%f", number)
	}
	return fmt.Sprintf("%v", value)
}

// GenerateNameByTemplateOrKeep 渲染命名模板，渲染结果为空时回退到 fallback。
// 模板变量全部取不到值时（例如媒体类型为其他但 NFO 里没有番号和演员），
// 与“模板留空保留原名称”保持一致的行为，而不是生成只剩扩展名的文件或退回目标根目录。
func (sm *ScrapeMediaFile) GenerateNameByTemplateOrKeep(template, fallback string) string {
	name := helpers.SanitizePathSegments(sm.GenerateNameByTemplate(template))
	if name != "" {
		return name
	}
	keep := helpers.SanitizePathSegments(fallback)
	if keep == "" {
		keep = strings.TrimSuffix(filepath.Base(sm.VideoFilename), filepath.Ext(sm.VideoFilename))
	}
	helpers.AppLogger.Warnf("命名模板 %s 的变量全部为空，保留原名称：%s，视频文件：%s", template, keep, sm.VideoFilename)
	return keep
}

func (sm *ScrapeMediaFile) GenerateNameByTemplate(template string) string {
	if template == "" {
		template = "{title} ({year})"
	}

	if sm.isNewTemplateSyntax(template) {
		return sm.renderNewTemplate(template)
	}

	newName := strings.ReplaceAll(template, "{title}", sm.Name)
	newName = strings.ReplaceAll(newName, "{year}", strconv.Itoa(sm.Year))
	if sm.Resolution != "" {
		newName = strings.ReplaceAll(newName, "{resolution}", sm.Resolution)
	} else {
		newName = strings.ReplaceAll(newName, "{resolution}", "")
	}
	if sm.ResolutionLevel != "" {
		newName = strings.ReplaceAll(newName, "{resolution_level}", sm.ResolutionLevel)
	} else {
		newName = strings.ReplaceAll(newName, "{resolution_level}", "")
	}
	if sm.VideoCodec != nil && sm.VideoCodec.Bitrate != 0 {
		newName = strings.ReplaceAll(newName, "{bitrate}", fmt.Sprintf("%dMbps", sm.VideoCodec.Bitrate/1000000))
	} else {
		newName = strings.ReplaceAll(newName, "{bitrate}", "")
	}
	if sm.TmdbId != 0 {
		newName = strings.ReplaceAll(newName, "{tmdb_id}", fmt.Sprintf("{tmdbid-%d}", sm.TmdbId))
	} else {
		newName = strings.ReplaceAll(newName, "{tmdb_id}", "")
	}
	// 处理 original_title（原始标题）
	if sm.Media != nil && sm.Media.OriginalName != "" {
		newName = strings.ReplaceAll(newName, "{original_title}", sm.Media.OriginalName)
	} else {
		newName = strings.ReplaceAll(newName, "{original_title}", "")
	}
	// 处理 original_name（原始文件名）
	if sm.VideoFilename != "" {
		newName = strings.ReplaceAll(newName, "{original_name}", sm.VideoFilename)
	} else {
		newName = strings.ReplaceAll(newName, "{original_name}", "")
	}
	// 处理演员，{actors} 是当前变量名，{actor} 是历史文档中的写法，两者取值相同
	actorName := ""
	if sm.Media != nil && len(sm.Media.Actors) > 0 {
		if len(sm.Media.Actors) >= 3 {
			actorName = "多人演员"
		} else {
			actorNames := make([]string, 0, len(sm.Media.Actors))
			for _, actor := range sm.Media.Actors {
				actorNames = append(actorNames, actor.Name)
			}
			actorName = strings.Join(actorNames, ", ")
		}
	}
	// {actors} 必须先替换，否则 {actors} 会被 {actor} 的替换切成 "演员s"
	newName = strings.ReplaceAll(newName, "{actors}", actorName)
	newName = strings.ReplaceAll(newName, "{actor}", actorName)
	if sm.Media != nil && sm.Media.Num != "" {
		newName = strings.ReplaceAll(newName, "{num}", sm.Media.Num)
	} else {
		newName = strings.ReplaceAll(newName, "{num}", "")
	}
	if sm.MediaType == MediaTypeTvShow {
		if sm.SeasonNumber >= 0 {
			// 季
			newName = strings.ReplaceAll(newName, "{season_number}", fmt.Sprintf("%d", sm.SeasonNumber))
		} else {
			newName = strings.ReplaceAll(newName, "{season_number}", "")
		}
		// 集
		if sm.EpisodeNumber > 0 {
			newName = strings.ReplaceAll(newName, "{episode_number}", fmt.Sprintf("%d", sm.EpisodeNumber))
		} else {
			newName = strings.ReplaceAll(newName, "{episode_number}", "")
		}
		if sm.SeasonNumber >= 0 && sm.EpisodeNumber > 0 {
			newName = strings.ReplaceAll(newName, "{season_episode}", fmt.Sprintf("S%02dE%02d", sm.SeasonNumber, sm.EpisodeNumber))
		} else {
			newName = strings.ReplaceAll(newName, "{season_episode}", "")
		}
		if sm.MediaEpisode != nil && sm.MediaEpisode.EpisodeName != "" {
			newName = strings.ReplaceAll(newName, "{episode_name}", sm.MediaEpisode.EpisodeName)
		} else {
			newName = strings.ReplaceAll(newName, "{episode_name}", "")
		}
	}
	// 旧语法残留的占位符可能是新语法的变量名，用同一份取值补齐；
	// 仍然取不到值的占位符原样保留，只记录日志，避免改变既有模板的输出
	if templateVarPattern.MatchString(newName) {
		newName = sm.replaceNewSyntaxVars(newName)
		if unresolved := templateVarPattern.FindAllString(newName, -1); len(unresolved) > 0 {
			helpers.AppLogger.Warnf("命名模板 %s 中的变量 %s 无法取值，已原样保留", template, strings.Join(unresolved, "、"))
		}
	}
	return newName
}

// 使用指定的名字和年份重新刮削
func (sm *ScrapeMediaFile) ReScrape(ctx context.Context, name string, year int, tmdbId int64, season int, episode int) error {
	sm.TmdbId = tmdbId
	sm.Name = name
	sm.Year = year
	// 使用该参数在 TMDB 搜索，如果能搜到则更新 TMDB ID。
	settings := GetScrapeSettingsSnapshot()
	tmdbClient, err := settings.GetTmdbClient()
	if err != nil {
		return err
	}
	defer tmdbClient.Close()
	tmdbFailure := func(err error) error {
		return &ScrapeTMDBError{Cause: err, Secrets: []string{settings.GetTmdbApiKey(), settings.GetTmdbAccessToken()}}
	}
	if sm.MediaType == MediaTypeTvShow {
		if tmdbId > 0 {
			// 使用 TMDB ID 直接查询详情
			tvDetail, err := tmdbClient.GetTvDetail(ctx, tmdbId, settings.GetTmdbLanguage())
			if err != nil {
				return tmdbFailure(err)
			}
			if tvDetail == nil {
				return ErrScrapeMediaNotFound
			}
			sm.Name = tvDetail.Name
			sm.Year = helpers.ParseYearFromDate(tvDetail.FirstAirDate)
		} else {
			// 剧集
			tvSearch, err := tmdbClient.SearchTv(ctx, sm.Name, sm.Year, settings.GetTmdbLanguage(), true)
			if err != nil {
				return tmdbFailure(err)
			}
			if len(tvSearch.Results) > 1 {
				return fmt.Errorf("%w：名称 %s，年份 %d", ErrScrapeMediaAmbiguous, sm.Name, sm.Year)
			}
			// 查询第一个
			if len(tvSearch.Results) > 0 {
				sm.TmdbId = tvSearch.Results[0].ID
			} else {
				return fmt.Errorf("%w：名称 %s，年份 %d", ErrScrapeMediaNotFound, sm.Name, sm.Year)
			}
		}
	} else {
		if sm.TmdbId > 0 {
			movieDetail, merror := tmdbClient.GetMovieDetail(ctx, sm.TmdbId, settings.GetTmdbLanguage())
			if merror != nil {
				return tmdbFailure(merror)
			}
			if movieDetail == nil {
				return ErrScrapeMediaNotFound
			}
			sm.Name = movieDetail.Title
			sm.Year = helpers.ParseYearFromDate(movieDetail.ReleaseDate)
		} else {
			// 电影
			movieSearch, err := tmdbClient.SearchMovie(ctx, sm.Name, sm.Year, settings.GetTmdbLanguage(), true, false)
			if err != nil {
				return tmdbFailure(err)
			}
			if len(movieSearch.Results) > 1 {
				return fmt.Errorf("%w：名称 %s，年份 %d", ErrScrapeMediaAmbiguous, sm.Name, sm.Year)
			}
			// 查询第一个
			if len(movieSearch.Results) > 0 {
				sm.TmdbId = movieSearch.Results[0].ID
			} else {
				return fmt.Errorf("%w：名称 %s，年份 %d", ErrScrapeMediaNotFound, sm.Name, sm.Year)
			}
		}
	}
	oldStatus := sm.Status

	if oldStatus == ScrapeMediaStatusScrapeFailed || oldStatus == ScrapeMediaStatusScanned {
		mediaId := sm.MediaId
		if sm.MediaType == MediaTypeTvShow {
			// 将所有关联的 ScrapeMediaFile 设置为未刮削
			updateData := make(map[string]any)
			updateData["re_scrape_needed"] = true
			updateData["re_scraped_at"] = time.Now().Unix()
			updateData["name"] = sm.Name
			updateData["year"] = sm.Year
			updateData["tmdb_id"] = sm.TmdbId
			updateData["status"] = ScrapeMediaStatusScanned
			updateData["media_season_id"] = 0
			updateData["media_episode_id"] = 0
			updateData["failure_reason"] = ""
			updateData["media_id"] = 0
			if err := db.Db.Where("id = ?", mediaId).Delete(&Media{}).Error; err != nil {
				return err
			}
			if err := db.Db.Where("media_id = ?", mediaId).Delete(&MediaSeason{}).Error; err != nil {
				return err
			}
			if err := db.Db.Where("media_id = ?", mediaId).Delete(&MediaEpisode{}).Error; err != nil {
				return err
			}
			if sm.TvshowPathId != "" {
				edb := db.Db.Model(&ScrapeMediaFile{}).Where("scrape_path_id = ? AND tvshow_path_id = ? AND batch_no = ?", sm.ScrapePathId, sm.TvshowPathId, sm.BatchNo).Updates(updateData)
				if err := edb.Error; err != nil {
					return err
				}
				helpers.AppLogger.Infof("重新刮削时更新电视剧内所有剧集成功, 影响 %d 行 %+v", edb.RowsAffected, updateData)
			} else if sm.TvshowPath != "" {
				edb := db.Db.Model(&ScrapeMediaFile{}).Where("scrape_path_id = ? AND tvshow_path = ? AND batch_no = ?", sm.ScrapePathId, sm.TvshowPath, sm.BatchNo).Updates(updateData)
				if err := edb.Error; err != nil {
					return err
				}
				helpers.AppLogger.Infof("重新刮削时更新电视剧内所有剧集成功, 影响 %d 行 %+v", edb.RowsAffected, updateData)
			}
			if err := db.Db.Model(ScrapeMediaFile{}).Where("id = ?", sm.ID).Updates(updateData).Error; err != nil {
				return err
			} else {
				helpers.AppLogger.Infof("重新刮削时更新剧集成功, %d => %+v", sm.ID, updateData)
				sm.IsReScrape = true
				sm.ReScrapeTime = time.Now().Unix()
				sm.Status = ScrapeMediaStatusScanned
				sm.MediaId = 0
				sm.MediaSeasonId = 0
				sm.MediaEpisodeId = 0
				sm.FailedReason = ""
			}
			hasEdit := false
			// 检查输入的季是否存在
			if season > 0 {
				tvSeason, err := tmdbClient.GetTvSeasonDetail(ctx, sm.TmdbId, season, settings.GetTmdbLanguage())
				if err != nil || tvSeason == nil {
					if err == nil {
						err = ErrScrapeMediaNotFound
					} else {
						err = tmdbFailure(err)
					}
					serr := fmt.Errorf("查询 TMDB 剧集第 %d 季失败：%w", season, err)
					return serr
				} else {
					sm.SeasonNumber = season
					hasEdit = true
				}
				// 检查集是否存在
				if episode > 0 {
					tvEpisode, err := tmdbClient.GetTvEpisodeDetail(ctx, sm.TmdbId, season, episode, settings.GetTmdbLanguage())
					if err != nil || tvEpisode == nil {
						if err == nil {
							err = ErrScrapeMediaNotFound
						} else {
							err = tmdbFailure(err)
						}
						serr := fmt.Errorf("查询 TMDB 剧集第 %d 季第 %d 集失败：%w", season, episode, err)
						return serr
					} else {
						sm.EpisodeNumber = episode
						hasEdit = true
					}
				}
				// 保存
				if hasEdit {
					if err := sm.save(); err != nil {
						return err
					}
				}
			}
		} else {
			sm.IsReScrape = true
			sm.ReScrapeTime = time.Now().Unix()
			sm.Status = ScrapeMediaStatusScanned
			sm.FailedReason = ""
			sm.MediaId = 0
			if err := db.Db.Where("id = ?", mediaId).Delete(&Media{}).Error; err != nil {
				return err
			}
			if err := sm.save(); err != nil {
				return err
			}
		}
	}
	if oldStatus == ScrapeMediaStatusRenamed {
		sm.Status = ScrapeMediaStatusRollbacking
		if err := sm.save(); err != nil {
			return err
		}
		if sm.MediaType == MediaTypeTvShow {
			// 将所有关联的 ScrapeMediaFile 设置为回滚中
			updateData := make(map[string]any)
			updateData["name"] = sm.Name
			updateData["year"] = sm.Year
			updateData["tmdb_id"] = sm.TmdbId
			updateData["status"] = ScrapeMediaStatusRollbacking
			updateData["failure_reason"] = ""
			if sm.TvshowPathId != "" {
				if err := db.Db.Model(&ScrapeMediaFile{}).Where("tvshow_path_id = ? and batch_no = ?", sm.TvshowPathId, sm.BatchNo).Updates(updateData).Error; err != nil {
					return err
				}
			} else {
				if err := db.Db.Model(&ScrapeMediaFile{}).Where("path_id = ? and batch_no = ?", sm.PathId, sm.BatchNo).Updates(updateData).Error; err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (sm *ScrapeMediaFile) ExtractSeasonEpisode(sp *ScrapePath) error {
	if sm.EpisodeNumber == -1 {
		// 先识别季集
		info := helpers.ExtractMediaInfoRe(sm.VideoFilename, false, true, sp.VideoExtList, sp.DeleteKeyword...)
		if info == nil {
			helpers.AppLogger.Errorf("使用正则从文件名中提取媒体信息失败，文件名 %s", sm.VideoFilename)
			return errors.New("使用正则从文件名中提取媒体信息失败")
		}
		sm.EpisodeNumber = info.Episode
		sm.SeasonNumber = info.Season
		helpers.AppLogger.Infof("从文件名中提取到季集：%s %d, %d", sm.VideoFilename, sm.SeasonNumber, sm.EpisodeNumber)
	}
	// 提取季相对目录（相对来源目录）
	relSeasonPath, _ := filepath.Rel(sm.SourcePath, sm.TvshowPath)
	// 分割路径
	pathPartCount := strings.Count(relSeasonPath, string(os.PathSeparator))
	seasonFolderNumber := helpers.ExtractSeasonsFromSeasonPath(filepath.Base(sm.TvshowPath))
	helpers.AppLogger.Infof("季相对目录：%s", relSeasonPath)
	helpers.AppLogger.Infof("识别到的季编号：%d, 路径切片数量：%d", seasonFolderNumber, pathPartCount)
	if seasonFolderNumber >= 0 && pathPartCount >= 1 {
		// 有季文件夹
		sm.Path = sm.TvshowPath
		sm.PathId = sm.TvshowPathId
		sm.TvshowPath = filepath.Dir(sm.Path)
		if sm.SourceType != SourceType115 {
			sm.TvshowPathId = filepath.Dir(sm.PathId)
		} else {
			sm.TvshowPathId = ""
		}
		helpers.AppLogger.Infof("识别到有季文件夹，电视剧路径：%s， 季路径：%s", sm.TvshowPath, sm.Path)
		if sm.SeasonNumber == -1 {
			// 从季文件夹中提取
			sm.SeasonNumber = seasonFolderNumber
			helpers.AppLogger.Infof("从季文件夹中提取到季数：%d", sm.SeasonNumber)
		}
	} else {
		// 无季文件夹
		helpers.AppLogger.Infof("识别到无季文件夹，电视剧路径：%s", sm.TvshowPath)
		seasonNumber := helpers.ExtractSeasonFromTvshowPath(sm.TvshowPath)
		if seasonNumber != -1 {
			sm.SeasonNumber = seasonNumber
			helpers.AppLogger.Infof("从电视剧文件夹中提取到季数：%d", sm.SeasonNumber)
		}
	}
	if sm.SeasonNumber == -1 {
		sm.SeasonNumber = 1
		helpers.AppLogger.Warnf("未能从文件名、季文件夹和电视剧文件夹中识别到季数，兜底使用第 1 季，文件名：%s，电视剧路径：%s，季路径：%s", sm.VideoFilename, sm.TvshowPath, sm.Path)
	}
	sm.Save()
	return nil
}

// 返回电影或电视剧的目标目录路径
func (sm *ScrapeMediaFile) GetMovieOrTvshowDestPath() (string, string) {
	newPathId := sm.NewPathId
	if sm.ScrapeType == ScrapeTypeOnly {
		if sm.TvshowPath != "" {
			newPathId = sm.TvshowPathId
		} else {
			newPathId = sm.PathId
		}
	}
	return sm.GetDestFullMoviePath(), newPathId
}

// 返回来源端的电影路径，会去掉 sp.SourcePath
// 例如 电影/我是一个中国人 (2025)
func (sm *ScrapeMediaFile) GetRemoteMoviePath() string {
	return strings.Replace(sm.Path, sm.SourcePath, "", 1)
}

// 来源端是否有季文件夹
func (sm *ScrapeMediaFile) HasRemoteSeasonPath() bool {
	return sm.Path != ""
}

// 返回完整的来源端电影路径
func (sm *ScrapeMediaFile) GetRemoteFullMoviePath() string {
	return filepath.Join(sm.SourcePath, sm.GetRemoteMoviePath())
}

// 返回来源端的电视剧路径，会去掉 sp.SourcePath
// 例如 电视剧/我是一个中国人 (2025)
func (sm *ScrapeMediaFile) GetRemoteTvshowPath() string {
	return strings.Replace(sm.TvshowPath, sm.SourcePath, "", 1)
}

// 返回完整的来源端电视剧路径
func (sm *ScrapeMediaFile) GetRemoteFullTvshowPath() string {
	return sm.TvshowPath
}

// 返回来源端的季路径，会去掉 sp.SourcePath
// 例如：电视剧/我是一个中国人 (2025)/Season 1
func (sm *ScrapeMediaFile) GetRemoteSeasonPath() string {
	if sm.Path != "" {
		return strings.Replace(sm.Path, sm.TvshowPath, "", 1)
	}
	return ""
}

// 返回完整的来源端季路径
func (sm *ScrapeMediaFile) GetRemoteFullSeasonPath() string {
	if sm.Path == "" {
		return sm.TvshowPath
	}
	return sm.Path
}

// 返回目标端电影路径
// 例如：华语电影/毕正明的证明 (2025)
func (sm *ScrapeMediaFile) GetDestMoviePath() string {
	remotePath := sm.GetRemoteMoviePath()
	if sm.ScrapeType == ScrapeTypeOnly {
		return remotePath
	}
	if sm.EnableCategory && sm.CategoryName != "" {
		return filepath.Join(sm.CategoryName, sm.NewPathName)
	}
	return sm.NewPathName
}

// 返回目标端电视剧路径
// 例如：国产剧剧/我是一个中国人 (2025)
func (sm *ScrapeMediaFile) GetDestTvshowPath() string {
	remotePath := sm.GetRemoteTvshowPath()
	if sm.ScrapeType == ScrapeTypeOnly {
		return remotePath
	}
	if sm.EnableCategory && sm.CategoryName != "" {
		return filepath.Join(sm.CategoryName, sm.NewPathName)
	}
	return sm.NewPathName
}

// 返回目标端季路径
func (sm *ScrapeMediaFile) GetDestSeasonPath() string {
	remoteSeasonPath := sm.GetRemoteSeasonPath()
	if sm.ScrapeType == ScrapeTypeOnly {
		return remoteSeasonPath
	}
	return fmt.Sprintf("Season %d", sm.SeasonNumber)
}

// 返回电影的临时刮削目录完整路径
func (sm *ScrapeMediaFile) GetTmpFullMoviePath() string {
	return filepath.Join(sm.ScrapeRootPath, sm.GetDestMoviePath())
}

func (sm *ScrapeMediaFile) GetTmpFullTvshowPath() string {
	return filepath.Join(sm.ScrapeRootPath, sm.GetDestTvshowPath())
}

func (sm *ScrapeMediaFile) GetTmpFullSeasonPath() string {
	return filepath.Join(sm.GetTmpFullTvshowPath(), sm.GetDestSeasonPath())
}

// 返回电影的目标端完整路径
func (sm *ScrapeMediaFile) GetDestFullMoviePath() string {
	path := filepath.Join(sm.DestPath, sm.GetDestMoviePath())
	if sm.ScrapeType == ScrapeTypeOnly {
		path = filepath.Join(sm.SourcePath, sm.GetDestMoviePath())
	}

	// helpers.AppLogger.Debugf("电影目标端完整路径：%s", path)
	return path
}

// 返回电视剧的目标端完整路径
func (sm *ScrapeMediaFile) GetDestFullTvshowPath() string {
	path := filepath.Join(sm.DestPath, sm.GetDestTvshowPath())
	if sm.ScrapeType == ScrapeTypeOnly {
		path = filepath.Join(sm.SourcePath, sm.GetDestTvshowPath())
	}
	return path
}

// 返回目标端季路径完整路径
func (sm *ScrapeMediaFile) GetDestFullSeasonPath() string {
	return filepath.Join(sm.GetDestFullTvshowPath(), sm.GetDestSeasonPath())
}

// 生成季的 NFO 文件的名字
// 如果有单独的季目录，则命名为 season.nfo
// 如果没有单独的季目录，则命名为 season01.nfo
func (sm *ScrapeMediaFile) GetSeasonNfoName() string {
	hasSeasonPath := sm.HasRemoteSeasonPath()
	if sm.ScrapeType == ScrapeTypeOnly {
		if !hasSeasonPath {
			return fmt.Sprintf("season%02d.nfo", sm.MediaSeason.SeasonNumber)
		} else {
			return "season.nfo"
		}
	}
	return "season.nfo"
}

// 返回集的 NFO 文件名
func (sm *ScrapeMediaFile) GetEpisodeNfoName() string {
	return fmt.Sprintf("%s.nfo", sm.NewVideoBaseName)
}

// 返回集的封面文件名
func (sm *ScrapeMediaFile) GetEpisodePosterName() string {
	return fmt.Sprintf("%s.jpg", sm.NewVideoBaseName)
}

func GetScrapeMediaByVideoFileId(videoFileId string) (*ScrapeMediaFile, error) {
	var media ScrapeMediaFile
	err := db.Db.Where("video_file_id = ?", videoFileId).First(&media).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &media, nil
}

// 从数据库中查询所有 ScrapeMedia 记录
// 按 ID 倒序
// 先查询总数
// 再查询列表
func GetScrapeMediaFiles(ctx context.Context, page int, pageSize int, mediaType string, status string, name string) (int64, []*ScrapeMediaFile, error) {
	offset := (page - 1) * pageSize
	var scrapeMediaFiles []*ScrapeMediaFile
	tx := db.Db.WithContext(ctx).Order("id desc").Offset(offset).Limit(pageSize).Order("id DESC")
	txc := db.Db.WithContext(ctx).Model(&ScrapeMediaFile{})
	condition := make(map[string]any)
	if mediaType != "" {
		condition["media_type"] = mediaType
	}
	if status != "" {
		condition["status"] = status
	}
	if len(condition) > 0 {
		tx.Where(condition)
		txc.Where(condition)
	}
	if name != "" {
		tx.Where("(path LIKE ? OR video_file_name LIKE ? OR name LIKE ?)", fmt.Sprintf("%%%s%%", name), fmt.Sprintf("%%%s%%", name), fmt.Sprintf("%%%s%%", name))
		txc.Where("(path LIKE ? OR video_file_name LIKE ? OR name LIKE ?)", fmt.Sprintf("%%%s%%", name), fmt.Sprintf("%%%s%%", name), fmt.Sprintf("%%%s%%", name))
	}
	err := tx.Find(&scrapeMediaFiles).Error
	if err != nil {
		return 0, nil, err
	}
	var total int64
	err = txc.Count(&total).Error
	if err != nil {
		return 0, nil, err
	}
	// helpers.AppLogger.Infof("查询 ScrapeMedia 总数：%d，当前页 %d，offset %d，数量：%d", total, page, offset, len(scrapeMediaFiles))
	scrapeMediaFiles, err = decodeScrapeMediaFiles(ctx, scrapeMediaFiles)
	return total, scrapeMediaFiles, err
}

// 查询所有待刮削或者待整理的记录，不分页
func GetAllScannedScrapeMediaFiles(scrapePathId uint, mediaType MediaType) []*ScrapeMediaFile {
	var scrapeMediaFiles []*ScrapeMediaFile
	if err := db.Db.Where("scrape_path_id = ? AND status IN ? AND media_type = ?", scrapePathId, []ScrapeMediaStatus{ScrapeMediaStatusScanned, ScrapeMediaStatusScraped}, mediaType).Order("id desc").Find(&scrapeMediaFiles).Error; err != nil {
		helpers.AppLogger.Errorf("查询待刮削文件失败：%v", err)
		return nil
	}
	return DecodeScrapeMediaFile(scrapeMediaFiles)
}

// 查询所有待刮削或者待整理的记录，只取 limit 条
func GetScannedScrapeMediaFiles(scrapePathId uint, mediaType MediaType, limit int) []*ScrapeMediaFile {
	var scrapeMediaFiles []*ScrapeMediaFile
	if err := db.Db.Where("scrape_path_id = ? AND status IN ? AND media_type = ?", scrapePathId, []ScrapeMediaStatus{ScrapeMediaStatusScanned, ScrapeMediaStatusScraped}, mediaType).Order("id desc").Limit(limit).Order("id asc").Find(&scrapeMediaFiles).Error; err != nil {
		helpers.AppLogger.Errorf("查询待刮削文件失败：%v", err)
		return nil
	}
	return DecodeScrapeMediaFile(scrapeMediaFiles)
}

// 查询所有待刮削或者待整理的记录总数
func GetScannedScrapeMediaFilesTotal(scrapePathId uint, mediaType MediaType) int64 {
	var total int64
	if err := db.Db.Model(&ScrapeMediaFile{}).Where("scrape_path_id = ? AND status IN ? AND media_type = ?", scrapePathId, []ScrapeMediaStatus{ScrapeMediaStatusScanned, ScrapeMediaStatusScraped}, mediaType).Count(&total).Error; err != nil {
		helpers.AppLogger.Errorf("查询待刮削文件失败：%v", err)
		return 0
	}
	return total
}

// 电视剧刮削使用，按照 path_id 分组返回（分页查询优化版）
func GetScannedScrapeMediaFilesGroupByTvshowPathId(scrapePathId uint, limit int) []*ScrapeMediaFile {
	// 使用分页查询，每次处理 1000 条记录，避免内存溢出
	const pageSize = 1000
	var page = 1
	var result []*ScrapeMediaFile
	groupedFiles := make(map[string]*ScrapeMediaFile)
	// 分页查询，直到达到 limit 或没有更多数据
	for {
		var pageFiles []*ScrapeMediaFile
		currentOffset := (page - 1) * pageSize
		// 查询当前页的数据
		if err := db.Db.Where("scrape_path_id = ? AND status IN ?", scrapePathId, []ScrapeMediaStatus{ScrapeMediaStatusScanned, ScrapeMediaStatusScraped}).
			Order("id asc").
			Limit(pageSize).
			Offset(currentOffset).
			Find(&pageFiles).Error; err != nil {
			helpers.AppLogger.Errorf("查询待刮削文件失败：%v", err)
			break
		}
		// 如果没有更多数据，退出循环
		if len(pageFiles) == 0 {
			break
		}

		// 处理当前页的数据
		for _, file := range pageFiles {
			key := fmt.Sprintf("%s-%d", file.TvshowPath, file.SeasonNumber)
			if _, exists := groupedFiles[key]; !exists {
				groupedFiles[key] = file
				result = append(result, file)

				// 如果达到限制数量，立即返回
				if len(result) >= limit {
					return DecodeScrapeMediaFile(result)
				}
			}
		}
		if len(pageFiles) < pageSize {
			break
		}
		page++
	}
	if len(result) == 0 {
		return nil
	}
	return DecodeScrapeMediaFile(result)
}

// 查询所有已刮削的记录，不分页
func GetAllScrappedMedialFiles(scrapePathId uint, mediaType MediaType) []*ScrapeMediaFile {
	var scrapeMediaFiles []*ScrapeMediaFile
	if err := db.Db.Where("scrape_path_id = ? AND status = ? AND media_type = ?", scrapePathId, ScrapeMediaStatusScraped, mediaType).Order("id desc").Find(&scrapeMediaFiles).Error; err != nil {
		helpers.AppLogger.Errorf("查询已刮削文件失败：%v", err)
		return nil
	}
	return DecodeScrapeMediaFile(scrapeMediaFiles)
}

// 查询某一季的所有集
func GetScrapeMediaFileIdBySeasonId(seasonMediaId uint) []uint {
	var episodeIds []uint
	if err := db.Db.Model(&ScrapeMediaFile{}).Where("media_season_id = ?", seasonMediaId).Pluck("id", &episodeIds).Error; err != nil {
		helpers.AppLogger.Errorf("查询集 ID 失败：%v", err)
		return nil
	}
	return episodeIds
}

func GetScrapeMediaFilesByIds(ctx context.Context, ids []uint) ([]*ScrapeMediaFile, error) {
	var scrapeMediaFiles []*ScrapeMediaFile
	if err := db.Db.WithContext(ctx).Where("id IN ?", ids).Order("id desc").Find(&scrapeMediaFiles).Error; err != nil {
		return nil, err
	}
	return decodeScrapeMediaFiles(ctx, scrapeMediaFiles)
}

func DecodeScrapeMediaFile(scrapeMediaFiles []*ScrapeMediaFile) []*ScrapeMediaFile {
	files, err := decodeScrapeMediaFiles(context.Background(), scrapeMediaFiles)
	if err != nil {
		helpers.AppLogger.Errorf("查询刮削关联数据失败：%v", err)
	}
	return files
}

func decodeScrapeMediaFiles(ctx context.Context, scrapeMediaFiles []*ScrapeMediaFile) ([]*ScrapeMediaFile, error) {
	if len(scrapeMediaFiles) == 0 {
		return scrapeMediaFiles, nil
	}
	var relationErr error
	mediaIDSet := make(map[uint]struct{}, len(scrapeMediaFiles))
	seasonIDSet := make(map[uint]struct{}, len(scrapeMediaFiles))
	episodeIDSet := make(map[uint]struct{}, len(scrapeMediaFiles))
	mediaIdList := make([]uint, 0, len(scrapeMediaFiles))
	mediaSeasonIdList := make([]uint, 0, len(scrapeMediaFiles))
	mediaEpisodeIdList := make([]uint, 0, len(scrapeMediaFiles))
	// 解码 JSON 字符串并去重收集关联 ID
	for _, sm := range scrapeMediaFiles {
		sm.DecodeJson()
		if sm.MediaId > 0 {
			if _, ok := mediaIDSet[sm.MediaId]; !ok {
				mediaIDSet[sm.MediaId] = struct{}{}
				mediaIdList = append(mediaIdList, sm.MediaId)
			}
		}
		if sm.MediaSeasonId > 0 {
			if _, ok := seasonIDSet[sm.MediaSeasonId]; !ok {
				seasonIDSet[sm.MediaSeasonId] = struct{}{}
				mediaSeasonIdList = append(mediaSeasonIdList, sm.MediaSeasonId)
			}
		}
		if sm.MediaEpisodeId > 0 {
			if _, ok := episodeIDSet[sm.MediaEpisodeId]; !ok {
				episodeIDSet[sm.MediaEpisodeId] = struct{}{}
				mediaEpisodeIdList = append(mediaEpisodeIdList, sm.MediaEpisodeId)
			}
		}
	}
	// 根据 ID 列表查询数据，然后赋值给 mediaFiles
	var medias []*Media
	var mediaSeasons []*MediaSeason
	var mediaEpisodes []*MediaEpisode
	if len(mediaIdList) > 0 {
		if err := db.Db.WithContext(ctx).Where("id IN ?", mediaIdList).Find(&medias).Error; err != nil {
			relationErr = errors.Join(relationErr, err)
		}
	}
	if len(mediaSeasonIdList) > 0 {
		if err := db.Db.WithContext(ctx).Where("id IN ?", mediaSeasonIdList).Find(&mediaSeasons).Error; err != nil {
			relationErr = errors.Join(relationErr, err)
		}
	}
	if len(mediaEpisodeIdList) > 0 {
		if err := db.Db.WithContext(ctx).Where("id IN ?", mediaEpisodeIdList).Find(&mediaEpisodes).Error; err != nil {
			relationErr = errors.Join(relationErr, err)
		}
	}
	mediaMap := make(map[uint]*Media, len(medias))
	for _, m := range medias {
		m.DecodeJson()
		mediaMap[m.ID] = m
	}
	seasonMap := make(map[uint]*MediaSeason, len(mediaSeasons))
	for _, ms := range mediaSeasons {
		seasonMap[ms.ID] = ms
	}
	episodeMap := make(map[uint]*MediaEpisode, len(mediaEpisodes))
	for _, me := range mediaEpisodes {
		me.DecodeJson()
		episodeMap[me.ID] = me
	}
	// 赋值给 mediaFiles
	for _, sm := range scrapeMediaFiles {
		if sm.MediaId > 0 {
			sm.Media = mediaMap[sm.MediaId]
		}
		if sm.MediaSeasonId > 0 {
			sm.MediaSeason = seasonMap[sm.MediaSeasonId]
		}
		if sm.MediaEpisodeId > 0 {
			sm.MediaEpisode = episodeMap[sm.MediaEpisodeId]
		}
	}
	return scrapeMediaFiles, relationErr
}

// 根据 ID 查询 ScrapeMediaFile
func GetScrapeMediaFileById(id uint) *ScrapeMediaFile {
	media, err := ReadScrapeMediaFile(context.Background(), id)
	if err != nil {
		helpers.AppLogger.Errorf("查询 ScrapeMedia 记录失败：%v", err)
	}
	return media
}

// ReadScrapeMediaFile 区分记录缺失与主查询、关联查询故障。
func ReadScrapeMediaFile(ctx context.Context, id uint) (*ScrapeMediaFile, error) {
	var scrapeMediaFile ScrapeMediaFile
	if err := db.Db.WithContext(ctx).Where("id = ?", id).First(&scrapeMediaFile).Error; err != nil {
		return nil, err
	}
	scrapeMediaFile.DecodeJson()
	// 查询关联的数据，已删除的关联可为空，数据库故障必须向调用方传播。
	if err := scrapeMediaFile.queryRelation(); err != nil {
		return &scrapeMediaFile, err
	}
	return &scrapeMediaFile, nil
}

func CheckExistsFileIdAndName(fileId string, scrapePathId uint) bool {
	// helpers.AppLogger.Infof("检查文件是否存在：%s, %s, %d", fileId, fileName, syncPathId)
	var total int64
	err := db.Db.Model(&ScrapeMediaFile{}).Where("video_file_id = ? AND scrape_path_id = ?", fileId, scrapePathId).Count(&total).Error
	if err != nil {
		helpers.AppLogger.Errorf("检查文件是否存在失败：%v", err)
		return false
	}
	return total > 0
}

func CheckScrapeMediaFileExists(fileId string) bool {
	var file ScrapeMediaFile
	db.Db.Where("file_id = ?", fileId).First(&file)
	return file.ID > 0
}

// 将所有 old 状态改为 new 状态
func UpdateScrapeMediaStatus(old, new ScrapeMediaStatus, scrapePathId uint) {
	var err error
	if scrapePathId > 0 {
		err = db.Db.Model(&ScrapeMediaFile{}).Where("scrape_path_id = ? AND status = ?", scrapePathId, old).Update("status", new).Error
	} else {
		err = db.Db.Model(&ScrapeMediaFile{}).Where("status = ?", old).Update("status", new).Error
	}
	if err != nil {
		helpers.AppLogger.Errorf("将全部整理中改为待整理状态失败：%v", err)
	} else {
		helpers.AppLogger.Infof("将全部整理中改为待整理状态成功")
	}
}

func collectPositiveUint(target *[]uint, seen map[uint]struct{}, value uint) {
	if value == 0 {
		return
	}
	if _, ok := seen[value]; ok {
		return
	}
	seen[value] = struct{}{}
	*target = append(*target, value)
}

// DeleteUnreferencedScrapeMetadataTx 仅删除已无任何 ScrapeMediaFile 引用的候选 MediaEpisode、MediaSeason 和 Media。
func DeleteUnreferencedScrapeMetadataTx(tx *gorm.DB, mediaIDs, seasonIDs, episodeIDs []uint) (mediaDeleted, seasonDeleted, episodeDeleted int64, err error) {
	if tx == nil {
		return 0, 0, 0, errors.New("数据库连接为空")
	}
	hasFiles := tx.Migrator().HasTable(&ScrapeMediaFile{})
	hasEpisodes := tx.Migrator().HasTable(&MediaEpisode{})
	hasSeasons := tx.Migrator().HasTable(&MediaSeason{})
	hasMedia := tx.Migrator().HasTable(&Media{})

	const chunkSize = 500

	if hasEpisodes {
		if len(episodeIDs) > 0 {
			for batch := range slices.Chunk(episodeIDs, chunkSize) {
				query := tx.Where("id IN ?", batch)
				if hasFiles {
					query = query.Where("NOT EXISTS (SELECT 1 FROM scrape_media_files f WHERE f.media_episode_id = media_episodes.id)")
				}
				res := query.Delete(&MediaEpisode{})
				if res.Error != nil {
					return mediaDeleted, seasonDeleted, episodeDeleted, res.Error
				}
				episodeDeleted += res.RowsAffected
			}
		}
		if len(mediaIDs) > 0 {
			for batch := range slices.Chunk(mediaIDs, chunkSize) {
				query := tx.Where("media_id IN ?", batch)
				if hasFiles {
					query = query.Where("NOT EXISTS (SELECT 1 FROM scrape_media_files f WHERE f.media_episode_id = media_episodes.id)").
						Where("NOT EXISTS (SELECT 1 FROM scrape_media_files f WHERE f.media_id = media_episodes.media_id)")
				}
				res := query.Delete(&MediaEpisode{})
				if res.Error != nil {
					return mediaDeleted, seasonDeleted, episodeDeleted, res.Error
				}
				episodeDeleted += res.RowsAffected
			}
		}
	}

	if hasSeasons {
		if len(seasonIDs) > 0 {
			for batch := range slices.Chunk(seasonIDs, chunkSize) {
				query := tx.Where("id IN ?", batch)
				if hasFiles {
					query = query.Where("NOT EXISTS (SELECT 1 FROM scrape_media_files f WHERE f.media_season_id = media_seasons.id)")
				}
				if hasEpisodes {
					query = query.Where("NOT EXISTS (SELECT 1 FROM media_episodes e WHERE e.media_season_id = media_seasons.id)")
				}
				res := query.Delete(&MediaSeason{})
				if res.Error != nil {
					return mediaDeleted, seasonDeleted, episodeDeleted, res.Error
				}
				seasonDeleted += res.RowsAffected
			}
		}
		if len(mediaIDs) > 0 {
			for batch := range slices.Chunk(mediaIDs, chunkSize) {
				query := tx.Where("media_id IN ?", batch)
				if hasFiles {
					query = query.Where("NOT EXISTS (SELECT 1 FROM scrape_media_files f WHERE f.media_season_id = media_seasons.id)").
						Where("NOT EXISTS (SELECT 1 FROM scrape_media_files f WHERE f.media_id = media_seasons.media_id)")
				}
				if hasEpisodes {
					query = query.Where("NOT EXISTS (SELECT 1 FROM media_episodes e WHERE e.media_season_id = media_seasons.id)")
				}
				res := query.Delete(&MediaSeason{})
				if res.Error != nil {
					return mediaDeleted, seasonDeleted, episodeDeleted, res.Error
				}
				seasonDeleted += res.RowsAffected
			}
		}
	}

	if hasMedia && len(mediaIDs) > 0 {
		for batch := range slices.Chunk(mediaIDs, chunkSize) {
			query := tx.Where("id IN ?", batch)
			if hasFiles {
				query = query.Where("NOT EXISTS (SELECT 1 FROM scrape_media_files f WHERE f.media_id = media.id)")
			}
			if hasSeasons {
				query = query.Where("NOT EXISTS (SELECT 1 FROM media_seasons s WHERE s.media_id = media.id)")
			}
			if hasEpisodes {
				query = query.Where("NOT EXISTS (SELECT 1 FROM media_episodes e WHERE e.media_id = media.id)")
			}
			res := query.Delete(&Media{})
			if res.Error != nil {
				return mediaDeleted, seasonDeleted, episodeDeleted, res.Error
			}
			mediaDeleted += res.RowsAffected
		}
	}

	return mediaDeleted, seasonDeleted, episodeDeleted, nil
}

// 清除所有刮削失败的记录，并按引用计数安全回收不再被引用的 Media、MediaSeason 和 MediaEpisode。
func ClearFailedScrapeRecords(ids []uint) error {
	if db.Db == nil {
		return errors.New("数据库连接为空")
	}
	err := db.Db.Transaction(func(tx *gorm.DB) error {
		var failedScrapeMediaFiles []ScrapeMediaFile
		query := tx.Select("id", "media_id", "media_season_id", "media_episode_id")
		if len(ids) == 0 {
			query = query.Where("status = ?", ScrapeMediaStatusScrapeFailed)
		} else {
			query = query.Where("id IN ?", ids)
		}
		if err := query.Find(&failedScrapeMediaFiles).Error; err != nil {
			return err
		}
		if len(failedScrapeMediaFiles) == 0 {
			return nil
		}

		idArray := make([]uint, 0, len(failedScrapeMediaFiles))
		mediaIDs := make([]uint, 0, len(failedScrapeMediaFiles))
		seasonIDs := make([]uint, 0, len(failedScrapeMediaFiles))
		episodeIDs := make([]uint, 0, len(failedScrapeMediaFiles))
		seenMedia := make(map[uint]struct{}, len(failedScrapeMediaFiles))
		seenSeason := make(map[uint]struct{}, len(failedScrapeMediaFiles))
		seenEpisode := make(map[uint]struct{}, len(failedScrapeMediaFiles))
		for _, sm := range failedScrapeMediaFiles {
			idArray = append(idArray, sm.ID)
			collectPositiveUint(&mediaIDs, seenMedia, sm.MediaId)
			collectPositiveUint(&seasonIDs, seenSeason, sm.MediaSeasonId)
			collectPositiveUint(&episodeIDs, seenEpisode, sm.MediaEpisodeId)
		}
		if len(idArray) == 0 {
			return nil
		}

		for batch := range slices.Chunk(idArray, 500) {
			if err := tx.Where("id IN ?", batch).Delete(&ScrapeMediaFile{}).Error; err != nil {
				return err
			}
		}

		_, _, _, err := DeleteUnreferencedScrapeMetadataTx(tx, mediaIDs, seasonIDs, episodeIDs)
		return err
	})
	if err != nil {
		return err
	}
	if helpers.AppLogger != nil {
		helpers.AppLogger.Infof("删除刮削记录成功")
	}
	return nil
}

func RenameFailedScrapeRecords(ids []uint) error {
	updateData := make(map[string]any, 0)
	updateData["status"] = ScrapeMediaStatusScanned
	updateData["failure_reason"] = ""
	err := db.Db.Model(&ScrapeMediaFile{}).Where("id IN ?", ids).Updates(updateData).Error
	if err != nil {
		return err
	}
	// 查询所有 scrape_media_file
	var scrapeMediaFiles []*ScrapeMediaFile
	if err := db.Db.Where("id IN ?", ids).Find(&scrapeMediaFiles).Error; err != nil {
		return err
	}
	// 将所选记录对应的 Media 或 MediaEpisode 标记为待整理
	for _, sm := range scrapeMediaFiles {
		if sm.MediaEpisodeId > 0 {
			if err := db.Db.Model(&MediaEpisode{}).Where("id = ?", sm.MediaEpisodeId).Update("status", MediaStatusUnScraped).Error; err != nil {
				return err
			}
			continue
		}
		if sm.MediaId > 0 && sm.MediaType != MediaTypeTvShow {
			if err := db.Db.Model(&Media{}).Where("id = ?", sm.MediaId).Update("status", MediaStatusUnScraped).Error; err != nil {
				return err
			}
		}
	}
	helpers.AppLogger.Infof("将所有失败的记录标记为待整理状态成功")
	return nil
}

func GetUnFinishEpisodeCount(mediaFile *ScrapeMediaFile) int64 {
	var total int64
	db.Db.Model(&ScrapeMediaFile{}).Where("media_id = ? AND batch_no = ? AND status NOT IN ?", mediaFile.MediaId, mediaFile.BatchNo, []ScrapeMediaStatus{ScrapeMediaStatusRenamed, ScrapeMediaStatusRenameFailed, ScrapeMediaStatusScrapeFailed}).Count(&total)
	return total
}

func GetAllEpisodeByTvshow(tmdbId int64, batchNo string) []*ScrapeMediaFile {
	var scrapeMediaFiles []*ScrapeMediaFile
	db.Db.Model(&ScrapeMediaFile{}).Where("tmdb_id = ? AND batch_no = ?", tmdbId, batchNo).Find(&scrapeMediaFiles)
	return scrapeMediaFiles
}

// TruncateAllScrapeRecords 清空所有刮削记录
// 使用 DELETE 命令清空 ScrapeMediaFile、Media、MediaSeason、MediaEpisode 四张表
func TruncateAllScrapeRecords() error {
	// 按顺序删除表数据，注意外键依赖关系
	// 先清空子表（MediaEpisode、MediaSeason），再清空父表（Media），最后清空 ScrapeMediaFile
	tables := []string{
		"media_episodes",
		"media_seasons",
		"media",
		"scrape_media_files",
	}

	for _, tableName := range tables {
		if err := db.Db.Exec(fmt.Sprintf("DELETE FROM %s", tableName)).Error; err != nil {
			return fmt.Errorf("清空表 %s 失败：%w", tableName, err)
		}
		helpers.AppLogger.Infof("清空表 %s 成功", tableName)
	}

	helpers.AppLogger.Info("清空所有刮削记录成功")
	return nil
}
