package integrations

import (
	"sort"

	"github.com/sorins/go-speckit/internal/agents"
)

// This file provides the runtime instance registry that mirrors the Python
// package's INTEGRATION_REGISTRY (integrations/__init__.py). In Python each
// per-agent integration is a subclass instance registered by key. In Go the
// static metadata already lives in internal/agents; here we map a key to a
// constructor that returns the concrete Integration behavior.
//
// Per-agent override files (claude.go, copilot.go, …) register themselves in
// their own init() via RegisterOverride, so no shared file is contended when
// many are added in parallel. Integrations without behavior overrides (the
// pure-config agents) need no file — For() falls back to NewFromMeta.

// overrideCtor builds an Integration for a given registry meta.
type overrideCtor func(meta *agents.IntegrationMeta) Integration

// overrides maps integration key → constructor for agents that override base
// behavior. Populated by per-agent init() functions.
var overrides = map[string]overrideCtor{}

// RegisterOverride records a per-agent constructor. Panics on a duplicate key
// to surface accidental double registration at startup (mirrors the Python
// registry's KeyError on duplicate keys).
func RegisterOverride(key string, ctor overrideCtor) {
	if _, dup := overrides[key]; dup {
		panic("integrations: duplicate override registration for key " + key)
	}
	overrides[key] = ctor
}

// For returns the Integration for key, or nil if key is not a known
// integration. Uses a per-agent override when registered, else the format base
// selected from the registry metadata (NewFromMeta). Mirrors
// integrations.get_integration.
func For(key string) Integration {
	meta := agents.Get(key)
	if meta == nil {
		return nil
	}
	if ctor, ok := overrides[key]; ok {
		return ctor(meta)
	}
	return NewFromMeta(meta)
}

// All returns an Integration for every registered integration, in registry
// (registration) order. Mirrors iterating INTEGRATION_REGISTRY.
func All() []Integration {
	metas := agents.Registry()
	out := make([]Integration, 0, len(metas))
	for i := range metas {
		out = append(out, For(metas[i].Key))
	}
	return out
}

// Keys returns all integration keys in sorted order.
func Keys() []string {
	metas := agents.Registry()
	keys := make([]string, 0, len(metas))
	for i := range metas {
		keys = append(keys, metas[i].Key)
	}
	sort.Strings(keys)
	return keys
}
