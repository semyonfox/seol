package app

import (
	"context"
	"database/sql"
	"sync"
	"sync/atomic"
)

const maxPageCacheEntries = 4096

type cachedPageMeta struct {
	status  string
	expires sql.NullString
	version int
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
	if err := s.servedPage.QueryRowContext(ctx, id).Scan(&meta.status, &meta.expires, &meta.version); err != nil {
		s.pageCache.delete(id)
		return meta, err
	}
	s.pageCache.set(id, meta)
	return meta, nil
}
