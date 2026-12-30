package emby

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"qmediasync/internal/models"
)

func TestEmbySourceLookupRequiresConfiguredRouteAndAccount(t *testing.T) {
	for _, test := range []struct {
		name   string
		url    string
		code   string
		source models.SourceType
		want   string
	}{
		{name: "115 generated", url: "https://qms.test/115/url/video.mkv?pickcode=live&userid=user-1", want: "live"},
		{name: "115 legacy", url: "https://qms.test/115/newurl?userid=user-1&pickcode=live&path=/misleading/inside.mkv", want: "live"},
		{name: "configured prefix", url: "http://alias.test/qms/115/url/video.mkv?userid=user-1&pickcode=live", want: "live"},
		{name: "matching aliases", url: "https://qms.test/115/newurl?userid=user-1&pickcode=live&pick_code=live", want: "live"},
		{name: "baidu", source: models.SourceTypeBaiduPan, url: "https://qms.test/baidupan/url/video.mkv?userid=user-1&pickcode=9876", want: "9876"},
		{name: "foreign host", url: "https://other.test/115/newurl?userid=user-1&pickcode=live"},
		{name: "host suffix", url: "https://qms.test.other.test/115/newurl?userid=user-1&pickcode=live"},
		{name: "different port", url: "https://qms.test:12333/115/newurl?userid=user-1&pickcode=live"},
		{name: "different scheme", url: "http://qms.test/115/newurl?userid=user-1&pickcode=live"},
		{name: "unsupported route", url: "https://qms.test/stream?userid=user-1&pickcode=live"},
		{name: "unsupported prefix", url: "https://qms.test/other/115/newurl?userid=user-1&pickcode=live"},
		{name: "generator replaces configured prefix", url: "http://alias.test/115/newurl?userid=user-1&pickcode=live", want: "live"},
		{name: "115 generator replaces base path and query", url: "http://query.test/115/url/video.mkv?userid=user-1&pickcode=live", want: "live"},
		{name: "baidu generator replaces base path and query", source: models.SourceTypeBaiduPan, url: "http://query.test/baidupan/url/video.mkv?userid=user-1&pickcode=9876", want: "9876"},
		{name: "prefix collision", url: "http://alias.test/qms2/115/newurl?userid=user-1&pickcode=live"},
		{name: "encoded route", url: "https://qms.test/%31%31%35/newurl?userid=user-1&pickcode=live"},
		{name: "route traversal", url: "https://qms.test/other/../115/newurl?userid=user-1&pickcode=live"},
		{name: "userinfo", url: "https://user:secret@qms.test/115/newurl?userid=user-1&pickcode=live"},
		{name: "missing account", url: "https://qms.test/115/newurl?pickcode=live"},
		{name: "other account", url: "https://qms.test/115/newurl?userid=user-2&pickcode=live"},
		{name: "duplicate account", url: "https://qms.test/115/newurl?userid=user-1&userid=user-1&pickcode=live"},
		{name: "duplicate object", url: "https://qms.test/115/newurl?userid=user-1&pickcode=live&pickcode=other"},
		{name: "conflicting aliases", url: "https://qms.test/115/newurl?userid=user-1&pickcode=live&pick_code=other"},
		{name: "unsupported parameter alias alone", url: "https://qms.test/115/newurl?userid=user-1&pick_code=live"},
		{name: "conflicting snapshot", url: "https://qms.test/115/newurl?userid=user-1&pickcode=live", code: "other"},
		{name: "whole URL is not object ID", url: "https://qms.test/115/newurl?userid=user-1&pickcode=live", code: "https://qms.test/115/newurl?userid=user-1&pickcode=live"},
		{name: "invalid query", url: "https://qms.test/115/newurl?userid=user-1&pickcode=live&bad=%xx"},
		{name: "path-valued object", url: "https://qms.test/115/newurl?userid=user-1&pickcode=/cloud/live.mkv"},
		{name: "baidu invalid ID", source: models.SourceTypeBaiduPan, url: "https://qms.test/baidupan/url/video.mkv?userid=user-1&pickcode=live"},
		{name: "baidu zero ID", source: models.SourceTypeBaiduPan, url: "https://qms.test/baidupan/url/video.mkv?userid=user-1&pickcode=0"},
		{name: "baidu overflowing ID", source: models.SourceTypeBaiduPan, url: "https://qms.test/baidupan/url/video.mkv?userid=user-1&pickcode=9223372036854775808"},
		{name: "baidu unknown route", source: models.SourceTypeBaiduPan, url: "https://qms.test/baidupan/newurl?userid=user-1&pickcode=9876"},
		{name: "other provider", source: models.SourceTypeBaiduPan, url: "https://qms.test/115/newurl?userid=user-1&pickcode=9876"},
		{name: "OpenList excluded", source: models.SourceTypeOpenList, url: "https://qms.test/115/newurl?userid=user-1&pickcode=live"},
	} {
		t.Run(test.name, func(t *testing.T) {
			sourceType := test.source
			if sourceType == "" {
				sourceType = models.SourceType115
			}
			gotSource, userID, code, ok := EmbySourceLookupIdentity(models.EmbySnapshotSource{Path: test.url, PickCode: test.code}, []string{"https://qms.test", "http://alias.test/qms", "http://query.test/prefix?ignored=1"})
			matched := ok && gotSource == sourceType && userID == "user-1"
			if matched != (test.want != "") || (matched && code != test.want) {
				t.Fatalf("source=%s user=%q code=%q ok=%t, want=%q", gotSource, userID, code, ok, test.want)
			}
		})
	}
}

func sourceLookupTestContext(t *testing.T) (context.Context, *embyDeletionVerificationState, *atomic.Int64) {
	t.Helper()
	clock := &atomic.Int64{}
	clock.Store(time.Now().UnixNano())
	cache := &embyDeletionVerificationState{loaded: true, now: func() time.Time { return time.Unix(0, clock.Load()) }}
	cache.completedAt = cache.now()
	return context.WithValue(t.Context(), embyDeletionVerificationKey{}, cache), cache, clock
}

func TestEmbySourceLookupCacheKeepsOriginalReadTimeAndIdentity(t *testing.T) {
	ctx, cache, clock := sourceLookupTestContext(t)
	key := embySourceLocationKey{models.SourceType115, 1, "principal", "live"}
	calls := 0
	load := func(context.Context) (embySourceIdentity, error) {
		calls++
		return embySourceIdentity{path: "/cloud/Other/live.mkv"}, nil
	}
	first, err := cachedEmbySourceIdentity(ctx, key, load)
	if err != nil {
		t.Fatal(err)
	}
	clock.Add(int64(embyDeletionVerificationWindow - time.Second))
	second, err := cachedEmbySourceIdentity(ctx, key, load)
	if err != nil || second.readAt != first.readAt || calls != 1 {
		t.Fatalf("cache renewed or reread: calls=%d err=%v", calls, err)
	}
	otherAccount := key
	otherAccount.account = 2
	if _, err := cachedEmbySourceIdentity(ctx, otherAccount, load); err != nil || calls != 2 {
		t.Fatalf("accounts shared a lookup: calls=%d err=%v", calls, err)
	}
	otherIdentity := key
	otherIdentity.identity = "replacement"
	if _, err := cachedEmbySourceIdentity(ctx, otherIdentity, load); err != nil || calls != 3 {
		t.Fatalf("principals shared a lookup: calls=%d err=%v", calls, err)
	}
	clock.Add(int64(time.Second))
	if _, err := cachedEmbySourceIdentity(ctx, key, load); !errors.Is(err, models.ErrEmbySnapshotStale) || calls != 3 {
		t.Fatalf("expired snapshot used: calls=%d err=%v", calls, err)
	}
	cache.completedAt = cache.now()
	if _, err := cachedEmbySourceIdentity(ctx, key, load); err != nil || calls != 4 {
		t.Fatalf("new snapshot failed to refresh source: calls=%d err=%v", calls, err)
	}
}

func TestEmbySourceLookupCacheRetainsFailureWithinAttempt(t *testing.T) {
	ctx, cache, clock := sourceLookupTestContext(t)
	key := embySourceLocationKey{models.SourceTypeBaiduPan, 1, "principal", "21"}
	calls := 0
	load := func(context.Context) (embySourceIdentity, error) {
		calls++
		return embySourceIdentity{}, errors.New("request secret=do-not-cache")
	}
	for range 2 {
		if _, err := cachedEmbySourceIdentity(ctx, key, load); !errors.Is(err, models.ErrEmbyDeleteUnverified) {
			t.Fatalf("unsafe or missing error: %v", err)
		}
		clock.Add(int64(time.Minute))
		cache.completedAt = cache.now()
	}
	if calls != 1 {
		t.Fatalf("failure retried for another directory: %d", calls)
	}
	newCtx, _, _ := sourceLookupTestContext(t)
	_, _ = cachedEmbySourceIdentity(newCtx, key, load)
	if calls != 2 {
		t.Fatal("new attempt retained previous failure")
	}
}

func TestEmbySourceLookupCacheSanitizesWrappedErrors(t *testing.T) {
	for _, test := range []struct {
		name  string
		cause error
		want  error
	}{
		{name: "cancelled", cause: context.Canceled, want: context.Canceled},
		{name: "timeout", cause: context.DeadlineExceeded, want: context.DeadlineExceeded},
		{name: "stale", cause: models.ErrEmbySnapshotStale, want: models.ErrEmbySnapshotStale},
		{name: "identity_conflict", cause: models.ErrEmbyIdentityAmbiguous, want: models.ErrEmbyIdentityAmbiguous},
		{name: "transport", cause: errors.New("transport failed"), want: models.ErrEmbyDeleteUnverified},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, _, _ := sourceLookupTestContext(t)
			key := embySourceLocationKey{models.SourceTypeBaiduPan, 1, "principal", "21"}
			calls := 0
			load := func(context.Context) (embySourceIdentity, error) {
				calls++
				return embySourceIdentity{}, &url.Error{Op: "GET", URL: "https://cloud.test/file?access_token=private-token", Err: fmt.Errorf("request: %w", test.cause)}
			}
			for range 2 {
				read, err := cachedEmbySourceIdentity(ctx, key, load)
				if err != test.want || read == nil || read.err != test.want {
					t.Fatalf("returned or cached a wrapped URL error: err=%v read=%+v", err, read)
				}
			}
			if calls != 1 {
				t.Fatalf("cached failure repeated lookup: %d", calls)
			}
		})
	}
}

func TestEmbySourceLookupRejectsLongReadAndReleasedContext(t *testing.T) {
	ctx, _, clock := sourceLookupTestContext(t)
	key := embySourceLocationKey{models.SourceType115, 1, "principal", "live"}
	if _, err := cachedEmbySourceIdentity(ctx, key, func(context.Context) (embySourceIdentity, error) {
		clock.Add(int64(embyDeletionVerificationWindow))
		return embySourceIdentity{path: "/cloud/Other/live.mkv"}, nil
	}); !errors.Is(err, models.ErrEmbySnapshotStale) {
		t.Fatalf("long lookup authorized an expired snapshot: %v", err)
	}
	released, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := cachedEmbySourceIdentity(released, key, func(context.Context) (embySourceIdentity, error) {
		t.Fatal("released execution performed I/O")
		return embySourceIdentity{}, nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("released context accepted: %v", err)
	}
}

func TestEmbySourceLookupDeduplicatesInFlightReads(t *testing.T) {
	ctx, _, _ := sourceLookupTestContext(t)
	key := embySourceLocationKey{models.SourceType115, 1, "principal", "live"}
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := cachedEmbySourceIdentity(ctx, key, func(readCtx context.Context) (embySourceIdentity, error) {
			close(started)
			select {
			case <-release:
				return embySourceIdentity{path: "/cloud/Other/live.mkv"}, nil
			case <-readCtx.Done():
				return embySourceIdentity{}, readCtx.Err()
			}
		})
		done <- err
	}()
	<-started
	sharedDone := make(chan error, 1)
	go func() {
		_, err := cachedEmbySourceIdentity(ctx, key, func(context.Context) (embySourceIdentity, error) {
			t.Error("in-flight lookup repeated")
			return embySourceIdentity{}, nil
		})
		sharedDone <- err
	}()
	waiter, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := cachedEmbySourceIdentity(waiter, key, func(context.Context) (embySourceIdentity, error) {
		t.Error("duplicate lookup")
		return embySourceIdentity{}, nil
	}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled waiter failed: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-sharedDone; err != nil {
		t.Fatal(err)
	}
	if _, err := cachedEmbySourceIdentity(ctx, key, func(context.Context) (embySourceIdentity, error) {
		t.Error("completed lookup repeated")
		return embySourceIdentity{}, nil
	}); err != nil {
		t.Fatal(err)
	}
}
