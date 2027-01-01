package main

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Rate is the old JetLink ceiling. The higher ceiling requires an explicit,
// healthy USB-only report on every poll. Parked copies keep their existing path.
const defaultTransferRate = 10
const maxTransferRate = 20

type driveState struct {
	moving, transfer bool
	rtt              time.Duration
}

func mode(ctx context.Context, drive bool) (bool, error) {
	v, e := checkDrive(ctx, drive)
	return v.moving, e
}

type ratePolicy struct {
	limit, cap, streak int
	adaptive           bool
}

func policy(a Settings, v driveState) ratePolicy {
	if !v.moving {
		return ratePolicy{}
	}
	if !v.transfer {
		return ratePolicy{limit: a.Rate, cap: a.Rate}
	}
	r := ratePolicy{limit: a.TransferRate, cap: a.TransferRate, adaptive: !a.FixedTransfer}
	if r.adaptive {
		r.limit = min(5, r.cap)
	}
	return r
}

// Use delivery over the last interval (including time blocked on writes), and
// latency of a health poll. A failed poll stops the transfer in the caller.
func (p *ratePolicy) observe(rtt time.Duration, delivered float64) {
	if !p.adaptive {
		return
	}
	switch {
	case rtt >= 250*time.Millisecond || delivered < float64(p.limit)*.55:
		p.streak = 0
		p.limit = max(1, p.limit/2)
	case rtt > 150*time.Millisecond || delivered < float64(p.limit)*.80:
		p.streak = 0
	default:
		p.streak++
		if p.streak >= 3 {
			p.limit = min(p.cap, p.limit+1)
			p.streak = 0
		}
	}
}

type speedStatus struct {
	Mode           string
	Limit, Ceiling int
	Adaptive       bool
	RTTms          int64
}
type rateManager struct {
	sync.Mutex
	id     string
	p      ratePolicy
	status speedStatus
	last   time.Time
}

var rates rateManager

func (m *rateManager) start(a Settings, v driveState) int {
	m.Lock()
	defer m.Unlock()
	mode := "停妥"
	if v.moving {
		mode = "JetLink"
		if v.transfer {
			mode = "純傳輸"
		}
	}
	desired := policy(a, v)
	if a.ID != m.id || m.status.Mode != mode || m.p.cap != desired.cap || m.p.adaptive != desired.adaptive || time.Since(m.last) > 30*time.Second {
		m.p = desired
	}
	m.id = a.ID
	if m.p.adaptive && v.rtt >= 250*time.Millisecond {
		m.p.observe(v.rtt, 0)
	}
	m.last = time.Now()
	m.status = speedStatus{mode, m.p.limit, m.p.cap, m.p.adaptive, v.rtt.Milliseconds()}
	return m.p.limit
}
func (m *rateManager) update(v driveState, delivery float64) int {
	m.Lock()
	defer m.Unlock()
	m.p.observe(v.rtt, delivery)
	m.status.RTTms = v.rtt.Milliseconds()
	m.status.Limit = m.p.limit
	m.last = time.Now()
	return m.p.limit
}
func (m *rateManager) reset() {
	m.Lock()
	defer m.Unlock()
	m.id = ""
	m.status = speedStatus{}
}
func (m *rateManager) read(id string) speedStatus {
	m.Lock()
	defer m.Unlock()
	if id != m.id || time.Since(m.last) > 30*time.Second {
		return speedStatus{}
	}
	return m.status
}

// Pace cumulative bytes, resetting the time base on rate changes and on a slow
// source. This prevents a faster burst after the storage device has stalled.
type pacing struct{ next time.Time }

func (p *pacing) wait(c context.Context, n, mbps int) error {
	if mbps <= 0 {
		return fmt.Errorf("限速無效")
	}
	now := time.Now()
	if p.next.IsZero() || p.next.Before(now.Add(-25*time.Millisecond)) {
		p.next = now
	}
	p.next = p.next.Add(time.Duration(n) * time.Second / (time.Duration(mbps) * 1000000))
	delay := time.Until(p.next)
	if delay <= 0 {
		return c.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-c.Done():
		return c.Err()
	case <-timer.C:
		return nil
	}
}
