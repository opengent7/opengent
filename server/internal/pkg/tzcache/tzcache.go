package tzcache

import (
	"strings"
	"sync"
	"time"
)

const (
	defaultMaxValid   = 1024
	defaultMaxInvalid = 256
	defaultMaxKeyLen  = 128
)

type boundedCache[V any] struct {
	entries map[string]V
	order   []string
	head    int
	limit   int
}

func (b *boundedCache[V]) put(key string, val V) {
	if b.limit <= 0 {
		return
	}
	if _, exists := b.entries[key]; exists {
		b.entries[key] = val
		return
	}
	if b.entries == nil {
		b.entries = make(map[string]V)
	}
	if len(b.entries) >= b.limit {
		evict := b.order[b.head]
		delete(b.entries, evict)
		b.order[b.head] = key
		b.head = (b.head + 1) % b.limit
	} else {
		b.order = append(b.order, key)
	}
	b.entries[key] = val
}

type cache struct {
	validMu   sync.RWMutex
	valid     boundedCache[*time.Location]
	invalidMu sync.RWMutex
	invalid   boundedCache[error]
	maxKeyLen int
	load      func(string) (*time.Location, error)
}

func newCache(maxValid, maxInvalid, maxKeyLen int, load func(string) (*time.Location, error)) *cache {
	if load == nil {
		load = time.LoadLocation
	}
	return &cache{
		valid:     boundedCache[*time.Location]{limit: maxValid},
		invalid:   boundedCache[error]{limit: maxInvalid},
		maxKeyLen: maxKeyLen,
		load:      load,
	}
}

var defaultCache = newCache(defaultMaxValid, defaultMaxInvalid, defaultMaxKeyLen, time.LoadLocation)

func Load(name string) (*time.Location, error) {
	return defaultCache.Load(name)
}

func (c *cache) Load(name string) (*time.Location, error) {
	if name == "" || name == "UTC" {
		return time.UTC, nil
	}
	if name == "Local" {
		return c.load("Local")
	}
	if len(name) > c.maxKeyLen {
		return c.load(name)
	}

	c.validMu.RLock()
	if loc, ok := c.valid.entries[name]; ok {
		c.validMu.RUnlock()
		return loc, nil
	}
	c.validMu.RUnlock()

	c.invalidMu.RLock()
	if err, ok := c.invalid.entries[name]; ok {
		c.invalidMu.RUnlock()
		return nil, err
	}
	c.invalidMu.RUnlock()

	key := strings.Clone(name)
	loc, err := c.load(key)
	if err == nil {
		c.validMu.Lock()
		if existing, ok := c.valid.entries[key]; ok {
			c.validMu.Unlock()
			return existing, nil
		}
		c.valid.put(key, loc)
		c.validMu.Unlock()
		return loc, nil
	}

	c.invalidMu.Lock()
	if existing, ok := c.invalid.entries[key]; ok {
		c.invalidMu.Unlock()
		return nil, existing
	}
	c.invalid.put(key, err)
	c.invalidMu.Unlock()
	return nil, err
}
