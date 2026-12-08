package syncstrm

import (
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"

	"qmediasync/internal/helpers"
)

type StrmData struct {
	UserId   string `json:"userid"`    // 用户 ID
	PickCode string `json:"pick_code"` // 文件 ID
	Sign     string `json:"sign"`      // 文件签名
	Path     string `json:"path"`      // 115 的路径
	BaseUrl  string `json:"base_url"`  // 115 的 base URL
	UrlPath  string `json:"url_path"`  // 115 的 URL path
	RawQuery string `json:"raw_query"` // STRM URL 的原始 query
}

// 生成 STRM 文件
// st 只能是来源路径，所以需要生成 STRM 文件的路径
func (s *SyncStrm) ProcessStrmFile(sf *SyncFileCache) error {
	changed, err := func() (bool, error) {
		unlock := lockStrmTarget(sf.GetLocalFilePath(s.TargetPath, s.SourcePath))
		defer unlock()
		if s.CompareStrm(sf) == 1 {
			return false, nil
		}
		err := s.writeStrmFile(sf)
		return err == nil, err
	}()
	if err != nil || !changed {
		return err
	}
	s.recordEmbyRefreshTarget(sf.GetSyncFile(s, s.Account.BaseUrl))
	atomic.AddInt64(&s.NewStrm, 1)
	s.PublishProgress(false)
	return nil
}

func (s *SyncStrm) writeStrmFile(sf *SyncFileCache) error {
	strmFullPath := sf.GetLocalFilePath(s.TargetPath, s.SourcePath)
	var strmContent string
	if s.SyncDriver != nil {
		strmContent = s.SyncDriver.MakeStrmContent(sf)
	} else {
		strmContent = s.contentBuilder(sf.SourceType).BuildString(sf)
	}
	if strmContent == "" {
		if s.Sync != nil && s.Sync.Logger != nil {
			s.Sync.Logger.Errorf("生成 STRM 文件内容失败，可能是 STRM 直连地址格式不正确：%s", filepath.Join(sf.Path, sf.FileName))
		}
		return fmt.Errorf("生成 STRM 文件内容失败")
	}

	// 通过唯一共享原子写入器写盘并保持 0777 媒体/STRM 权限。
	if err := NewStrmWriter().WriteAtomic(strmFullPath, strmContent, sf.MTime); err != nil {
		if s.Sync != nil && s.Sync.Logger != nil {
			s.Sync.Logger.Errorf("写入 STRM 文件失败：%v", err)
		}
		return err
	}
	if s.Sync != nil && s.Sync.Logger != nil {
		s.Sync.Logger.Infof("[生成 STRM] %s => %s", strmFullPath, strmContent)
	}
	return nil
}

// 1-无需操作，0-更新
func (s *SyncStrm) CompareStrm(st *SyncFileCache) int {
	localFilePath := st.GetLocalFilePath(s.TargetPath, s.SourcePath)
	unchanged, reason := s.contentBuilder(st.SourceType).CompareExisting(localFilePath, st)
	if unchanged {
		return 1
	}
	if reason != "" && reason != "目标 STRM 文件不存在" && s.Sync != nil && s.Sync.Logger != nil {
		s.Sync.Logger.Warnf("文件 %s 需要重新生成 STRM：%s", filepath.Join(st.Path, st.FileName), reason)
	}
	return 0
}

// 解析 STRM 文件内 URL 的参数并返回
func (s *SyncStrm) LoadDataFromStrm(strmPath string) *StrmData {
	if !helpers.PathExists(strmPath) {
		return nil
	}
	data, err := os.ReadFile(strmPath)
	if err != nil {
		if s.Sync != nil && s.Sync.Logger != nil {
			s.Sync.Logger.Errorf("读取 STRM 文件失败：%v", err)
		}
		return nil
	}
	strmData, err := ParseStrmContent(string(data))
	if err != nil {
		if s.Sync != nil && s.Sync.Logger != nil {
			s.Sync.Logger.Errorf("解析 STRM 文件失败：%v", err)
		}
		return nil
	}
	return strmData
}
