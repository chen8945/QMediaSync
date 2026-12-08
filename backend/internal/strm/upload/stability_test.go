package directoryupload

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/models"
)

type fakeClock struct {
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	return c.now
}

func (c *fakeClock) Add(d time.Duration) {
	c.now = c.now.Add(d)
}

func TestStabilityQueueWaitsForStableFile(t *testing.T) {
	clock := &fakeClock{now: time.Unix(100, 0)}
	dir := t.TempDir()
	path := filepath.Join(dir, "movie.mkv")
	writeFileWithMtime(t, path, []byte("one"), clock.Now())

	queue := NewStabilityQueue(StabilityQueueOptions{Now: clock.Now})
	rule := &models.DirectoryUploadRule{
		ID: 1,
	}
	queue.Track(rule.ID, path)

	ready, err := queue.Check(rule)
	if err != nil {
		t.Fatalf("首次稳定性检查失败: %v", err)
	}
	if len(ready) != 0 {
		t.Fatalf("首次检查不应入队，got=%v", ready)
	}

	clock.Add(time.Second)
	writeFileWithMtime(t, path, []byte("changed"), clock.Now())
	ready, err = queue.Check(rule)
	if err != nil {
		t.Fatalf("变化后稳定性检查失败: %v", err)
	}
	if len(ready) != 0 {
		t.Fatalf("文件大小变化后不应入队，got=%v", ready)
	}

	clock.Add(15 * time.Second)
	ready, err = queue.Check(rule)
	if err != nil {
		t.Fatalf("稳定窗口首次检查失败: %v", err)
	}
	if len(ready) != 0 {
		t.Fatalf("稳定计数未满足时不应入队，got=%v", ready)
	}

	ready, err = queue.Check(rule)
	if err != nil {
		t.Fatalf("稳定窗口第二次检查失败: %v", err)
	}
	if len(ready) != 0 {
		t.Fatalf("稳定计数未满足时不应入队，got=%v", ready)
	}

	ready, err = queue.Check(rule)
	if err != nil {
		t.Fatalf("稳定窗口第三次检查失败: %v", err)
	}
	if len(ready) != 1 || ready[0].Path != path {
		t.Fatalf("ready=%v，期望稳定文件 %s", ready, path)
	}
}

func TestStabilityQueueResetsWhenSignatureChanges(t *testing.T) {
	clock := &fakeClock{now: time.Unix(200, 0)}
	dir := t.TempDir()
	path := filepath.Join(dir, "episode.mkv")
	writeFileWithMtime(t, path, []byte("one"), clock.Now())

	queue := NewStabilityQueue(StabilityQueueOptions{Now: clock.Now})
	rule := &models.DirectoryUploadRule{
		ID: 2,
	}
	queue.Track(rule.ID, path)

	if ready, err := queue.Check(rule); err != nil || len(ready) != 0 {
		t.Fatalf("首次检查 ready=%v err=%v，期望未稳定", ready, err)
	}
	clock.Add(time.Second)
	writeFileWithMtime(t, path, []byte("one"), clock.Now())
	if ready, err := queue.Check(rule); err != nil || len(ready) != 0 {
		t.Fatalf("mtime 变化后 ready=%v err=%v，期望重置稳定计数", ready, err)
	}
	clock.Add(15 * time.Second)
	if ready, err := queue.Check(rule); err != nil || len(ready) != 0 {
		t.Fatalf("签名连续不变后 ready=%v err=%v，期望稳定计数未满足", ready, err)
	}
	if ready, err := queue.Check(rule); err != nil || len(ready) != 0 {
		t.Fatalf("签名连续不变后 ready=%v err=%v，期望稳定计数未满足", ready, err)
	}
	if ready, err := queue.Check(rule); err != nil || len(ready) != 1 {
		t.Fatalf("签名连续不变后 ready=%v err=%v，期望入队", ready, err)
	}
}

func TestStabilityQueueUsesBuiltInWindowAndCount(t *testing.T) {
	clock := &fakeClock{now: time.Unix(300, 0)}
	dir := t.TempDir()
	path := filepath.Join(dir, "movie.mkv")
	writeFileWithMtime(t, path, []byte("one"), clock.Now())

	queue := NewStabilityQueue(StabilityQueueOptions{Now: clock.Now})
	rule := &models.DirectoryUploadRule{
		ID:                     3,
		StabilitySeconds:       3600,
		StabilityRequiredCount: 99,
	}
	queue.Track(rule.ID, path)

	if ready, err := queue.Check(rule); err != nil || len(ready) != 0 {
		t.Fatalf("首次检查 ready=%v err=%v，期望未稳定", ready, err)
	}

	clock.Add(15 * time.Second)
	for i := 1; i < 3; i++ {
		ready, err := queue.Check(rule)
		if err != nil {
			t.Fatalf("第 %d 次内置稳定检查失败: %v", i, err)
		}
		if len(ready) != 0 {
			t.Fatalf("第 %d 次内置稳定检查 ready=%v，期望计数未满足", i, ready)
		}
	}

	ready, err := queue.Check(rule)
	if err != nil {
		t.Fatalf("内置稳定窗口检查失败: %v", err)
	}
	if len(ready) != 1 || ready[0].Path != path {
		t.Fatalf("ready=%v，期望按内置 15s/3 次稳定规则入队 %s", ready, path)
	}
}

func TestStabilityQueueDropsSymlinkWhenTargetEscapesMonitor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 下 symlink 权限和路径分隔符语义不同")
	}
	clock := &fakeClock{now: time.Unix(400, 0)}
	monitorPath := t.TempDir()
	insideTarget := filepath.Join(monitorPath, "inside.mkv")
	outsideTarget := filepath.Join(t.TempDir(), "outside.mkv")
	linkPath := filepath.Join(monitorPath, "linked.mkv")
	writeFileWithMtime(t, insideTarget, []byte("inside"), clock.Now())
	writeFileWithMtime(t, outsideTarget, []byte("outside"), clock.Now())
	if err := os.Symlink(insideTarget, linkPath); err != nil {
		t.Skipf("当前平台不支持创建 symlink: %v", err)
	}

	queue := NewStabilityQueue(StabilityQueueOptions{Now: clock.Now})
	rule := &models.DirectoryUploadRule{
		ID:          4,
		MonitorPath: monitorPath,
	}
	queue.Track(rule.ID, linkPath)

	if ready, err := queue.Check(rule); err != nil || len(ready) != 0 {
		t.Fatalf("首次检查 ready=%v err=%v，期望未稳定", ready, err)
	}
	if err := os.Remove(linkPath); err != nil {
		t.Fatalf("删除内部 symlink 失败: %v", err)
	}
	if err := os.Symlink(outsideTarget, linkPath); err != nil {
		t.Fatalf("创建越界 symlink 失败: %v", err)
	}
	clock.Add(15 * time.Second)

	ready, err := queue.Check(rule)
	if err != nil {
		t.Fatalf("越界 symlink 稳定性检查不应中断队列: %v", err)
	}
	if len(ready) != 0 {
		t.Fatalf("ready=%v，期望越界 symlink 不进入稳定文件", ready)
	}
	if pending := queue.PendingPaths(rule.ID); len(pending) != 0 {
		t.Fatalf("pending paths=%v，期望越界 symlink 被移出稳定性队列", pending)
	}
}

func writeFileWithMtime(t *testing.T, path string, data []byte, mtime time.Time) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("写入测试文件失败: %v", err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatalf("设置测试文件 mtime 失败: %v", err)
	}
}

func TestStabilitySchedulerUnregisterAndStopDoNotDeadlockOnPendingJobs(t *testing.T) {
	for _, stopMode := range []string{"unregister_last_rule", "stop_scheduler"} {
		t.Run(stopMode, func(t *testing.T) {
			workerEntered := make(chan struct{})
			releaseWorker := make(chan struct{})
			var blockOnce atomic.Bool

			scheduler := NewStabilityScheduler(StabilitySchedulerOptions{
				WorkerCount: 1,
				Process: func(ctx context.Context, rule *models.DirectoryUploadRule) {
					if rule != nil && rule.ID == 2 && blockOnce.CompareAndSwap(false, true) {
						close(workerEntered)
						select {
						case <-releaseWorker:
						case <-ctx.Done():
						}
					}
				},
			})
			t.Cleanup(func() {
				select {
				case <-releaseWorker:
				default:
					close(releaseWorker)
				}
				scheduler.Stop()
			})

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			// 规则 2 先触发并占满唯一工作协程。
			scheduler.Register(ctx, &models.DirectoryUploadRule{BaseModel: models.BaseModel{ID: 2}}, 2*time.Millisecond)
			select {
			case <-workerEntered:
			case <-time.After(3 * time.Second):
				t.Fatal("等待规则 2 占用唯一 worker 超时")
			}

			// 规则 1 随后到期，进入 s.pending 排队等待空闲 worker。
			scheduler.Register(ctx, &models.DirectoryUploadRule{BaseModel: models.BaseModel{ID: 1}}, 2*time.Millisecond)
			var rule1DoneCh chan struct{}
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				scheduler.mu.Lock()
				if len(scheduler.pending) > 0 {
					for _, job := range scheduler.pending {
						if job.entry != nil && job.entry.ruleID == 1 {
							rule1DoneCh = job.doneCh
							break
						}
					}
				}
				scheduler.mu.Unlock()
				if rule1DoneCh != nil {
					break
				}
				time.Sleep(2 * time.Millisecond)
			}
			if rule1DoneCh == nil {
				t.Fatal("规则 1 未进入 pending 队列")
			}

			// 并发竞态：Goroutine A 调用 Unregister(1)，Goroutine B 调用 Unregister(2) 或 Stop()。
			doneA := make(chan struct{})
			doneB := make(chan struct{})
			var startBarrier sync.WaitGroup
			startBarrier.Add(2)
			go func() {
				startBarrier.Done()
				startBarrier.Wait()
				scheduler.Unregister(1)
				close(doneA)
			}()
			go func() {
				startBarrier.Done()
				startBarrier.Wait()
				if stopMode == "unregister_last_rule" {
					scheduler.Unregister(2)
				} else {
					scheduler.Stop()
				}
				close(doneB)
			}()

			// 给两个 goroutine 进入临界区的时间，随后释放阻塞在规则 2 的 worker。
			time.Sleep(15 * time.Millisecond)
			close(releaseWorker)

			for name, ch := range map[string]chan struct{}{
				"Goroutine A Unregister(1)": doneA,
				"Goroutine B " + stopMode:   doneB,
				"rule1 pending doneCh":      rule1DoneCh,
			} {
				select {
				case <-ch:
				case <-time.After(3 * time.Second):
					t.Fatalf("%s 永久阻塞（死锁）", name)
				}
			}
		})
	}

	t.Run("Stop直接关闭全部dropped pending job的doneCh", func(t *testing.T) {
		workerEntered := make(chan struct{})
		releaseWorker := make(chan struct{})
		var blockOnce atomic.Bool

		scheduler := NewStabilityScheduler(StabilitySchedulerOptions{
			WorkerCount: 1,
			Process: func(ctx context.Context, rule *models.DirectoryUploadRule) {
				if rule != nil && rule.ID == 10 && blockOnce.CompareAndSwap(false, true) {
					close(workerEntered)
					<-releaseWorker
				}
			},
		})
		ctx := context.Background()
		scheduler.Register(ctx, &models.DirectoryUploadRule{BaseModel: models.BaseModel{ID: 10}}, 2*time.Millisecond)
		select {
		case <-workerEntered:
		case <-time.After(3 * time.Second):
			close(releaseWorker)
			t.Fatal("等待规则 10 进入 worker 超时")
		}
		scheduler.Register(ctx, &models.DirectoryUploadRule{BaseModel: models.BaseModel{ID: 11}}, 2*time.Millisecond)
		var pendingDone chan struct{}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			scheduler.mu.Lock()
			for _, job := range scheduler.pending {
				if job.entry != nil && job.entry.ruleID == 11 {
					pendingDone = job.doneCh
					break
				}
			}
			scheduler.mu.Unlock()
			if pendingDone != nil {
				break
			}
			time.Sleep(2 * time.Millisecond)
		}
		if pendingDone == nil {
			close(releaseWorker)
			t.Fatal("规则 11 未进入 pending 队列")
		}

		stopDone := make(chan struct{})
		go func() {
			scheduler.Stop()
			close(stopDone)
		}()

		// Stop 在释放 worker 之前就已经关闭 dropped pending job 的 doneCh！
		select {
		case <-pendingDone:
		case <-time.After(2 * time.Second):
			close(releaseWorker)
			t.Fatal("Stop 未关闭被丢弃 pending job 的 doneCh")
		}
		close(releaseWorker)
		select {
		case <-stopDone:
		case <-time.After(2 * time.Second):
			t.Fatal("Stop 在释放 worker 后未返回")
		}
	})
}
