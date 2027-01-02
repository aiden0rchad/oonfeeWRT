package integrations

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// SNMPInterval is how often each enabled target is read.
const SNMPInterval = 60 * time.Second

// SNMPTarget is a saved target as the poller needs it. Revision moves on
// every change, so a reading of the previous address or community is never
// shown for the new one.
type SNMPTarget struct {
	ID       int64
	Revision int64
	Config   SNMPConfig
}

// SNMPStatus is what the poller last did for one target. Reading is the last
// good one and is kept through failures: Error and AttemptedAt say it is old.
type SNMPStatus struct {
	AttemptedAt int64
	Error       string
	Reading     *SNMPReading
}

// SNMPPoller reads the owner's SNMP targets on a fixed interval. It has no
// Fleet reference, so it cannot make a router call, and its reader has no way
// to write to a device.
type SNMPPoller struct {
	// Load returns the enabled targets.
	Load func(context.Context) ([]SNMPTarget, error)
	Read func(context.Context, SNMPConfig) (*SNMPReading, error)
	Log  *slog.Logger
	// Interval defaults to SNMPInterval.
	Interval time.Duration

	mu     sync.Mutex
	states map[int64]snmpState
	wake   chan struct{}
	cancel context.CancelFunc
}

type snmpState struct {
	revision int64
	status   SNMPStatus
}

// Status is the state of one target at revision; ok is false before its first
// attempt. A shown reading is never changed afterwards.
func (p *SNMPPoller) Status(id, revision int64) (SNMPStatus, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	state, ok := p.states[id]
	if !ok || state.revision != revision {
		return SNMPStatus{}, false
	}
	return state.status, true
}

// Interrupt stops a read in progress and starts a new round at once. Call it
// after a change to the targets has committed.
func (p *SNMPPoller) Interrupt() {
	wake := p.wakeChan()
	p.mu.Lock()
	if p.cancel != nil {
		p.cancel()
	}
	p.mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (p *SNMPPoller) wakeChan() chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.wake == nil {
		p.wake = make(chan struct{}, 1)
	}
	return p.wake
}

// Run polls until ctx ends.
func (p *SNMPPoller) Run(ctx context.Context) {
	wake := p.wakeChan()
	interval := p.Interval
	if interval <= 0 {
		interval = SNMPInterval
	}
	for ctx.Err() == nil {
		started := time.Now()
		p.round(ctx)
		timer := time.NewTimer(max(interval-time.Since(started), time.Second))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// PollOnce reads every target once and waits for it.
func (p *SNMPPoller) PollOnce(ctx context.Context) { p.round(ctx) }

// round reads every target once, at most four at a time.
func (p *SNMPPoller) round(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	p.mu.Lock()
	p.cancel = cancel
	p.mu.Unlock()
	log := p.Log
	if log == nil {
		log = slog.Default()
	}
	targets, err := p.Load(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Error("could not read the SNMP targets", "err", err)
		}
		return
	}
	p.forget(targets)
	slots := make(chan struct{}, 4)
	var done sync.WaitGroup
	for _, target := range targets {
		done.Add(1)
		go func() {
			defer done.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			p.poll(ctx, log, target)
		}()
	}
	done.Wait()
}

func (p *SNMPPoller) poll(ctx context.Context, log *slog.Logger, target SNMPTarget) {
	if ctx.Err() != nil {
		return
	}
	attempted := time.Now().UnixMilli()
	reading, err := p.Read(ctx, target.Config)
	if ctx.Err() != nil {
		return // Interrupted: neither a reading nor a failure of the device.
	}
	previous, known := p.Status(target.ID, target.Revision)
	next := SNMPStatus{AttemptedAt: attempted, Reading: previous.Reading}
	if err != nil {
		next.Error = err.Error()
		if !known || previous.Error == "" {
			log.Warn("an SNMP target could not be read", "target_id", target.ID, "err", err)
		}
	} else {
		addSNMPRates(reading, previous.Reading)
		next.Reading = reading
		if previous.Error != "" {
			log.Info("an SNMP target answers again", "target_id", target.ID)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.states == nil {
		p.states = map[int64]snmpState{}
	}
	p.states[target.ID] = snmpState{revision: target.Revision, status: next}
}

// forget drops the state of targets that are gone or turned off.
func (p *SNMPPoller) forget(targets []SNMPTarget) {
	keep := map[int64]bool{}
	for _, target := range targets {
		keep[target.ID] = true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for id := range p.states {
		if !keep[id] {
			delete(p.states, id)
		}
	}
}
