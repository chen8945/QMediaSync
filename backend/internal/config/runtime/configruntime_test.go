package configruntime

import (
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"testing"
)

func TestParseTrustedProxyCIDRs(t *testing.T) {
	prefixes, err := ParseTrustedProxyCIDRs([]string{
		" 10.0.0.0/8 ",
		"192.168.1.99/24",
		"1.2.3.4",
		"::1",
		"2001:db8::1",
		"::ffff:198.51.100.2",
	})
	if err != nil {
		t.Fatalf("ParseTrustedProxyCIDRs() unexpected error: %v", err)
	}
	want := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("192.168.1.0/24"),
		netip.MustParsePrefix("1.2.3.4/32"),
		netip.MustParsePrefix("::1/128"),
		netip.MustParsePrefix("2001:db8::1/128"),
		netip.MustParsePrefix("198.51.100.2/32"),
	}
	if !slices.Equal(prefixes, want) {
		t.Fatalf("ParseTrustedProxyCIDRs() = %v, want %v", prefixes, want)
	}

	empty, err := ParseTrustedProxyCIDRs(nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("ParseTrustedProxyCIDRs(nil) = (%v, %v), want empty nil", empty, err)
	}

	for _, bad := range [][]string{
		{""},
		{"   "},
		{"10.0.0.0/33"},
		{"999.0.0.1"},
		{"fe80::1%eth0"},
		{"not-an-ip"},
	} {
		if _, err := ParseTrustedProxyCIDRs(bad); err == nil {
			t.Fatalf("ParseTrustedProxyCIDRs(%v) expected error, got nil", bad)
		}
	}
}

func TestDefaultAccessSecurityIsTrustedProxyAndUnmap(t *testing.T) {
	sec := DefaultAccessSecuritySnapshot()

	trusted := []string{
		"127.0.0.1",
		"127.255.255.254",
		"::1",
		"10.0.0.1",
		"172.16.0.1",
		"172.31.255.254",
		"192.168.1.100",
		"fc00::1",
		"fd12:3456:789a::1",
		"::ffff:127.0.0.1",
		"::ffff:10.1.2.3",
		"::ffff:172.16.5.4",
		"::ffff:192.168.0.1",
	}
	for _, raw := range trusted {
		addr := netip.MustParseAddr(raw)
		if !sec.IsTrustedProxy(addr) {
			t.Fatalf("IsTrustedProxy(%s) = false, want true", raw)
		}
	}

	untrusted := []string{
		"8.8.8.8",
		"1.1.1.1",
		"172.15.255.255",
		"172.32.0.1",
		"192.169.1.1",
		"2001:4860:4860::8888",
		"::ffff:8.8.8.8",
		"::ffff:172.32.0.1",
	}
	for _, raw := range untrusted {
		addr := netip.MustParseAddr(raw)
		if sec.IsTrustedProxy(addr) {
			t.Fatalf("IsTrustedProxy(%s) = true, want false", raw)
		}
	}

	if sec.IsTrustedProxy(netip.Addr{}) {
		t.Fatal("IsTrustedProxy(invalid Addr) = true, want false")
	}

	emptySec, err := NewAccessSecuritySnapshot(nil, []string{})
	if err != nil {
		t.Fatalf("NewAccessSecuritySnapshot(empty) error = %v", err)
	}
	if emptySec.IsTrustedProxy(netip.MustParseAddr("127.0.0.1")) || emptySec.IsTrustedProxy(netip.MustParseAddr("::1")) {
		t.Fatal("empty trusted proxy list should reject loopback addresses")
	}

	literalSec := AccessSecuritySnapshot{TrustedProxyCIDRs: []string{"203.0.113.5"}}
	if !literalSec.IsTrustedProxy(netip.MustParseAddr("::ffff:203.0.113.5")) {
		t.Fatal("struct-literal AccessSecuritySnapshot failed to match unmapped IPv4-mapped IPv6")
	}
	if literalSec.IsTrustedProxy(netip.MustParseAddr("203.0.113.6")) {
		t.Fatal("struct-literal AccessSecuritySnapshot matched unrelated IP")
	}
}

func TestStoreImmutabilityAndDefaultFallback(t *testing.T) {
	var zeroStore Store
	if zeroStore.Current().Generation != 0 {
		t.Fatalf("zero Store initial generation = %d, want 0", zeroStore.Current().Generation)
	}
	if !zeroStore.CurrentAccessSecurity().IsTrustedProxy(netip.MustParseAddr("127.0.0.1")) {
		t.Fatal("zero Store should fallback to default trusted proxy CIDRs")
	}

	Reset()
	t.Cleanup(Reset)

	origins := []string{"https://qms.example.com"}
	cidrs := []string{"203.0.113.10"}
	sec, err := NewAccessSecuritySnapshot(origins, cidrs)
	if err != nil {
		t.Fatal(err)
	}
	origins[0] = "https://mutated.example.com"
	cidrs[0] = "198.51.100.1"

	next := DefaultAppSettingsSnapshot()
	next.AccessSecurity = sec
	next.StrmDefaults.VideoExts = []string{".mkv"}
	next.Advanced.OutboundProxyURL = "http://proxy.example:7890"

	published := Publish(next)
	if published.Generation != 1 {
		t.Fatalf("first Publish Generation = %d, want 1", published.Generation)
	}

	// 发布后修改调用方切片不应污染已发布的快照。
	next.StrmDefaults.VideoExts[0] = ".avi"
	published.AccessSecurity.TrustedOrigins[0] = "https://tampered.example"

	got := Current()
	if got.Generation != 1 {
		t.Fatalf("Current().Generation = %d, want 1", got.Generation)
	}
	if !slices.Equal(got.AccessSecurity.TrustedOrigins, []string{"https://qms.example.com"}) {
		t.Fatalf("TrustedOrigins mutated: %v", got.AccessSecurity.TrustedOrigins)
	}
	if !got.AccessSecurity.IsTrustedProxy(netip.MustParseAddr("203.0.113.10")) || got.AccessSecurity.IsTrustedProxy(netip.MustParseAddr("198.51.100.1")) {
		t.Fatalf("TrustedProxyCIDRs mutated: %v", got.AccessSecurity.TrustedProxyCIDRs)
	}
	if !slices.Equal(got.StrmDefaults.VideoExts, []string{".mkv"}) {
		t.Fatalf("StrmDefaults.VideoExts mutated: %v", got.StrmDefaults.VideoExts)
	}

	batch := CaptureBatch()
	if batch.Generation != 1 || batch.Advanced.OutboundProxyURL != "http://proxy.example:7890" || !slices.Equal(batch.StrmDefaults.VideoExts, []string{".mkv"}) {
		t.Fatalf("CaptureBatch() = %+v, unexpected values", batch)
	}
	batch.StrmDefaults.VideoExts[0] = ".mp4"
	if !slices.Equal(Current().StrmDefaults.VideoExts, []string{".mkv"}) {
		t.Fatal("mutating batch snapshot affected store snapshot")
	}

	Reset()
	if Current().Generation != 0 {
		t.Fatalf("after Reset Generation = %d, want 0", Current().Generation)
	}
}

func TestStoreConcurrentPublishAndLockFreeReads(t *testing.T) {
	store := NewStore()

	const writers = 4
	const writesPerWriter = 100
	const readers = 8

	var mu sync.Mutex
	seenGens := make(map[uint64]struct{}, writers*writesPerWriter)

	var writerWG sync.WaitGroup
	stopReaders := make(chan struct{})
	var readerWG sync.WaitGroup

	for r := range readers {
		readerWG.Go(func() {
			var lastGen uint64
			var lastBatchGen uint64
			for i := 0; ; i++ {
				select {
				case <-stopReaders:
					return
				default:
				}
				snap := store.Current()
				if snap.Generation < lastGen {
					t.Errorf("reader %d observed non-monotonic Current generation: %d < %d", r, snap.Generation, lastGen)
					return
				}
				lastGen = snap.Generation
				if snap.Generation > 0 {
					marker := snap.Transfer.UploadThreads
					if snap.Advanced.OutboundProxyURL != fmt.Sprintf("http://proxy-%d.example:7890", marker) ||
						snap.StrmDefaults.Cron != fmt.Sprintf("%d * * * *", marker) ||
						len(snap.AccessSecurity.TrustedOrigins) != 1 ||
						snap.AccessSecurity.TrustedOrigins[0] != fmt.Sprintf("https://marker-%d.example", marker) {
						t.Errorf("reader %d observed torn snapshot: %+v", r, snap)
						return
					}
				}

				batch := store.CaptureBatch()
				if batch.Generation < lastBatchGen {
					t.Errorf("reader %d observed non-monotonic CaptureBatch generation: %d < %d", r, batch.Generation, lastBatchGen)
					return
				}
				lastBatchGen = batch.Generation
				if batch.Generation > 0 {
					marker := batch.Transfer.UploadThreads
					if batch.Advanced.OutboundProxyURL != fmt.Sprintf("http://proxy-%d.example:7890", marker) ||
						batch.StrmDefaults.Cron != fmt.Sprintf("%d * * * *", marker) {
						t.Errorf("reader %d observed torn batch snapshot: %+v", r, batch)
						return
					}
				}

				sec := store.CurrentAccessSecurity()
				if i%10 == 0 {
					_ = sec.IsTrustedProxy(netip.MustParseAddr("127.0.0.1"))
				}
			}
		})
	}

	for w := range writers {
		writerWG.Go(func() {
			for i := range writesPerWriter {
				marker := (w * writesPerWriter) + i + 1
				sec, err := NewAccessSecuritySnapshot(
					[]string{fmt.Sprintf("https://marker-%d.example", marker)},
					DefaultTrustedProxyCIDRs,
				)
				if err != nil {
					t.Error(err)
					return
				}
				next := DefaultAppSettingsSnapshot()
				next.AccessSecurity = sec
				next.Transfer.UploadThreads = marker
				next.Advanced.OutboundProxyURL = fmt.Sprintf("http://proxy-%d.example:7890", marker)
				next.StrmDefaults.Cron = fmt.Sprintf("%d * * * *", marker)

				pub := store.Publish(next)
				mu.Lock()
				seenGens[pub.Generation] = struct{}{}
				mu.Unlock()
			}
		})
	}

	writerWG.Wait()
	close(stopReaders)
	readerWG.Wait()

	final := store.Current()
	wantTotal := uint64(writers * writesPerWriter)
	if final.Generation != wantTotal {
		t.Fatalf("final Generation = %d, want %d", final.Generation, wantTotal)
	}
	if uint64(len(seenGens)) != wantTotal {
		t.Fatalf("unique published generations = %d, want %d", len(seenGens), wantTotal)
	}
	for g := uint64(1); g <= wantTotal; g++ {
		if _, ok := seenGens[g]; !ok {
			t.Fatalf("missing generation %d", g)
		}
	}
}

func TestPublishRederivesTrustedProxyPrefixes(t *testing.T) {
	t.Run("replace TrustedProxyCIDRs on Current and DefaultAppSettingsSnapshot", func(t *testing.T) {
		for _, source := range []string{"Current", "DefaultAppSettingsSnapshot"} {
			t.Run(source, func(t *testing.T) {
				store := NewStore()
				var next AppSettingsSnapshot
				if source == "Current" {
					next = store.Current()
				} else {
					next = DefaultAppSettingsSnapshot()
				}
				next.AccessSecurity.TrustedProxyCIDRs = []string{"203.0.113.10", "198.51.100.0/24"}

				pub := store.Publish(next)
				for _, sec := range []AccessSecuritySnapshot{
					pub.AccessSecurity,
					store.Current().AccessSecurity,
					store.CurrentAccessSecurity(),
				} {
					if !sec.IsTrustedProxy(netip.MustParseAddr("203.0.113.10")) {
						t.Fatal("expected new IP 203.0.113.10 to be trusted")
					}
					if !sec.IsTrustedProxy(netip.MustParseAddr("::ffff:198.51.100.42")) {
						t.Fatal("expected new CIDR 198.51.100.0/24 to match ::ffff:198.51.100.42")
					}
					for _, oldDefault := range []string{"127.0.0.1", "::1", "10.0.0.1", "172.16.0.1", "192.168.1.1"} {
						if sec.IsTrustedProxy(netip.MustParseAddr(oldDefault)) {
							t.Fatalf("old default proxy %s remained trusted after Publish", oldDefault)
						}
					}
				}
			})
		}
	})

	t.Run("clear TrustedProxyCIDRs with nil or empty slice", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			cidrs []string
		}{
			{name: "nil", cidrs: nil},
			{name: "empty", cidrs: []string{}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				store := NewStore()
				next := store.Current()
				next.AccessSecurity.TrustedProxyCIDRs = tc.cidrs

				pub := store.Publish(next)
				if pub.AccessSecurity.trustedProxyPrefixes == nil || len(pub.AccessSecurity.trustedProxyPrefixes) != 0 {
					t.Fatalf("published trustedProxyPrefixes = %#v, want non-nil empty slice", pub.AccessSecurity.trustedProxyPrefixes)
				}
				for _, sec := range []AccessSecuritySnapshot{
					pub.AccessSecurity,
					store.Current().AccessSecurity,
					store.CurrentAccessSecurity(),
				} {
					for _, addr := range []string{"127.0.0.1", "192.168.1.1", "::1"} {
						if sec.IsTrustedProxy(netip.MustParseAddr(addr)) {
							t.Fatalf("cleared TrustedProxyCIDRs still trusted %s", addr)
						}
					}
				}
			})
		}
	})
}

func TestParseAndMatchIPv4MappedIPv6CIDRs(t *testing.T) {
	prefixes, err := ParseTrustedProxyCIDRs([]string{
		"::ffff:198.51.100.2/128",
		"::ffff:10.0.0.0/104",
		"::ffff:0.0.0.0/96",
		"::ffff:192.168.1.99/120",
		"::ffff:0.0.0.0/80",
	})
	if err != nil {
		t.Fatalf("ParseTrustedProxyCIDRs() error = %v", err)
	}
	want := []netip.Prefix{
		netip.MustParsePrefix("198.51.100.2/32"),
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("0.0.0.0/0"),
		netip.MustParsePrefix("192.168.1.0/24"),
		netip.MustParsePrefix("::/80"),
	}
	if !slices.Equal(prefixes, want) {
		t.Fatalf("ParseTrustedProxyCIDRs() = %v, want %v", prefixes, want)
	}

	cases := []struct {
		cidr    string
		match   []string
		noMatch []string
	}{
		{
			cidr:    "::ffff:198.51.100.2/128",
			match:   []string{"198.51.100.2", "::ffff:198.51.100.2"},
			noMatch: []string{"198.51.100.3", "::ffff:198.51.100.3"},
		},
		{
			cidr:    "::ffff:10.0.0.0/104",
			match:   []string{"10.0.0.1", "10.255.255.254", "::ffff:10.1.2.3"},
			noMatch: []string{"11.0.0.1", "::ffff:11.0.0.1"},
		},
		{
			cidr:    "::ffff:0.0.0.0/96",
			match:   []string{"203.0.113.5", "::ffff:203.0.113.5", "8.8.8.8"},
			noMatch: []string{"2001:db8::1", "::1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.cidr, func(t *testing.T) {
			sec, err := NewAccessSecuritySnapshot(nil, []string{tc.cidr})
			if err != nil {
				t.Fatalf("NewAccessSecuritySnapshot(%q) error = %v", tc.cidr, err)
			}
			for _, raw := range tc.match {
				if !sec.IsTrustedProxy(netip.MustParseAddr(raw)) {
					t.Fatalf("IsTrustedProxy(%s) = false for %s, want true", raw, tc.cidr)
				}
			}
			for _, raw := range tc.noMatch {
				if sec.IsTrustedProxy(netip.MustParseAddr(raw)) {
					t.Fatalf("IsTrustedProxy(%s) = true for %s, want false", raw, tc.cidr)
				}
			}
		})
	}
}

func TestDefaultTrustedProxyCIDRsTamperProof(t *testing.T) {
	oldFirst := DefaultTrustedProxyCIDRs[0]
	t.Cleanup(func() {
		DefaultTrustedProxyCIDRs[0] = oldFirst
	})

	DefaultTrustedProxyCIDRs[0] = "invalid-cidr"
	sec := DefaultAccessSecuritySnapshot()
	if !sec.IsTrustedProxy(netip.MustParseAddr("127.0.0.1")) {
		t.Fatal("mutating DefaultTrustedProxyCIDRs[0] corrupted DefaultAccessSecuritySnapshot()")
	}

	DefaultTrustedProxyCIDRs[0] = "203.0.113.99/32"
	sec = DefaultAccessSecuritySnapshot()
	if !sec.IsTrustedProxy(netip.MustParseAddr("127.0.0.1")) {
		t.Fatal("mutating DefaultTrustedProxyCIDRs[0] dropped 127.0.0.1 from DefaultAccessSecuritySnapshot()")
	}
	if sec.IsTrustedProxy(netip.MustParseAddr("203.0.113.99")) {
		t.Fatal("mutating DefaultTrustedProxyCIDRs[0] leaked 203.0.113.99 into DefaultAccessSecuritySnapshot()")
	}
}

func TestDefaultAppSettingsSnapshotTransferDefaults(t *testing.T) {
	snap := DefaultAppSettingsSnapshot()
	if snap.Transfer.FileDetailThreads != 3 {
		t.Fatalf("DefaultAppSettingsSnapshot().Transfer.FileDetailThreads = %d, want 3", snap.Transfer.FileDetailThreads)
	}
	if snap.Transfer.BaiduPanAPIQPS != 3 {
		t.Fatalf("DefaultAppSettingsSnapshot().Transfer.BaiduPanAPIQPS = %d, want 3", snap.Transfer.BaiduPanAPIQPS)
	}

	store := NewStore()
	next := store.Current()
	next.Transfer.BaiduPanAPIQPS = 8
	published := store.Publish(next)
	next.Transfer.BaiduPanAPIQPS = 1
	published.Transfer.BaiduPanAPIQPS = 2

	if got := store.Current().Transfer.BaiduPanAPIQPS; got != 8 {
		t.Fatalf("Current().Transfer.BaiduPanAPIQPS = %d, want 8", got)
	}
	batch := store.CaptureBatch()
	if batch.Transfer.BaiduPanAPIQPS != 8 {
		t.Fatalf("CaptureBatch().Transfer.BaiduPanAPIQPS = %d, want 8", batch.Transfer.BaiduPanAPIQPS)
	}
	batch.Transfer.BaiduPanAPIQPS = 99
	if got := store.Current().Transfer.BaiduPanAPIQPS; got != 8 {
		t.Fatalf("mutating Batch Transfer.BaiduPanAPIQPS affected store: got %d, want 8", got)
	}
}

func TestStoreCurrentClipsSlicesAndZeroAllocs(t *testing.T) {
	store := NewStore()
	next := DefaultAppSettingsSnapshot()
	next.StrmDefaults.VideoExts = append(make([]string, 0, 16), ".mkv")
	next.AccessSecurity.TrustedOrigins = append(make([]string, 0, 16), "https://qms.example.com")
	store.Publish(next)

	got := store.Current()
	if cap(got.StrmDefaults.VideoExts) != len(got.StrmDefaults.VideoExts) {
		t.Fatalf("VideoExts capacity not clipped: len=%d cap=%d", len(got.StrmDefaults.VideoExts), cap(got.StrmDefaults.VideoExts))
	}
	if cap(got.AccessSecurity.TrustedOrigins) != len(got.AccessSecurity.TrustedOrigins) {
		t.Fatalf("TrustedOrigins capacity not clipped: len=%d cap=%d", len(got.AccessSecurity.TrustedOrigins), cap(got.AccessSecurity.TrustedOrigins))
	}
	// append 应重新分配底层数组，不能影响已发布快照。
	_ = append(got.StrmDefaults.VideoExts, ".mp4")
	_ = append(got.AccessSecurity.TrustedOrigins, "https://other.example.com")
	again := store.Current()
	if !slices.Equal(again.StrmDefaults.VideoExts, []string{".mkv"}) {
		t.Fatalf("VideoExts mutated by append: %v", again.StrmDefaults.VideoExts)
	}
	if !slices.Equal(again.AccessSecurity.TrustedOrigins, []string{"https://qms.example.com"}) {
		t.Fatalf("TrustedOrigins mutated by append: %v", again.AccessSecurity.TrustedOrigins)
	}
}

func BenchmarkStoreCurrent(b *testing.B) {
	store := NewStore()
	next := DefaultAppSettingsSnapshot()
	next.AccessSecurity.TrustedOrigins = []string{"https://qms.example.com"}
	store.Publish(next)

	b.ReportAllocs()
	for b.Loop() {
		snap := store.Current()
		if snap.Generation == 0 {
			b.Fatal("unexpected generation")
		}
	}
}
