package logstream

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

func TestManagerResubscribeDuringLastUnsubscribe(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sync.log")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	manager := NewManager()
	t.Cleanup(manager.Close)
	cursor := int64(0)
	for range 8 {
		ctx, cancel := context.WithCancel(t.Context())
		_, closeFirst, err := manager.Subscribe(ctx, path, cursor, 8, "")
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Go(closeFirst)
		second, closeSecond, err := manager.Subscribe(ctx, path, cursor, 8, "")
		if err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		_, err = file.WriteString("next\n")
		file.Close()
		if err != nil {
			t.Fatal(err)
		}
		cursor += 5
		select {
		case msg, ok := <-second:
			if !ok || (msg.Type != "log_append" && msg.Type != "resync_required") {
				t.Fatalf("重订阅既未收到日志也未收到恢复提示: %+v, open=%v", msg, ok)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("重订阅被遗留在已停止的 tailer 上")
		}
		closeSecond()
		cancel()
	}
}

func TestManagerSharesTailerForSamePath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sync.log")
	if err := os.WriteFile(path, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}

	manager := NewManager()
	t.Cleanup(manager.Close)
	ctx := t.Context()

	first, firstClose, err := manager.Subscribe(ctx, path, 0, 8, "")
	if err != nil {
		t.Fatalf("订阅 first 失败：%v", err)
	}
	defer firstClose()
	second, secondClose, err := manager.Subscribe(ctx, path, 0, 8, "")
	if err != nil {
		t.Fatalf("订阅 second 失败：%v", err)
	}
	defer secondClose()

	if manager.TailerCount() != 1 {
		t.Fatalf("tailer count = %d，期望 1", manager.TailerCount())
	}

	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = file.WriteString("2025/11/29 12:33:11.000001 [INFO] shared\n")
	_ = file.Close()

	assertLine := func(name string, ch <-chan Message) {
		t.Helper()
		select {
		case msg := <-ch:
			if msg.Entry.Message != "shared" {
				t.Fatalf("%s message = %s，期望 shared", name, msg.Entry.Message)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s 未收到日志", name)
		}
	}
	assertLine("first", first)
	assertLine("second", second)
}

func TestTailerPreservesLongPartialLineUntilCompleted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sync.log")
	longLine := "头部" + strings.Repeat("中", 360000) + "尾部"
	if err := os.WriteFile(path, []byte(longLine), 0o644); err != nil {
		t.Fatal(err)
	}

	tailer := newTailer(path, 0, nil)
	sub := &subscriber{ch: make(chan Message, 2)}
	tailer.subs[sub] = struct{}{}

	tailer.readAvailable()
	tailer.sendCatchUp(sub, 0)

	select {
	case msg := <-sub.ch:
		t.Fatalf("未完成半行不应投递或要求重同步: type=%s reason=%s", msg.Type, msg.Reason)
	default:
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString("\nnext\n"); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	tailer.readAvailable()
	for _, want := range []string{longLine, "next"} {
		select {
		case msg := <-sub.ch:
			if msg.Type != "log_append" || msg.Entry.Message != want {
				t.Fatalf("完整日志被截断或顺序错误: type=%s length=%d", msg.Type, len(msg.Entry.Message))
			}
		default:
			t.Fatal("补齐换行后未投递完整日志")
		}
	}
	tailer.readAvailable()
	select {
	case msg := <-sub.ch:
		t.Fatalf("重复投递: type=%s", msg.Type)
	default:
	}
}

func TestTailerCatchUpSkipsClosedSubscriber(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sync.log")
	content := "2025/11/29 12:33:09.000001 [INFO] old\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	tailer := newTailer(path, int64(len(content)), nil)
	sub := &subscriber{ch: make(chan Message, 1)}
	close(sub.ch)

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("sendCatchUp 向已关闭订阅通道发送时发生 panic：%v", r)
		}
	}()

	tailer.sendCatchUp(sub, 0)
}

func TestTailerStopsWhenBroadcastDropsLastSlowSubscriber(t *testing.T) {
	stopped := make(chan struct{})
	tailer := newTailer("missing.log", 0, func() {
		close(stopped)
	})
	sub := &subscriber{ch: make(chan Message)}
	tailer.subs[sub] = struct{}{}

	tailer.broadcast(Message{Type: "log_append"})

	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("最后一个慢订阅者被移除后 tailer 未停止")
	}
}

func TestTailerRequestsResyncAfterSameSizeReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sync.log")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tailer := newTailer(path, 0, nil)
	sub := &subscriber{ch: make(chan Message, 4)}
	tailer.subs[sub] = struct{}{}
	tailer.readAvailable()
	<-sub.ch
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tailer.readAvailable()
	select {
	case msg := <-sub.ch:
		if msg.Type != "resync_required" || msg.Reason != "log_file_rotated" {
			t.Fatalf("同大小替换必须重新取快照: %+v", msg)
		}
	default:
		t.Fatal("同大小文件替换未通知恢复")
	}
}

func TestManagerDetectsReplacementBeforeFirstPoll(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sync.log")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, cursor, fileID, err := ReadHistoryPage(path, -1, 10, "")
	if err != nil {
		t.Fatal(err)
	}
	manager := NewManager()
	t.Cleanup(manager.Close)
	ch, unsubscribe, err := manager.Subscribe(t.Context(), path, cursor, 8, fileID)
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	manager.mu.Lock()
	tailer := manager.tailers[path]
	manager.mu.Unlock()
	// 手动首轮读取，轮转检测不依赖 ticker 是否已读取过原文件。
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("new-one\nnew-two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tailer.readAvailable()
	select {
	case msg, open := <-ch:
		if !open || msg.Type != "resync_required" || msg.Reason != "log_file_rotated" {
			t.Fatalf("首次读取必须识别轮转: %+v open=%v", msg, open)
		}
	default:
		t.Fatal("首次读取复用了原文件位置")
	}
}

func TestManagerSubscribeCatchUpDoesNotBlockOtherFilesOrOnStop(t *testing.T) {
	dir := t.TempDir()
	slowPath := filepath.Join(dir, "slow.log")
	fastPath := filepath.Join(dir, "fast.log")
	slowContent := "2025/11/29 12:33:09.000001 [INFO] slow-line\n"
	if err := os.WriteFile(slowPath, []byte(slowContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fastPath, []byte("2025/11/29 12:33:09.000002 [INFO] fast-line\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	origRead := readEntriesFromCursor
	t.Cleanup(func() { readEntriesFromCursor = origRead })

	catchUpEntered := make(chan struct{})
	releaseCatchUp := make(chan struct{})
	var enterOnce sync.Once
	readEntriesFromCursor = func(path string, cursor int64, limit int, expectedFileID string) ([]Entry, int64, int64, error) {
		if path == slowPath {
			enterOnce.Do(func() { close(catchUpEntered) })
			<-releaseCatchUp
		}
		return origRead(path, cursor, limit, expectedFileID)
	}

	manager := NewManager()
	t.Cleanup(manager.Close)
	ctx := t.Context()

	// 先建立一个位于 EOF 的订阅，使共享 tailer 的 cursor > 0。
	_, closeInitial, err := manager.Subscribe(ctx, slowPath, int64(len(slowContent)), 8, "")
	if err != nil {
		t.Fatal(err)
	}
	defer closeInitial()

	// 第二个订阅从 cursor=0 开始触发 catch-up 磁盘读取并阻塞。
	slowSubDone := make(chan error, 1)
	var slowClose func()
	go func() {
		_, unsub, err := manager.Subscribe(ctx, slowPath, 0, 8, "")
		slowClose = unsub
		slowSubDone <- err
	}()

	select {
	case <-catchUpEntered:
	case <-time.After(time.Second):
		close(releaseCatchUp)
		t.Fatal("slow.log 未进入补读阶段")
	}

	// 当 slow.log 阻塞在磁盘补读时，fast.log 的订阅与退订（onStop 删除 tailer）都必须立刻完成。
	fastDone := make(chan error, 1)
	go func() {
		_, closeFast, err := manager.Subscribe(ctx, fastPath, 0, 8, "")
		if err != nil {
			fastDone <- err
			return
		}
		closeFast()
		fastDone <- nil
	}()

	select {
	case err := <-fastDone:
		if err != nil {
			close(releaseCatchUp)
			t.Fatalf("fast.log 订阅/退订失败：%v", err)
		}
	case <-time.After(500 * time.Millisecond):
		close(releaseCatchUp)
		t.Fatal("slow.log 磁盘补读阻塞了其他日志的订阅或 onStop")
	}

	close(releaseCatchUp)
	if err := <-slowSubDone; err != nil {
		t.Fatalf("slow.log 补读订阅失败：%v", err)
	}
	if slowClose != nil {
		slowClose()
	}
}

func TestTailerFSNotifyInstantDeliveryOnAppend(t *testing.T) {
	origSafety := safetyPollInterval
	safetyPollInterval = 10 * time.Second
	t.Cleanup(func() { safetyPollInterval = origSafety })

	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	otherPath := filepath.Join(dir, "other.log")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	manager := NewManager()
	t.Cleanup(manager.Close)
	ch, unsubscribe, err := manager.Subscribe(t.Context(), path, 0, 128, "")
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()

	// 同目录无关文件写入不应产生日志消息。
	if err := os.WriteFile(otherPath, []byte("ignore\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	appendLine := func(line string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(line); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	start := time.Now()
	appendLine("2026/01/02 03:04:05.000001 [INFO] instant-append\n")

	select {
	case msg, ok := <-ch:
		if !ok || msg.Type != "log_append" || msg.Entry.Message != "instant-append" {
			t.Fatalf("收到意外消息: %+v open=%v", msg, ok)
		}
		if elapsed := time.Since(start); elapsed >= 150*time.Millisecond {
			t.Fatalf("fsnotify 唤醒耗时过长: %v，期望 < 150ms", elapsed)
		}
	case <-time.After(150 * time.Millisecond):
		t.Fatal("150ms 内未通过 fsnotify 收到追加日志")
	}

	// 验证超过批量阈值（broadcastBatchLimit）的多行批量广播完整且有序。
	var sb strings.Builder
	const totalLines = 80
	for i := range totalLines {
		fmt.Fprintf(&sb, "2026/01/02 03:04:06.000001 [INFO] batch-%02d\n", i)
	}
	batchStart := time.Now()
	appendLine(sb.String())

	deadline := time.After(150 * time.Millisecond)
	for i := range totalLines {
		select {
		case msg, ok := <-ch:
			want := fmt.Sprintf("batch-%02d", i)
			if !ok || msg.Type != "log_append" || msg.Entry.Message != want {
				t.Fatalf("第 %d 行消息 = %+v (open=%v)，期望 %q", i, msg, ok, want)
			}
		case <-deadline:
			t.Fatalf("150ms 内未收齐批量日志，已收 %d/%d（耗时 %v）", i, totalLines, time.Since(batchStart))
		}
	}
}

func TestTailerFSNotifyDetectsRotationAndMissing(t *testing.T) {
	origSafety := safetyPollInterval
	origGrace := rotateGraceDuration
	safetyPollInterval = 10 * time.Second
	rotateGraceDuration = 40 * time.Millisecond
	t.Cleanup(func() {
		safetyPollInterval = origSafety
		rotateGraceDuration = origGrace
	})

	t.Run("轮转重建在150ms内识别为log_file_rotated", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "rotate.log")
		initial := "2026/01/02 03:04:05.000001 [INFO] before-rotate\n"
		if err := os.WriteFile(path, []byte(initial), 0o644); err != nil {
			t.Fatal(err)
		}

		manager := NewManager()
		t.Cleanup(manager.Close)
		ch, unsubscribe, err := manager.Subscribe(t.Context(), path, int64(len(initial)), 8, "")
		if err != nil {
			t.Fatal(err)
		}
		defer unsubscribe()

		manager.mu.Lock()
		tailer := manager.tailers[filepath.Clean(path)]
		manager.mu.Unlock()

		start := time.Now()
		if err := os.Rename(path, path+".1"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("2026/01/02 03:04:06.000001 [INFO] after-rotate\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		select {
		case msg, ok := <-ch:
			if !ok || msg.Type != "resync_required" || msg.Reason != "log_file_rotated" {
				t.Fatalf("轮转后消息 = %+v (open=%v)，期望 resync_required/log_file_rotated", msg, ok)
			}
			if elapsed := time.Since(start); elapsed >= 150*time.Millisecond {
				t.Fatalf("轮转通知耗时过长: %v，期望 < 150ms", elapsed)
			}
		case <-time.After(150 * time.Millisecond):
			t.Fatal("150ms 内未收到文件轮转恢复通知")
		}

		select {
		case <-tailer.exited:
		case <-time.After(200 * time.Millisecond):
			t.Fatal("轮转停止后 tailer 协程未退出")
		}
	})

	t.Run("文件删除未重建在150ms内通知log_file_missing", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "remove.log")
		if err := os.WriteFile(path, []byte("line\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		manager := NewManager()
		t.Cleanup(manager.Close)
		ch, unsubscribe, err := manager.Subscribe(t.Context(), path, 5, 8, "")
		if err != nil {
			t.Fatal(err)
		}
		defer unsubscribe()

		start := time.Now()
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}

		select {
		case msg, ok := <-ch:
			if !ok || msg.Type != "resync_required" || msg.Reason != "log_file_missing" {
				t.Fatalf("删除后消息 = %+v (open=%v)，期望 resync_required/log_file_missing", msg, ok)
			}
			if elapsed := time.Since(start); elapsed >= 150*time.Millisecond {
				t.Fatalf("删除通知耗时过长: %v，期望 < 150ms", elapsed)
			}
		case <-time.After(150 * time.Millisecond):
			t.Fatal("150ms 内未收到文件缺失恢复通知")
		}
	})
}

func TestTailerFSNotifyDetectsTruncation(t *testing.T) {
	origSafety := safetyPollInterval
	safetyPollInterval = 10 * time.Second
	t.Cleanup(func() { safetyPollInterval = origSafety })

	dir := t.TempDir()
	path := filepath.Join(dir, "truncate.log")
	initial := "2026/01/02 03:04:05.000001 [INFO] first-line\n2026/01/02 03:04:06.000001 [INFO] second-line\n"
	if err := os.WriteFile(path, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	manager := NewManager()
	t.Cleanup(manager.Close)
	ch, unsubscribe, err := manager.Subscribe(t.Context(), path, int64(len(initial)), 8, "")
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()

	manager.mu.Lock()
	tailer := manager.tailers[filepath.Clean(path)]
	manager.mu.Unlock()

	start := time.Now()
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}

	select {
	case msg, ok := <-ch:
		if !ok || msg.Type != "resync_required" || msg.Reason != "log_file_truncated" {
			t.Fatalf("截断后消息 = %+v (open=%v)，期望 resync_required/log_file_truncated", msg, ok)
		}
		if elapsed := time.Since(start); elapsed >= 150*time.Millisecond {
			t.Fatalf("截断通知耗时过长: %v，期望 < 150ms", elapsed)
		}
	case <-time.After(150 * time.Millisecond):
		t.Fatal("150ms 内未收到文件截断恢复通知")
	}

	select {
	case <-tailer.exited:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("截断停止后 tailer 协程未退出")
	}
}

func TestTailerFallsBackToPollingWhenFSNotifyFails(t *testing.T) {
	origNewWatcher := newFSWatcher
	origFallback := fallbackPollInterval
	newFSWatcher = func() (*fsnotify.Watcher, error) {
		return nil, errors.New("inotify instance limit reached")
	}
	fallbackPollInterval = 20 * time.Millisecond
	t.Cleanup(func() {
		newFSWatcher = origNewWatcher
		fallbackPollInterval = origFallback
	})

	dir := t.TempDir()
	path := filepath.Join(dir, "fallback.log")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	manager := NewManager()
	t.Cleanup(manager.Close)
	ch, unsubscribe, err := manager.Subscribe(t.Context(), path, 0, 8, "")
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString("2026/01/02 03:04:05.000001 [INFO] polled-line\n")
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}

	select {
	case msg, ok := <-ch:
		if !ok || msg.Type != "log_append" || msg.Entry.Message != "polled-line" {
			t.Fatalf("轮询降级收到意外消息: %+v open=%v", msg, ok)
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("fsnotify 失败后轮询降级未投递日志")
	}
}

func TestManagerCancelAndCloseReleasesWatchersAndGoroutines(t *testing.T) {
	t.Run("取消上下文后立即停止tailer并释放监听句柄", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "cancel.log")
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}

		manager := NewManager()
		t.Cleanup(manager.Close)
		ctx, cancel := context.WithCancel(t.Context())
		ch, _, err := manager.Subscribe(ctx, path, 0, 8, "")
		if err != nil {
			t.Fatal(err)
		}

		manager.mu.Lock()
		tailer := manager.tailers[filepath.Clean(path)]
		manager.mu.Unlock()
		if tailer == nil {
			t.Fatal("期望创建活跃 tailer")
		}

		cancel()

		select {
		case <-tailer.exited:
		case <-time.After(200 * time.Millisecond):
			t.Fatal("上下文取消后 tailer 协程未退出")
		}
		if tailer.watcher.Load() != nil {
			t.Fatal("tailer 退出后 fsnotify 监听句柄未释放")
		}
		if manager.TailerCount() != 0 {
			t.Fatalf("tailer count = %d，期望 0", manager.TailerCount())
		}
		if _, open := <-ch; open {
			t.Fatal("取消后订阅通道应当关闭")
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatalf("监听目录释放后删除失败（疑似句柄泄漏）：%v", err)
		}
	})

	t.Run("Close关闭全部多文件tailer并回收协程", func(t *testing.T) {
		dir := t.TempDir()
		manager := NewManager()
		t.Cleanup(manager.Close)
		tailers := make([]*Tailer, 0, 4)
		channels := make([]<-chan Message, 0, 4)
		for i := range 4 {
			p := filepath.Join(dir, fmt.Sprintf("svc-%d.log", i))
			if err := os.WriteFile(p, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			ch, _, err := manager.Subscribe(t.Context(), p, 0, 8, "")
			if err != nil {
				t.Fatal(err)
			}
			channels = append(channels, ch)
			manager.mu.Lock()
			tailers = append(tailers, manager.tailers[filepath.Clean(p)])
			manager.mu.Unlock()
		}
		if manager.TailerCount() != 4 {
			t.Fatalf("tailer count = %d，期望 4", manager.TailerCount())
		}

		manager.Close()

		if manager.TailerCount() != 0 {
			t.Fatalf("Close 后 tailer count = %d，期望 0", manager.TailerCount())
		}
		for i, tailer := range tailers {
			select {
			case <-tailer.exited:
			default:
				t.Fatalf("Close 返回时第 %d 个 tailer 尚未退出", i)
			}
			if tailer.watcher.Load() != nil {
				t.Fatalf("第 %d 个 tailer 的 fsnotify 句柄未释放", i)
			}
			if _, open := <-channels[i]; open {
				t.Fatalf("第 %d 个订阅通道未关闭", i)
			}
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatalf("Close 后删除目录失败（疑似句柄泄漏）：%v", err)
		}
	})
}

func TestManagerSubscribeRetryRechecksOpenFileAfterRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rotate-retry.log")
	content := "2026/12/08 00:00:01.000001 [INFO] line-1\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	f, _, initialFileID, err := OpenFile(path, "")
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	manager := NewManager()
	t.Cleanup(manager.Close)

	// 先建立位于 EOF 的首个订阅，使共享 tailer 处于活跃状态且 cursor > 0。
	_, closeFirst, err := manager.Subscribe(t.Context(), path, int64(len(content)), 8, initialFileID)
	if err != nil {
		t.Fatalf("首个订阅失败：%v", err)
	}

	origRead := readEntriesFromCursor
	t.Cleanup(func() { readEntriesFromCursor = origRead })

	var once sync.Once
	readEntriesFromCursor = func(p string, cursor int64, limit int, expectedFileID string) ([]Entry, int64, int64, error) {
		entries, nextCursor, end, readErr := origRead(p, cursor, limit, expectedFileID)
		once.Do(func() {
			// 在补读期间轮转文件并关闭旧 tailer，使 sendCatchUpWithStatus 在下一轮返回 stopped=true 触发重试。
			if err := os.Rename(path, path+".old"); err != nil {
				t.Errorf("轮转重命名失败：%v", err)
			}
			if err := os.WriteFile(path, []byte("2026/12/08 00:00:02.000001 [INFO] rotated\n"), 0o644); err != nil {
				t.Errorf("轮转重建文件失败：%v", err)
			}
			closeFirst()
		})
		return entries, nextCursor, end, readErr
	}

	_, unsub, err := manager.Subscribe(t.Context(), path, 0, 8, initialFileID)
	if unsub != nil {
		defer unsub()
	}
	if !errors.Is(err, ErrCursorInvalid) {
		t.Fatalf("重试订阅在文件轮转后 err = %v，期望 ErrCursorInvalid", err)
	}
	if got := manager.TailerCount(); got != 0 {
		t.Fatalf("轮转拒绝后不应创建或残留新 tailer，TailerCount = %d", got)
	}
}
