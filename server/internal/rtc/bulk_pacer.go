package rtc

import (
	"context"
	"sync"
	"time"
)

// A peer shares one schedule across its downloads. Only the first waiter
// runs a timer. No stream or transport locks are held while waiting.
type bulkPacer struct {
	turn                               chan struct{}
	mu                                 sync.Mutex
	resume                             chan struct{}
	lastGrant, pressureUntil, rpcUntil time.Time
}

func newBulkPacer() *bulkPacer { return &bulkPacer{turn: make(chan struct{}, 1)} }

func (p *bulkPacer) pause(value bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if value && p.resume == nil {
		p.resume = make(chan struct{})
	} else if !value && p.resume != nil {
		close(p.resume)
		p.resume = nil
	}
}

func (p *bulkPacer) sample(buffered uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if buffered >= 256<<10 || (buffered > 64<<10 && now.Before(p.pressureUntil)) {
		if p.spacing(now) == 0 {
			p.lastGrant = now
		}
		p.pressureUntil = now.Add(1500 * time.Millisecond)
	} else if buffered <= 64<<10 && now.Before(p.pressureUntil) {
		p.pressureUntil = now
	}
}

func (p *bulkPacer) interactiveNow() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Now().Before(p.rpcUntil)
}

func (p *bulkPacer) interactive() {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if p.spacing(now) == 0 {
		p.lastGrant = now
	}
	p.rpcUntil = now.Add(200 * time.Millisecond)
}

// Mirror the upload schedule in bulkPacer.ts. Even sustained pressure
// permits one chunk every 64ms, and stale samples expire on their own.
func (p *bulkPacer) spacing(now time.Time) time.Duration {
	decay := func(until time.Time, ms int) int {
		steps := max(0, now.Sub(until)/(250*time.Millisecond))
		if steps >= 5 {
			return 0
		}
		return ms >> steps
	}
	return time.Duration(max(decay(p.pressureUntil, 64), decay(p.rpcUntil, 32))) * time.Millisecond
}

func (p *bulkPacer) wait(ctx context.Context) error {
	select {
	case p.turn <- struct{}{}:
		defer func() { <-p.turn }()
	case <-ctx.Done():
		return ctx.Err()
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		p.mu.Lock()
		now := time.Now()
		resume := p.resume
		delay := p.lastGrant.Add(p.spacing(now)).Sub(now)
		if resume == nil && delay <= 0 {
			p.lastGrant = now
			p.mu.Unlock()
			return nil
		}
		p.mu.Unlock()
		if resume != nil {
			select {
			case <-resume:
			case <-ctx.Done():
				return ctx.Err()
			}
		} else {
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}
