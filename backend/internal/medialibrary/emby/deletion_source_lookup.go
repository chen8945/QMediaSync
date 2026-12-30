package emby

import (
	"context"
	"errors"
	"path"
	"strings"
	"time"

	v115open "qmediasync/internal/cloud/v115/openapi"
	"qmediasync/internal/models"
)

type embySourceLocationKey struct {
	source   models.SourceType
	account  uint
	identity string
	object   string
}

// readAt 保留真实读取开始时间；失败也在本次持有范围的执行中复用。
type embySourceLocationRead struct {
	ready        chan struct{}
	key          embySourceLocationKey
	writeVersion uint64
	readAt       time.Time
	snapshotAt   time.Time
	path         string
	file         models.EmbyRemoteFile
	err          error
}

func validEmbySourceCode(code string) bool {
	if len(code) > 128 {
		return false
	}
	for _, c := range code {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return code != ""
}

func validEmbySourcePath(value string) bool {
	return strings.HasPrefix(value, "/") && path.Clean(value) == value && !strings.ContainsAny(value, "\\\x00")
}

func validEmbySourceName(value string) bool {
	return value != "" && value != "." && value != ".." && !strings.ContainsAny(value, "/\\\x00")
}

func cachedEmbySourceIdentity(ctx context.Context, key embySourceLocationKey, load func(context.Context) (embySourceIdentity, error)) (*embySourceLocationRead, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cache, _ := ctx.Value(embyDeletionVerificationKey{}).(*embyDeletionVerificationState)
	finalGuard := IsEmbyDeletionFinalGuard(ctx)
	if cache == nil && finalGuard {
		return nil, models.ErrEmbySnapshotStale
	}
	read := &embySourceLocationRead{ready: make(chan struct{}), key: key, readAt: time.Now()}
	budget := embyDeletionVerificationWindow
	if cache != nil {
		for {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			cache.mu.Lock()
			previous := cache.sourceReads[key]
			if previous != nil {
				select {
				case <-previous.ready:
					if previous.err != nil || cache.loaded && previous.snapshotAt == cache.completedAt && cache.now().Sub(cache.completedAt) < embyDeletionVerificationWindow && cache.now().Sub(previous.readAt) < embyDeletionVerificationWindow && embySourceWriteStillCurrent(previous) {
						cache.mu.Unlock()
						return previous, previous.err
					}
				default:
					cache.mu.Unlock()
					if finalGuard {
						return nil, models.ErrEmbySnapshotStale
					}
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-previous.ready:
						continue
					}
				}
			}
			if finalGuard {
				cache.mu.Unlock()
				return nil, models.ErrEmbySnapshotStale
			}
			read.readAt, read.snapshotAt = cache.now(), cache.completedAt
			budget = min(budget, embyDeletionVerificationWindow-cache.now().Sub(cache.completedAt))
			if !cache.loaded || budget <= 0 {
				cache.mu.Unlock()
				return nil, models.ErrEmbySnapshotStale
			}
			if cache.sourceReads == nil {
				cache.sourceReads = map[embySourceLocationKey]*embySourceLocationRead{}
			}
			cache.sourceReads[key] = read
			cache.mu.Unlock()
			break
		}
	}
	readCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	identity, err := load(readCtx)
	read.path, read.file, read.err = identity.path, identity.file, err
	if !identity.readAt.IsZero() && identity.readAt.Before(read.readAt) {
		read.readAt = identity.readAt
	}
	if read.err == nil {
		read.err = readCtx.Err()
	}
	if read.err == nil && key.source == models.SourceType115 {
		var idle bool
		read.writeVersion, idle = v115open.DirectoryReadVersion(key.account, read.file.ParentID)
		if !idle {
			read.err = models.ErrEmbySnapshotStale
		}
	}
	if read.err == nil {
		read.err = embySourceReadFresh(ctx, read)
	}
	// 客户端错误可能包含请求信息；本地失败缓存不保留 URL、Token 或响应正文。
	switch {
	case errors.Is(read.err, context.Canceled):
		read.err = context.Canceled
	case errors.Is(read.err, context.DeadlineExceeded):
		read.err = context.DeadlineExceeded
	case errors.Is(read.err, models.ErrEmbySnapshotStale):
		read.err = models.ErrEmbySnapshotStale
	case errors.Is(read.err, models.ErrEmbyIdentityAmbiguous):
		read.err = models.ErrEmbyIdentityAmbiguous
	case read.err != nil:
		read.err = models.ErrEmbyDeleteUnverified
	}
	close(read.ready)
	return read, read.err
}

func embySourceReadFresh(ctx context.Context, read *embySourceLocationRead) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	now := time.Now()
	if cache, ok := ctx.Value(embyDeletionVerificationKey{}).(*embyDeletionVerificationState); ok {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		now = cache.now()
		if !cache.loaded || cache.completedAt != read.snapshotAt || now.Sub(cache.completedAt) >= embyDeletionVerificationWindow {
			return models.ErrEmbySnapshotStale
		}
	}
	if now.Sub(read.readAt) >= embyDeletionVerificationWindow || !embySourceWriteStillCurrent(read) {
		return models.ErrEmbySnapshotStale
	}
	return nil
}

func embySourceWriteStillCurrent(read *embySourceLocationRead) bool {
	if read.key.source != models.SourceType115 {
		return true
	}
	version, idle := v115open.DirectoryReadVersion(read.key.account, read.file.ParentID)
	return idle && version == read.writeVersion
}
