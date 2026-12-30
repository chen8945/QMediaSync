package emby

import (
	"context"
	"errors"
	"testing"
	"time"

	"qmediasync/internal/models"
)

type withoutEmbyVerificationContext struct{ context.Context }

func (ctx withoutEmbyVerificationContext) Value(key any) any {
	if _, ok := key.(embyDeletionVerificationKey); ok {
		return nil
	}
	return ctx.Context.Value(key)
}

// 验证最终发送守卫（BeforeSend/FinalGuard）在队列回调中零 Emby HTTP，且严格校验窗口与上下文有效性。
func TestEmbySourceFinalGuardUsesCompletedReadsOnly(t *testing.T) {
	for _, state := range []string{"complete", "expired_verification", "missing_verification", "no_verification_context"} {
		t.Run(state, func(t *testing.T) {
			f := setupCleanupWorkerTest(t, "Movie", true)
			finalCalls := 0
			f.worker.verify = func(ctx context.Context, input models.EmbyDeletionInput, target models.EmbyDeletionTarget) error {
				if !IsEmbyDeletionFinalGuard(ctx) || target.Kind != "directory" {
					return verifyEmbyDeletion(ctx, input, target)
				}
				finalCalls++
				cache := ctx.Value(embyDeletionVerificationKey{}).(*embyDeletionVerificationState)
				switch state {
				case "expired_verification":
					cache.completedAt = cache.now().Add(-embyDeletionVerificationWindow)
				case "missing_verification":
					cache.loaded = false
				case "no_verification_context":
					ctx = withoutEmbyVerificationContext{ctx}
				}
				localBefore := f.localReads.Load()
				fullBefore := f.fullScans.Load()
				err := verifyEmbyDeletion(ctx, input, target)
				if f.fullScans.Load() != fullBefore || f.localReads.Load() != localBefore {
					t.Errorf("final guard must not issue Emby HTTP: local %d->%d full %d->%d", localBefore, f.localReads.Load(), fullBefore, f.fullScans.Load())
				}
				if state == "complete" {
					if err != nil {
						t.Errorf("valid verification rejected: %v", err)
					}
					return err
				}
				if !errors.Is(err, models.ErrEmbySnapshotStale) {
					t.Errorf("invalid verification accepted: %v", err)
				}
				return err
			}
			f.receive(t)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			f.worker.process(ctx, claimWebhookTest(t))
			wantWrites := 0
			if state == "complete" {
				wantWrites = 1
			}
			if finalCalls != 1 || f.fullScans.Load() != 0 || f.cloud.directoryCalls != wantWrites {
				t.Fatalf("final=%d full scans=%d directory writes=%d, want writes=%d", finalCalls, f.fullScans.Load(), f.cloud.directoryCalls, wantWrites)
			}
		})
	}
}

func TestEmbyFileFinalGuardDoesNotReloadExpiredSnapshot(t *testing.T) {
	f := setupCleanupWorkerTest(t, "Movie", false)
	finalCalls := 0
	f.worker.verify = func(ctx context.Context, input models.EmbyDeletionInput, target models.EmbyDeletionTarget) error {
		if IsEmbyDeletionFinalGuard(ctx) {
			finalCalls++
			cache := ctx.Value(embyDeletionVerificationKey{}).(*embyDeletionVerificationState)
			cache.completedAt = cache.now().Add(-embyDeletionVerificationWindow)
		}
		return verifyEmbyDeletion(ctx, input, target)
	}
	record := f.receive(t)
	f.worker.process(t.Context(), claimWebhookTest(t))
	if finalCalls != 1 || f.fullScans.Load() != 0 || len(f.cloud.batchCalls) != 0 || readWebhookTest(t, record.ID).Status == models.EmbyWebhookDone {
		t.Fatalf("文件发送前未拦截过期核验或发起了写请求：final=%d scans=%d writes=%v", finalCalls, f.fullScans.Load(), f.cloud.batchCalls)
	}
}
