package stream

import (
	"context"
	"net/http"
	"time"
)

const downloadLimit = 256

// NewDownload shares one authenticated connection pool across the caller's
// disk workers. The caller owns scheduling, buffering, and concurrency limits.
func NewDownload(size int64, resolve func(context.Context) (string, http.Header, error)) *Stream {
	return NewWithTransport(size, resolve, mediaTransport(downloadLimit))
}

// Blocked returns the first terminal upstream failure. It remains available
// after Close, even when other requests only observed a cancellation.
func (s *Stream) Blocked() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.blocked
}

// ReadRange fills buf beginning at start without using the player's block
// cache. Concurrent callers must own distinct buffers. Discard buf on error.
func (s *Stream) ReadRange(ctx context.Context, start int64, buf []byte) error {
	if start < 0 || start > s.size || int64(len(buf)) > s.size-start {
		return errRange
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.blocked != nil || s.ctx.Err() != nil || len(buf) == 0 {
		err := s.blocked
		if err == nil {
			err = s.ctx.Err()
		}
		s.mu.Unlock()
		return err
	}
	s.active++
	s.mu.Unlock()

	// Closing the download also interrupts workers with independent contexts.
	req, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	err := s.fetchRange(req, &transfer{start: start, end: start + int64(len(buf)) - 1, dst: buf})
	stop()
	cancel()

	s.mu.Lock()
	s.active--
	switch err {
	case errBusy, errDenied, errPrecondition, errRenew, errRange, errUnavailable:
		if s.blocked == nil {
			s.blocked = err
		}
	}
	blocked := s.blocked
	if blocked != nil {
		s.lastError = blocked.Error()
	} else if err == nil {
		s.lastError = ""
	} else if err == errShortRead || err == errNetwork {
		s.lastError = err.Error()
	}
	s.mu.Unlock()
	if blocked != nil {
		s.cancel()
		return blocked
	}
	return err
}

// Ramp measures real download traffic only. The scheduler calls both methods
// from its own goroutine, using deltas of Stats.Bytes (including partial reads).
type Ramp struct {
	stage    int
	elapsed  time.Duration
	bytes    int64
	baseline float64
	poor     bool
	settled  bool
}

var downloadStages = [...]int{4, 8, 16, 32, 64, 96, 128, 160, 192, 224, downloadLimit}

func NewRamp() *Ramp { return &Ramp{} }

func (r *Ramp) Limit() int { return downloadStages[r.stage] }

// Sample treats the initial 4 and 8 workers as warm-up. Compare the 32-worker
// trial with the 16-worker baseline, then keep growing only on a measurable
// gain. Two weak windows revert the trial and end exploration.
func (r *Ramp) Sample(elapsed time.Duration, deltaBytes int64) {
	if elapsed <= 0 || deltaBytes < 0 || r.settled {
		return
	}
	r.elapsed += elapsed
	r.bytes += deltaBytes
	window := 4 * time.Second
	switch {
	case r.Limit() < 16:
		window = 2 * time.Second
	case r.Limit() >= 128:
		window = 6 * time.Second
	}
	if r.elapsed < window {
		return
	}
	rate := float64(r.bytes) / r.elapsed.Seconds()
	r.elapsed, r.bytes = 0, 0
	if r.Limit() <= 16 && rate == 0 {
		return
	}
	if r.Limit() >= 32 && rate < 1.08*r.baseline {
		if r.poor {
			r.stage--
			r.settled = true
		}
		r.poor = true
		return
	}
	r.poor = false
	if r.stage == len(downloadStages)-1 {
		r.settled = true
		return
	}
	r.baseline = rate
	r.stage++
}
