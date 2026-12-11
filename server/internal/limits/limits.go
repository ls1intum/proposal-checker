// Package limits holds the in-memory sliding-window limiters (port of
// src/lib/rate-limiter.ts and src/lib/share-rate-limiter.ts).
package limits

import (
	"fmt"
	"math"
	"sync"
	"time"
)

// Sliding is a per-key sliding-window limiter.
type Sliding struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	keys   map[string][]time.Time
	now    func() time.Time
}

// NewSliding creates a limiter that allows max events per window and key.
func NewSliding(max int, window time.Duration) *Sliding {
	return &Sliding{max: max, window: window, keys: map[string][]time.Time{}, now: time.Now}
}

// Allow records an attempt if allowed. retryAfter is in whole seconds (ceil).
func (l *Sliding) Allow(key string) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	start := now.Add(-l.window)
	ts := l.keys[key][:0:0]
	for _, t := range l.keys[key] {
		if t.After(start) {
			ts = append(ts, t)
		}
	}
	if len(ts) >= l.max {
		l.keys[key] = ts
		retry := int(math.Ceil(float64(ts[0].Add(l.window).Sub(now).Milliseconds()) / 1000))
		return false, retry
	}
	l.keys[key] = append(ts, now)
	return true, 0
}

// Cleanup drops keys without recent attempts.
func (l *Sliding) Cleanup() {
	l.mu.Lock()
	defer l.mu.Unlock()
	start := l.now().Add(-l.window)
	for k, ts := range l.keys {
		keep := ts[:0:0]
		for _, t := range ts {
			if t.After(start) {
				keep = append(keep, t)
			}
		}
		if len(keep) == 0 {
			delete(l.keys, k)
		} else {
			l.keys[k] = keep
		}
	}
}

// Window returns the configured window.
func (l *Sliding) Window() time.Duration { return l.window }

// Max returns the configured maximum.
func (l *Sliding) Max() int { return l.max }

// FormatWindow formats a window like the former formatWindow.
func FormatWindow(d time.Duration) string {
	minutes := int(math.Max(1, math.Ceil(float64(d.Milliseconds())/60000)))
	if minutes >= 60 && minutes%60 == 0 {
		h := minutes / 60
		if h > 1 {
			return fmt.Sprintf("%d hours", h)
		}
		return "1 hour"
	}
	if minutes > 1 {
		return fmt.Sprintf("%d minutes", minutes)
	}
	return "1 minute"
}
