package app

import (
	"context"
	"database/sql"
	"sync"
	"sync/atomic"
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
	size    atomic.Int64
}

func (c *pageMetaCache) get(id string) (cachedPageMeta, bool) {
	v, ok := c.entries.Load(id)
	if !ok {
		return cachedPageMeta{}, false
	}
	return v.(cachedPageMeta), true
}

func (c *pageMetaCache) set(id string, meta cachedPageMeta) {
	if _, loaded := c.entries.Swap(id, meta); !loaded {
		if c.size.Add(1) > maxPageCacheEntries {
			c.clear()
		}
	}
}

func (c *pageMetaCache) delete(id string) {
	if _, loaded := c.entries.LoadAndDelete(id); loaded {
		c.size.Add(-1)
	}
}

func (c *pageMetaCache) clear() {
	c.entries.Clear()
	c.size.Store(0)
}

func (s *Server) lookupServedPage(ctx context.Context, id string) (cachedPageMeta, error) {
	if meta, ok := s.pageCache.get(id); ok {
		return meta, nil
	}
	return s.refreshServedPage(ctx, id)
}

func (s *Server) refreshServedPage(ctx context.Context, id string) (cachedPageMeta, error) {
	var meta cachedPageMeta
	var expires sql.NullString
	if err := s.servedPage.QueryRowContext(ctx, id).Scan(&meta.status, &expires, &meta.version); err != nil {
		s.pageCache.delete(id)
		return meta, err
	}
	if expires.Valid {
		if parsed, err := time.Parse(time.RFC3339, expires.String); err == nil {
			meta.expiresAt = parsed
			meta.hasExpiry = true
		}
	}
	s.pageCache.set(id, meta)
	return meta, nil
}
