//go:build integration

package sandbox

import "maps"

func (r *Router) ReplaceFixtureDriver(name string, driver Driver) {
	registry := r.registry.Load()
	entry, ok := registry.Lookup(name)
	if !ok || driver == nil {
		panic("invalid sandbox fixture for " + name)
	}
	entries := maps.Clone(registry.entries)
	entry.Driver = driver
	entries[name] = entry
	r.registry.Store(&Registry{entries: entries})
}
