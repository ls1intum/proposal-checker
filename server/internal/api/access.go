package api

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/ls1intum/proposal-checker/server/internal/db"
	"github.com/ls1intum/proposal-checker/server/internal/llm"
)

// ProviderAccess caches role_provider_config (port of provider-access.ts):
// 5-minute cache, 10-second backoff after a DB error, stale cache when the DB
// fails, closed (unavailable) on a cold start without DB.
type ProviderAccess struct {
	db         *db.DB
	mu         sync.Mutex
	data       map[string][]string
	expires    time.Time
	status     string
	version    int
	retryAfter time.Time
}

// NewProviderAccess creates the cache.
func NewProviderAccess(d *db.DB) *ProviderAccess { return &ProviderAccess{db: d} }

func (p *ProviderAccess) load(ctx context.Context) (map[string][]string, string) {
	p.mu.Lock()
	now := time.Now()
	if p.data != nil && p.expires.After(now) {
		d, st := p.data, p.status
		p.mu.Unlock()
		return d, st
	}
	if p.retryAfter.After(now) {
		d := p.data
		p.mu.Unlock()
		if d != nil {
			return d, "stale-cache"
		}
		return map[string][]string{}, "unavailable"
	}
	before := p.version
	p.mu.Unlock()

	rows, err := p.db.GetRoleProviderConfig(ctx)
	if err == nil && len(rows) == 0 {
		err = errors.New("DB returned empty role config")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		slog.Error("failed to load provider config", "error", err)
		p.retryAfter = now.Add(10 * time.Second)
		if p.data != nil {
			return p.data, "stale-cache"
		}
		return map[string][]string{}, "unavailable"
	}
	m := map[string][]string{}
	for _, r := range rows {
		// Drop retired providers (Morpheus) that an older version may have stored,
		// so they are neither offered nor sent back by the role editor.
		kept := []string{}
		for _, p := range r.Providers {
			if llm.IsProvider(p) {
				kept = append(kept, p)
			}
		}
		m[r.Role] = kept
	}
	if p.version == before {
		p.data, p.expires, p.status = m, now.Add(5*time.Minute), "db"
	}
	p.retryAfter = time.Time{}
	return m, "db"
}

// Invalidate forces the next read to hit the DB.
func (p *ProviderAccess) Invalidate() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.version++
	p.expires = time.Time{}
	p.retryAfter = time.Time{}
}

// Allowed returns the providers of a role and the cache status.
func (p *ProviderAccess) Allowed(ctx context.Context, role string) ([]string, string) {
	m, st := p.load(ctx)
	return m[role], st
}

// CanUse reports whether a role may use a provider.
func (p *ProviderAccess) CanUse(ctx context.Context, role, provider string) (bool, string) {
	list, st := p.Allowed(ctx, role)
	for _, x := range list {
		if x == provider {
			return true, st
		}
	}
	return false, st
}
