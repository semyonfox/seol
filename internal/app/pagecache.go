package app

import (
	"context"
	"database/sql"
	"sync"
	"time"
)

const maxPageCacheEntries = 4096

type cachedPageMeta struct {
	status    string
	expiresAt time.Time
	hasExpiry bool
	version   int
}

func (m cachedPageMeta) isExpiredAt(now time.Time) bool {
	return m.hasExpiry && !now.Before(m.expiresAt)
}

type pageMetaCache struct {
	entries sync.Map
	mu      sync.Mutex
	size    int
	epoch   uint64
}

func (c *pageMetaCache) get(id string) (cachedPageMeta, bool) {
	v, ok := c.entries.Load(id)
	if !ok {
		return cachedPageMeta{}, false
	}
	return v.(cachedPageMeta), true
}

// fill is the only way in. A write that lands during read moves the epoch, so
// the row read before it is returned to this caller but never cached
func (c *pageMetaCache) fill(id string, read func() (cachedPageMeta, error)) (cachedPageMeta, error) {
	c.mu.Lock()
	epoch := c.epoch
	c.mu.Unlock()
	meta, err := read()
	if err != nil {
		return meta, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.epoch != epoch {
		return meta, nil
	}
	if _, loaded := c.entries.Swap(id, meta); !loaded {
		c.size++
		if c.size > maxPageCacheEntries {
			c.entries.Clear()
			c.size = 0
		}
	}
	return meta, nil
}

func (c *pageMetaCache) delete(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.epoch++
	if _, loaded := c.entries.LoadAndDelete(id); loaded {
		c.size--
	}
}

func (c *pageMetaCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.epoch++
	c.entries.Clear()
	c.size = 0
}

func (s *Server) lookupServedPage(ctx context.Context, id string) (cachedPageMeta, error) {
	if meta, ok := s.pageCache.get(id); ok {
		return meta, nil
	}
	return s.refreshServedPage(ctx, id)
}

func (s *Server) refreshServedPage(ctx context.Context, id string) (cachedPageMeta, error) {
	return s.pageCache.fill(id, func() (cachedPageMeta, error) {
		var meta cachedPageMeta
		var expires sql.NullString
		if err := s.servedPage.QueryRowContext(ctx, id).Scan(&meta.status, &expires, &meta.version); err != nil {
			return meta, err
		}
		if expires.Valid {
			if parsed, err := time.Parse(time.RFC3339, expires.String); err == nil {
				meta.expiresAt = parsed
				meta.hasExpiry = true
			}
		}
		return meta, nil
	})
}
