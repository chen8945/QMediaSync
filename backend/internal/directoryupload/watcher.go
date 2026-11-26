package directoryupload

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"qmediasync/internal/helpers"
	"qmediasync/internal/models"

	"github.com/fsnotify/fsnotify"
)

type fsNotifyRuleWatcher struct {
	service *Service
	rule    *models.DirectoryUploadRule

	mutex                sync.Mutex
	watcher              *fsnotify.Watcher
	runtimeErrorRecorder *RuleRuntime
	once                 sync.Once
}

// NewFSNotifyRuleWatcher 创建基于 fsnotify 的目录监控 watcher。
func NewFSNotifyRuleWatcher(service *Service, rule *models.DirectoryUploadRule) (RuleWatcher, error) {
	if service == nil {
		return nil, errors.New("目录上传服务为空")
	}
	if rule == nil {
		return nil, errors.New("目录监控规则为空")
	}
	return &fsNotifyRuleWatcher{service: service, rule: rule}, nil
}

func (watcher *fsNotifyRuleWatcher) Start(ctx context.Context) error {
	if watcher == nil {
		return errors.New("watcher 为空")
	}
	fsWatcher, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	watcher.mutex.Lock()
	watcher.watcher = fsWatcher
	watcher.mutex.Unlock()
	if err := watcher.addRecursive(ctx, watcher.rule.MonitorPath); err != nil {
		watcher.clearWatcher(fsWatcher)
		_ = fsWatcher.Close()
		return err
	}
	if err := terminalContextError(ctx, nil); err != nil {
		watcher.clearWatcher(fsWatcher)
		_ = fsWatcher.Close()
		return err
	}
	go watcher.run(ctx)
	return nil
}

func (watcher *fsNotifyRuleWatcher) Close() error {
	if watcher == nil {
		return nil
	}
	var err error
	watcher.once.Do(func() {
		watcher.mutex.Lock()
		fsWatcher := watcher.watcher
		watcher.watcher = nil
		watcher.mutex.Unlock()
		if fsWatcher != nil {
			err = fsWatcher.Close()
		}
	})
	return err
}

func (watcher *fsNotifyRuleWatcher) clearWatcher(fsWatcher *fsnotify.Watcher) {
	if watcher == nil {
		return
	}
	watcher.mutex.Lock()
	defer watcher.mutex.Unlock()
	if watcher.watcher == fsWatcher {
		watcher.watcher = nil
	}
}

func (watcher *fsNotifyRuleWatcher) run(ctx context.Context) {
	for {
		watcher.mutex.Lock()
		fsWatcher := watcher.watcher
		watcher.mutex.Unlock()
		if fsWatcher == nil {
			return
		}
		select {
		case <-ctx.Done():
			_ = watcher.Close()
			return
		case event, ok := <-fsWatcher.Events:
			if !ok {
				return
			}
			watcher.handleEvent(ctx, event)
		case err, ok := <-fsWatcher.Errors:
			if !ok {
				return
			}
			watcher.recordError(err)
			helpers.AppLogger.Warnf("[目录上传] watcher 错误：%v", err)
		}
	}
}

func (watcher *fsNotifyRuleWatcher) handleEvent(ctx context.Context, event fsnotify.Event) {
	if event.Name == "" {
		return
	}
	if event.Op&(fsnotify.Remove|fsnotify.Rename) != 0 && watcher.rule != nil &&
		filepath.Clean(event.Name) == filepath.Clean(watcher.rule.MonitorPath) {
		err := errors.New("监控目录已删除或移动，恢复目录后请重新保存设置")
		watcher.recordError(err)
		helpers.AppLogger.Warnf("[目录上传] 规则 %d：%v，目录：%s", watcher.rule.ID, err, watcher.rule.MonitorPath)
		return
	}
	if event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Rename) == 0 {
		return
	}
	if event.Op&fsnotify.Create == fsnotify.Create {
		if info, err := os.Stat(event.Name); err == nil && info.IsDir() {
			if watcher.rule == nil || !watcher.rule.Recursive {
				return
			}
			ignorePatterns := parseIgnorePatterns(watcher.rule.IgnorePatternsStr)
			shouldWatch, err := watcher.shouldWatchDirectory(event.Name, ignorePatterns)
			if err != nil {
				watcher.recordError(err)
				helpers.AppLogger.Warnf("[目录上传] 新目录路径越界：%v", err)
				return
			}
			if !shouldWatch {
				return
			}
			if err := watcher.addRecursive(ctx, event.Name); err != nil {
				if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
					watcher.recordError(err)
					helpers.AppLogger.Warnf("[目录上传] 新目录加入 watcher 失败：%v", err)
				}
			}
			if runtime := watcher.runtimeRecorder(); runtime != nil {
				watcher.service.enqueueRuntimeScan(ctx, runtime, watcher.rule, event.Name)
			} else {
				watcher.service.EnqueueScan(ctx, watcher.rule, event.Name)
			}
			return
		}
	}
	if _, err := watcher.service.trackCandidatePath(ctx, watcher.rule, event.Name); err != nil && !errors.Is(err, context.Canceled) {
		watcher.recordError(err)
		helpers.AppLogger.Warnf("[目录上传] watcher 处理文件事件失败：%v", err)
	}
}

func (watcher *fsNotifyRuleWatcher) recordError(err error) {
	if watcher == nil {
		return
	}
	if runtime := watcher.runtimeRecorder(); runtime != nil {
		runtime.recordError(err)
		return
	}
	if watcher.service == nil || watcher.rule == nil {
		return
	}
	watcher.service.recordRuleRuntimeError(watcher.rule.ID, err)
}

func (watcher *fsNotifyRuleWatcher) runtimeRecorder() *RuleRuntime {
	if watcher == nil {
		return nil
	}
	watcher.mutex.Lock()
	defer watcher.mutex.Unlock()
	return watcher.runtimeErrorRecorder
}

func (watcher *fsNotifyRuleWatcher) setRuntimeErrorRecorder(runtime *RuleRuntime) {
	if watcher == nil {
		return
	}
	watcher.mutex.Lock()
	defer watcher.mutex.Unlock()
	watcher.runtimeErrorRecorder = runtime
}

func (watcher *fsNotifyRuleWatcher) addRecursive(ctx context.Context, root string) error {
	if err := terminalContextError(ctx, nil); err != nil {
		return err
	}
	root = filepath.Clean(root)
	ignorePatterns := parseIgnorePatterns(watcher.rule.IgnorePatternsStr)
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err := terminalContextError(ctx, nil); err != nil {
			return err
		}
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			return nil
		}
		shouldWatch, err := watcher.shouldWatchDirectory(path, ignorePatterns)
		if err != nil {
			return err
		}
		if !shouldWatch {
			return filepath.SkipDir
		}
		watcher.mutex.Lock()
		fsWatcher := watcher.watcher
		watcher.mutex.Unlock()
		if fsWatcher == nil {
			return errors.New("watcher 已关闭")
		}
		if err := terminalContextError(ctx, nil); err != nil {
			return err
		}
		return fsWatcher.Add(path)
	})
}

func (watcher *fsNotifyRuleWatcher) shouldWatchDirectory(path string, ignorePatterns []string) (bool, error) {
	if watcher == nil || watcher.rule == nil {
		return false, errors.New("目录监控规则为空")
	}
	rel, err := relativePathInMonitor(watcher.rule.MonitorPath, path)
	if err != nil {
		return false, err
	}
	if rel == "." {
		return true, nil
	}
	if shouldIgnorePath(rel, filepath.Base(path), true, ignorePatterns) {
		return false, nil
	}
	if !watcher.rule.Recursive {
		return false, nil
	}
	return true, nil
}
