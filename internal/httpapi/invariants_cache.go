package httpapi

import (
	"context"
	"sync"
	"time"

	"github.com/NachoEstevo/clearline/internal/ledger"
)

type inflightAudit struct {
	done   chan struct{}
	epoch  uint64
	report ledger.InvariantAuditReport
	err    error
}

// invariantCache caches the latest completed REPEATABLE READ invariant snapshot
// for a short TTL and coalesces concurrent GET misses onto one SQL audit so
// dashboard polling never stamps out repeated full-ledger scans. Cache updates are
// monotonically ordered by audit generation (epoch) so slower GET audits can
// never overwrite a newer Refresh result.
type invariantCache struct {
	mu          sync.Mutex
	ttl         time.Duration
	now         func() time.Time
	baseCtx     context.Context
	verify      func(context.Context) (ledger.InvariantAuditReport, error)
	epoch       uint64
	cachedEpoch uint64
	cached      ledger.InvariantAuditReport
	hasValue    bool
	cachedAt    time.Time
	inflight    *inflightAudit
}

func newInvariantCache(
	baseCtx context.Context,
	ttl time.Duration,
	verify func(context.Context) (ledger.InvariantAuditReport, error),
) *invariantCache {
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	return &invariantCache{
		ttl:     ttl,
		now:     time.Now,
		baseCtx: baseCtx,
		verify:  verify,
	}
}

func (c *invariantCache) Get(ctx context.Context) (ledger.InvariantAuditReport, error) {
	c.mu.Lock()
	if c.hasValue && c.now().Sub(c.cachedAt) < c.ttl {
		rep := c.cached
		c.mu.Unlock()
		return rep, nil
	}

	if c.inflight != nil {
		call := c.inflight
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.report, call.err
		case <-ctx.Done():
			return ledger.InvariantAuditReport{}, ctx.Err()
		}
	}

	c.epoch++
	myEpoch := c.epoch
	call := &inflightAudit{done: make(chan struct{}), epoch: myEpoch}
	c.inflight = call
	c.mu.Unlock()

	go func() {
		auditCtx, cancel := context.WithTimeout(c.baseCtx, 15*time.Second)
		defer cancel()

		rep, err := c.verify(auditCtx)

		c.mu.Lock()
		if err == nil && myEpoch >= c.cachedEpoch {
			c.cached = rep
			c.cachedAt = c.now()
			c.cachedEpoch = myEpoch
			c.hasValue = true
		}
		call.report = rep
		call.err = err
		if c.inflight == call {
			c.inflight = nil
		}
		close(call.done)
		c.mu.Unlock()
	}()

	select {
	case <-call.done:
		return call.report, call.err
	case <-ctx.Done():
		return ledger.InvariantAuditReport{}, ctx.Err()
	}
}

// Refresh executes a fresh audit unconditionally (used by POST /v1/invariants/verify)
// and publishes it to the cache only if no newer generation has already committed.
func (c *invariantCache) Refresh(ctx context.Context) (ledger.InvariantAuditReport, error) {
	c.mu.Lock()
	c.epoch++
	myEpoch := c.epoch
	c.mu.Unlock()

	rep, err := c.verify(ctx)
	if err != nil {
		return ledger.InvariantAuditReport{}, err
	}

	c.mu.Lock()
	if myEpoch >= c.cachedEpoch {
		c.cached = rep
		c.cachedAt = c.now()
		c.cachedEpoch = myEpoch
		c.hasValue = true
	}
	c.mu.Unlock()
	return rep, nil
}
