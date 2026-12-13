//go:build integration

package models

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"qmediasync/internal/db"
	"qmediasync/internal/helpers"
)

func setupStrmGenerationTaskConcurrencyPostgres(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("QMS_TEST_POSTGRES_DSN"))
	if dsn == "" {
		dsn = strings.TrimSpace(os.Getenv("QMS_TEST_PG_DSN"))
	}
	if dsn == "" {
		t.Skip("requires QMS_TEST_POSTGRES_DSN or QMS_TEST_PG_DSN for PostgreSQL integration test")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.User == nil || parsed.Host == "" {
		t.Fatal("PostgreSQL test DSN must be a valid URL containing user and host")
	}

	admin, err := gorm.Open(postgres.New(postgres.Config{DriverName: "pgx", DSN: dsn}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("连接 PostgreSQL 测试管理库失败: %v", err)
	}
	adminSQL, err := admin.DB()
	if err != nil {
		t.Fatalf("读取 PostgreSQL 管理连接池失败: %v", err)
	}
	t.Cleanup(func() { _ = adminSQL.Close() })

	schema := fmt.Sprintf("qms_strm_cancel_%d_%d", os.Getpid(), time.Now().UnixNano())
	if err := admin.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatalf("创建隔离 PostgreSQL schema 失败: %v", err)
	}
	t.Cleanup(func() {
		if err := admin.Exec("DROP SCHEMA " + schema + " CASCADE").Error; err != nil {
			t.Errorf("清理隔离 PostgreSQL schema %s 失败: %v", schema, err)
		}
	})

	query := parsed.Query()
	query.Set("search_path", schema)
	query.Set("application_name", schema)
	query.Set("statement_timeout", "30000")
	parsed.RawQuery = query.Encode()

	conn, err := gorm.Open(postgres.New(postgres.Config{DriverName: "pgx", DSN: parsed.String()}), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("打开隔离 PostgreSQL 连接失败: %v", err)
	}
	sqlDB, err := conn.DB()
	if err != nil {
		t.Fatalf("读取隔离 PostgreSQL 连接池失败: %v", err)
	}
	// 放开连接池以让多路父/子事务真正在 PostgreSQL 并发争抢行锁，充分验证锁序防死锁。
	sqlDB.SetMaxOpenConns(24)
	sqlDB.SetMaxIdleConns(24)

	prevDB, prevLogger := db.Db, helpers.AppLogger
	ctx, cancel := context.WithCancel(t.Context())
	conn = conn.WithContext(ctx)
	db.Db = conn
	helpers.AppLogger = &helpers.QLogger{Logger: log.New(io.Discard, "", 0)}
	t.Cleanup(func() {
		cancel()
		if err := sqlDB.Close(); err != nil {
			t.Errorf("关闭隔离 PostgreSQL 连接池失败: %v", err)
		}
		db.Db, helpers.AppLogger = prevDB, prevLogger
	})

	if err := conn.AutoMigrate(&StrmGenerationTask{}, &SyncPath{}); err != nil {
		t.Fatalf("迁移 PostgreSQL 测试表失败: %v", err)
	}
	return conn
}

func isPostgresDeadlockError(err error) bool {
	if err == nil {
		return false
	}
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr != nil && pgErr.SQLState() == "40P01"
}

func TestStrmGenerationParentChildCancelDeadlockFreePostgres(t *testing.T) {
	conn := setupStrmGenerationTaskConcurrencyPostgres(t)
	ctx := t.Context()

	t.Run("parent_cancel_vs_child_transitions_consistent_and_zero_deadlock", func(t *testing.T) {
		const (
			rounds     = 20
			childCount = 16
		)
		var deadlocks atomic.Int64

		for round := range rounds {
			taskType := StrmGenerationTaskTypeBatchFiles
			if round%2 == 1 {
				taskType = StrmGenerationTaskTypeDirectoryScan
			}
			parent := &StrmGenerationTask{
				Source:      StrmGenerationSourceWebhook,
				TaskType:    taskType,
				SyncPathId:  uint(100 + round),
				AccountId:   2,
				TotalItems:  childCount,
				Status:      StrmGenerationStatusWaitingChildren,
				RequestHash: fmt.Sprintf("pg:cancel:parent:%d", round),
			}
			if err := conn.Create(parent).Error; err != nil {
				t.Fatalf("round %d 创建父任务失败: %v", round, err)
			}

			children := make([]StrmGenerationTask, childCount)
			for i := range childCount {
				children[i] = StrmGenerationTask{
					Source:       StrmGenerationSourceWebhook,
					TaskType:     StrmGenerationTaskTypeFile,
					ParentTaskId: parent.ID,
					SyncPathId:   parent.SyncPathId,
					AccountId:    2,
					FileId:       fmt.Sprintf("r%d-f%d", round, i),
					Status:       StrmGenerationStatusRunning,
				}
			}
			if err := conn.CreateInBatches(&children, childCount).Error; err != nil {
				t.Fatalf("round %d 批量创建子任务失败: %v", round, err)
			}

			var (
				wg                  sync.WaitGroup
				start               = make(chan struct{})
				acceptedOK          atomic.Int64
				failedOK            atomic.Int64
				skippedOK           atomic.Int64
				childCancelOK       atomic.Int64
				parentCancelApplied atomic.Bool
				parentCancelIDs     []uint
				errMu               sync.Mutex
				unexpectedErrs      []error
			)
			recordUnexpected := func(op string, err error) {
				if isPostgresDeadlockError(err) {
					deadlocks.Add(1)
				}
				errMu.Lock()
				unexpectedErrs = append(unexpectedErrs, fmt.Errorf("round %d %s: %w", round, op, err))
				errMu.Unlock()
			}

			wg.Go(func() {
				<-start
				_, ids, already, err := CancelStrmGenerationTask(ctx, parent.ID)
				if err != nil {
					if !errors.Is(err, ErrStrmGenerationTaskNotCancellable) {
						recordUnexpected("CancelParent", err)
					}
					return
				}
				if !already {
					parentCancelIDs = ids
					parentCancelApplied.Store(true)
				}
			})

			for i := range childCount {
				child := children[i]
				switch i % 4 {
				case 0:
					wg.Go(func() {
						<-start
						_, err := MarkStrmGenerationChildFinalizing(child.ID, parent.ID, StrmGenerationParentProgress{
							Accepted: 1,
							Changed:  1,
						})
						if err == nil {
							acceptedOK.Add(1)
							return
						}
						if !errors.Is(err, ErrStrmGenerationTaskCancelled) {
							recordUnexpected(fmt.Sprintf("ChildFinalizing(%d)", child.ID), err)
						}
					})
				case 1:
					wg.Go(func() {
						<-start
						_, err := MarkStrmGenerationChildFailed(child.ID, parent.ID, "pg-fail")
						if err == nil {
							failedOK.Add(1)
							return
						}
						if !errors.Is(err, ErrStrmGenerationTaskCancelled) {
							recordUnexpected(fmt.Sprintf("ChildFailed(%d)", child.ID), err)
						}
					})
				case 2:
					wg.Go(func() {
						<-start
						c := child
						_, err := c.MarkSkipping("pg-skip")
						if err == nil {
							skippedOK.Add(1)
							return
						}
						if !errors.Is(err, ErrStrmGenerationTaskCancelled) {
							recordUnexpected(fmt.Sprintf("ChildMarkSkipping(%d)", child.ID), err)
						}
					})
				case 3:
					wg.Go(func() {
						<-start
						_, _, already, err := CancelStrmGenerationTask(ctx, child.ID)
						if err == nil {
							if !already {
								childCancelOK.Add(1)
							}
							return
						}
						recordUnexpected(fmt.Sprintf("CancelChild(%d)", child.ID), err)
					})
				}
			}

			close(start)
			wg.Wait()

			if deadlocks.Load() > 0 {
				t.Fatalf("round %d 检测到 PostgreSQL 死锁 (40P01) 次数=%d errs=%v", round, deadlocks.Load(), unexpectedErrs)
			}
			if len(unexpectedErrs) > 0 {
				t.Fatalf("round %d 出现非预期错误: %v", round, unexpectedErrs)
			}

			reloadedParent, err := GetStrmGenerationTaskByID(parent.ID)
			if err != nil {
				t.Fatalf("round %d 读取父任务失败: %v", round, err)
			}
			reloadedChildren, err := GetStrmGenerationTasksByParentID(ctx, parent.ID)
			if err != nil {
				t.Fatalf("round %d 读取子任务失败: %v", round, err)
			}
			if len(reloadedChildren) != childCount {
				t.Fatalf("round %d 子任务总数 = %d，期望 %d", round, len(reloadedChildren), childCount)
			}

			var dbFailed, dbFinalizing, dbCancelled, dbStillRunning int
			for _, c := range reloadedChildren {
				switch c.Status {
				case StrmGenerationStatusFailed:
					dbFailed++
				case StrmGenerationStatusFinalizing:
					dbFinalizing++
				case StrmGenerationStatusCancelled:
					dbCancelled++
				case StrmGenerationStatusRunning, StrmGenerationStatusPending, StrmGenerationStatusWaitingChildren:
					dbStillRunning++
				}
			}
			if dbStillRunning != 0 {
				t.Fatalf("round %d 仍有未收敛子任务: running/pending=%d", round, dbStillRunning)
			}

			wantAccepted := int(acceptedOK.Load())
			wantFailed := int(failedOK.Load())
			wantSkipped := int(skippedOK.Load() + childCancelOK.Load())
			if reloadedParent.AcceptedItems != wantAccepted ||
				reloadedParent.FailedItems != wantFailed ||
				reloadedParent.SkippedItems != wantSkipped {
				t.Fatalf("round %d 父任务计数不一致: got=(accepted:%d failed:%d skipped:%d) want=(accepted:%d failed:%d skipped:%d)",
					round,
					reloadedParent.AcceptedItems, reloadedParent.FailedItems, reloadedParent.SkippedItems,
					wantAccepted, wantFailed, wantSkipped)
			}
			if dbFailed != wantFailed {
				t.Fatalf("round %d failed 子任务数 = %d，期望 %d", round, dbFailed, wantFailed)
			}

			if parentCancelApplied.Load() {
				if reloadedParent.Status != StrmGenerationStatusCancelled {
					t.Fatalf("round %d 父任务取消成功后状态 = %s，期望 cancelled", round, reloadedParent.Status)
				}
				if dbFinalizing != 0 || dbCancelled != childCount-dbFailed {
					t.Fatalf("round %d 父任务取消后子状态不一致: cancelled=%d finalizing=%d failed=%d",
						round, dbCancelled, dbFinalizing, dbFailed)
				}
				if len(parentCancelIDs) == 0 || parentCancelIDs[0] != parent.ID || !slices.IsSorted(parentCancelIDs[1:]) {
					t.Fatalf("round %d 级联取消 ID 列表异常: %v", round, parentCancelIDs)
				}
			} else {
				if wantAccepted+wantFailed+wantSkipped != childCount {
					t.Fatalf("round %d 父任务未取消但已处理总数 = %d，期望 %d", round, wantAccepted+wantFailed+wantSkipped, childCount)
				}
				if dbFinalizing != int(acceptedOK.Load()+skippedOK.Load()) || dbCancelled != int(childCancelOK.Load()) {
					t.Fatalf("round %d 子任务终态分布不一致: finalizing=%d cancelled=%d failed=%d",
						round, dbFinalizing, dbCancelled, dbFailed)
				}
				wantParentStatus := StrmGenerationStatusCompleted
				switch {
				case wantFailed > 0:
					wantParentStatus = StrmGenerationStatusFailed
				case wantAccepted == 0 && skippedOK.Load() > 0:
					wantParentStatus = StrmGenerationStatusSkipped
				case wantAccepted == 0 && childCancelOK.Load() > 0:
					wantParentStatus = StrmGenerationStatusCancelled
				}
				if reloadedParent.Status != wantParentStatus {
					t.Fatalf("round %d 父任务终态 = %s，期望 %s", round, reloadedParent.Status, wantParentStatus)
				}
			}
		}
	})

	t.Run("same_child_and_retire_race_zero_deadlock", func(t *testing.T) {
		const (
			rounds     = 10
			childCount = 8
		)
		var deadlocks atomic.Int64

		for round := range rounds {
			missingSyncPathID := uint(9000 + round)
			parent := &StrmGenerationTask{
				Source:      StrmGenerationSourceWebhook,
				TaskType:    StrmGenerationTaskTypeDirectoryScan,
				SyncPathId:  missingSyncPathID,
				AccountId:   2,
				TotalItems:  childCount,
				Status:      StrmGenerationStatusWaitingChildren,
				RequestHash: fmt.Sprintf("pg:retire-race:parent:%d", round),
			}
			if err := conn.Create(parent).Error; err != nil {
				t.Fatalf("round %d 创建父任务失败: %v", round, err)
			}

			children := make([]StrmGenerationTask, childCount)
			for i := range childCount {
				children[i] = StrmGenerationTask{
					Source:       StrmGenerationSourceWebhook,
					TaskType:     StrmGenerationTaskTypeFile,
					ParentTaskId: parent.ID,
					SyncPathId:   missingSyncPathID,
					AccountId:    2,
					FileId:       fmt.Sprintf("rr%d-f%d", round, i),
					Status:       StrmGenerationStatusRunning,
				}
			}
			if err := conn.CreateInBatches(&children, childCount).Error; err != nil {
				t.Fatalf("round %d 创建子任务失败: %v", round, err)
			}

			var (
				wg       sync.WaitGroup
				start    = make(chan struct{})
				errMu    sync.Mutex
				pgErrors []error
			)
			checkPGError := func(op string, err error) {
				if err == nil {
					return
				}
				if isPostgresDeadlockError(err) {
					deadlocks.Add(1)
				}
				if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr != nil {
					errMu.Lock()
					pgErrors = append(pgErrors, fmt.Errorf("round %d %s (SQLSTATE %s): %w", round, op, pgErr.SQLState(), err))
					errMu.Unlock()
				}
			}

			wg.Go(func() {
				<-start
				_, _, _, err := CancelStrmGenerationTask(ctx, parent.ID)
				checkPGError("CancelParent", err)
			})
			wg.Go(func() {
				<-start
				_, err := RetireStrmGenerationTasksForMissingSyncPath(ctx, missingSyncPathID)
				checkPGError("RetireMissingSyncPath", err)
			})

			for i := range childCount {
				child := children[i]
				// 对同一子任务并发叠加 CancelChild 与 Finalizing/Failed/MarkSkipping，验证锁序绝不死锁。
				wg.Go(func() {
					<-start
					_, _, _, err := CancelStrmGenerationTask(ctx, child.ID)
					checkPGError(fmt.Sprintf("CancelChild(%d)", child.ID), err)
				})
				switch i % 3 {
				case 0:
					wg.Go(func() {
						<-start
						_, err := MarkStrmGenerationChildFinalizing(child.ID, parent.ID, StrmGenerationParentProgress{Accepted: 1})
						checkPGError(fmt.Sprintf("ChildFinalizing(%d)", child.ID), err)
					})
				case 1:
					wg.Go(func() {
						<-start
						_, err := MarkStrmGenerationChildFailed(child.ID, parent.ID, "race-fail")
						checkPGError(fmt.Sprintf("ChildFailed(%d)", child.ID), err)
					})
				case 2:
					wg.Go(func() {
						<-start
						c := child
						_, err := c.MarkSkipping("race-skip")
						checkPGError(fmt.Sprintf("ChildMarkSkipping(%d)", child.ID), err)
					})
				}
			}

			close(start)
			wg.Wait()

			if deadlocks.Load() > 0 || len(pgErrors) > 0 {
				t.Fatalf("round %d 出现 PostgreSQL 错误/死锁 (deadlocks=%d): %v", round, deadlocks.Load(), pgErrors)
			}

			reloadedParent, err := GetStrmGenerationTaskByID(parent.ID)
			if err != nil {
				t.Fatalf("round %d 读取父任务失败: %v", round, err)
			}
			if isActiveStrmGenerationStatus(reloadedParent.Status) {
				t.Fatalf("round %d 父任务应已进入终态，实际 %s", round, reloadedParent.Status)
			}
		}
	})
}
