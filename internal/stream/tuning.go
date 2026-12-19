package stream

import "time"

// SetMode changes how future ranges are scheduled, keeping all completed
// blocks and in-flight transfers. Unknown modes leave the stream unchanged.
func (s *Stream) SetMode(mode string) {
	if mode != "auto" && mode != "short" && mode != "steady" && mode != "pipeline" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if mode == s.mode {
		return
	}
	s.mode = mode
	s.limit, s.span = parallel, probeBlocks*chunkSize
	if mode == "steady" {
		s.span = 128 << 10
		if !s.frozen {
			s.limit = 8
		}
	}
	close(s.changed)
	s.changed = make(chan struct{})
	s.schedule()
}

type tuning struct {
	mode           string
	changed        <-chan struct{}
	span           int64
	limit          int
	started, since time.Time
	bytes          int64
	previousRate   float64
	previousLimit  int
	stagnant       int
	ceiling        int
	phaseBytes     int64
	phaseStart     time.Time
	phaseDelivered int64
}

func (s *Stream) profile() *tuning {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	ceiling := maxParallel
	if s.mode == "pipeline" {
		ceiling = pipelineLimit
	}
	return &tuning{mode: s.mode, changed: s.changed, span: s.span, limit: s.limit,
		started: now, since: now, bytes: s.bytes.Load(), phaseStart: now, phaseBytes: s.bytes.Load(), ceiling: ceiling}
}

func (p *tuning) apply(s *Stream) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.changed != s.changed {
		return
	}
	if s.frozen {
		p.limit = parallel
	}
	s.span, s.limit = p.span, p.limit
	s.schedule()
}

// A fast opening probe can coalesce sequential reads immediately. A cache
// hit alone is not evidence that the network is fast.
func (p *tuning) onProbe(s *Stream) {
	if (p.mode == "auto" || p.mode == "pipeline") && time.Since(p.started) < 250*time.Millisecond && s.bytes.Load()-p.bytes >= probeBlocks*chunkSize {
		p.span = rangeBlocks * chunkSize
		p.apply(s)
	}
}

func (p *tuning) sample(s *Stream, delivered int64) {
	now, total := time.Now(), s.bytes.Load()
	rate := float64(total-p.bytes) / now.Sub(p.since).Seconds()
	p.since, p.bytes = now, total
	if delivered < probeBlocks*chunkSize || rate <= 0 {
		return
	}
	if p.mode == "steady" {
		p.apply(s)
		return
	}
	target := s.targetRate.Load()
	if target <= 0 {
		target = 1 << 20
	}
	if p.mode == "pipeline" {
		p.grow(s, float64(target), delivered)
		return
	}
	if p.mode == "auto" {
		// Avoid holding up the head of the playback queue for many seconds
		// on networks where bandwidth is shared across all connections.
		perLane := rate / float64(p.limit)
		switch {
		case perLane >= 192<<10:
			p.span = rangeBlocks * chunkSize
		case perLane >= 80<<10:
			p.span = 128 << 10
		default:
			p.span = probeBlocks * chunkSize
		}
	}
	// Check the marginal gain of the last increase before expanding again.
	// Two poor samples roll it back and bound this playback window there.
	if rate < float64(target) && p.limit > p.previousLimit && p.previousRate > 0 && rate < p.previousRate*1.12 {
		p.stagnant++
		if p.stagnant >= 2 {
			p.limit = p.previousLimit
			p.ceiling = p.limit
			p.previousRate = 0
		}
	} else if rate < float64(target) && p.limit < p.ceiling {
		p.previousLimit, p.previousRate = p.limit, rate
		p.stagnant = 0
		p.limit = min(p.ceiling, p.limit*2)
	}
	p.apply(s)
}

// Grow in stages while the player needs more data. After the initial probes
// compare longer intervals to avoid mistaking an out-of-order burst for a gain.
// p.bytes counts network data while delivered counts this reader's writes.
func (p *tuning) grow(s *Stream, target float64, delivered int64) {
	elapsed := p.since.Sub(p.phaseStart)
	// A few small probes establish a baseline before trying a wider window.
	if p.limit >= 16 && elapsed < 6*time.Second {
		return
	}
	if elapsed <= 0 || delivered <= p.phaseDelivered {
		return
	}
	received := float64(p.bytes-p.phaseBytes) / elapsed.Seconds()
	useful := float64(delivered-p.phaseDelivered) / elapsed.Seconds()
	p.phaseStart, p.phaseBytes, p.phaseDelivered = p.since, p.bytes, delivered

	// On a slow link, avoid waiting for an entire long range before the
	// next gap can be filled. On a fast link, amortize per-request latency.
	switch {
	case received >= 4<<20 && p.limit <= 16:
		p.span = rangeBlocks * chunkSize
	case received >= 900_000 || (received >= 400_000 && p.limit <= 16):
		p.span = 128 << 10
	default:
		p.span = probeBlocks * chunkSize
	}
	switch {
	case received >= target:
		// Keep the current worker count when we have enough headroom.
		p.previousRate = 0
	case p.previousRate > 0 && received < 1.10*p.previousRate:
		// More connections didn't help. Don't repeat this probe on a
		// saturated shared link while the player keeps reading this range.
		p.limit = p.previousLimit
		p.ceiling = p.limit
		p.previousRate = 0
	case p.limit < p.ceiling && useful >= received*0.35:
		if p.limit >= 16 {
			p.previousLimit, p.previousRate = p.limit, received
		}
		p.limit = min(p.ceiling, p.limit*2)
	}
	p.apply(s)
}
