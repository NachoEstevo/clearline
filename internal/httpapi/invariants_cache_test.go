package httpapi

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NachoEstevo/clearline/internal/ledger"
)

func TestInvariantCacheTTLCoalescingAndRefresh(t *testing.T) {
	var calls atomic.Int32
	gate := make(chan struct{})
	var passNext atomic.Bool
	passNext.Store(true)

	fakeNow := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return fakeNow
	}

	cache := newInvariantCache(context.Background(), 15*time.Second, func(ctx context.Context) (ledger.InvariantAuditReport, error) {
		n := calls.Add(1)
		if n == 1 {
			<-gate
		}
		return ledger.InvariantAuditReport{
			Passed:      passNext.Load(),
			TotalChecks: 6,
			VerifiedAt:  nowFn(),
		}, nil
	})
	cache.now = nowFn

	const callers = 8
	var wg sync.WaitGroup
	reports := make([]ledger.InvariantAuditReport, callers)
	errs := make([]error, callers)

	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			reports[idx], errs[idx] = cache.Get(context.Background())
		}(i)
	}

	time.Sleep(30 * time.Millisecond)
	close(gate)
	wg.Wait()

	for i := 0; i < callers; i++ {
		if errs[i] != nil {
			t.Fatalf("caller %d error: %v", i, errs[i])
		}
		if !reports[i].Passed || !reports[i].VerifiedAt.Equal(reports[0].VerifiedAt) {
			t.Fatalf("expected coalesced report, got %+v", reports[i])
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected 1 singleflight verify call, got %d", got)
	}

	// Hit within TTL should preserve original verified_at and trigger 0 calls.
	mu.Lock()
	fakeNow = fakeNow.Add(10 * time.Second)
	mu.Unlock()
	cachedRep, err := cache.Get(context.Background())
	if err != nil {
		t.Fatalf("cached Get failed: %v", err)
	}
	if !cachedRep.VerifiedAt.Equal(reports[0].VerifiedAt) || calls.Load() != 1 {
		t.Fatalf("expected cache hit within TTL, calls=%d rep=%+v", calls.Load(), cachedRep)
	}

	// TTL expiry should trigger a new verification; even failing reports must be cached.
	mu.Lock()
	fakeNow = fakeNow.Add(10 * time.Second)
	mu.Unlock()
	passNext.Store(false)
	expiredRep, err := cache.Get(context.Background())
	if err != nil {
		t.Fatalf("expired Get failed: %v", err)
	}
	if expiredRep.Passed || calls.Load() != 2 {
		t.Fatalf("expected fresh failing report cached after TTL, calls=%d rep=%+v", calls.Load(), expiredRep)
	}
	secondFail, err := cache.Get(context.Background())
	if err != nil || secondFail.Passed || calls.Load() != 2 {
		t.Fatalf("expected failing report served from cache, calls=%d rep=%+v err=%v", calls.Load(), secondFail, err)
	}

	// Refresh always bypasses TTL and updates cache.
	passNext.Store(true)
	refreshed, err := cache.Refresh(context.Background())
	if err != nil || !refreshed.Passed || calls.Load() != 3 {
		t.Fatalf("expected Refresh bypass, calls=%d rep=%+v err=%v", calls.Load(), refreshed, err)
	}
}

func TestInvariantCacheStaleGetDoesNotOverwriteNewerRefresh(t *testing.T) {
	slowGetEntered := make(chan struct{})
	releaseSlowGet := make(chan struct{})

	var callNum atomic.Int32
	cache := newInvariantCache(context.Background(), 15*time.Second, func(ctx context.Context) (ledger.InvariantAuditReport, error) {
		if callNum.Add(1) == 1 {
			close(slowGetEntered)
			<-releaseSlowGet
			return ledger.InvariantAuditReport{Passed: true, TotalChecks: 6, DurationMS: 111}, nil
		}
		// Newer Refresh observes a violation.
		return ledger.InvariantAuditReport{Passed: false, TotalChecks: 6, DurationMS: 222}, nil
	})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = cache.Get(context.Background())
	}()

	<-slowGetEntered
	refreshed, err := cache.Refresh(context.Background())
	if err != nil || refreshed.Passed {
		t.Fatalf("expected Refresh violation report, got rep=%+v err=%v", refreshed, err)
	}

	close(releaseSlowGet)
	wg.Wait()

	cached, err := cache.Get(context.Background())
	if err != nil {
		t.Fatalf("cached Get failed: %v", err)
	}
	if cached.Passed || cached.DurationMS != 222 {
		t.Fatalf("stale GET overwrote newer Refresh violation: got %+v", cached)
	}
}

func TestInvariantCacheDoesNotCacheErrors(t *testing.T) {
	var calls atomic.Int32
	cache := newInvariantCache(context.Background(), 15*time.Second, func(ctx context.Context) (ledger.InvariantAuditReport, error) {
		if calls.Add(1) == 1 {
			return ledger.InvariantAuditReport{}, errors.New("boom")
		}
		return ledger.InvariantAuditReport{Passed: true, TotalChecks: 6}, nil
	})

	if _, err := cache.Get(context.Background()); err == nil {
		t.Fatal("expected initial error")
	}
	rep, err := cache.Get(context.Background())
	if err != nil || !rep.Passed || calls.Load() != 2 {
		t.Fatalf("expected retry after error without caching failure: rep=%+v err=%v calls=%d", rep, err, calls.Load())
	}
}
