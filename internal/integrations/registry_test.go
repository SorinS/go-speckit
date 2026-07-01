package integrations

import (
	"testing"

	"github.com/sorins/go-speckit/internal/agents"
)

// TestForResolvesEveryAgent asserts that the instance registry resolves every
// agent in the static metadata registry: For(key) returns a non-nil
// Integration whose Meta().Key matches the requested key.
func TestForResolvesEveryAgent(t *testing.T) {
	metas := agents.Registry()
	if len(metas) == 0 {
		t.Fatal("agents.Registry() is empty")
	}
	for i := range metas {
		key := metas[i].Key
		got := For(key)
		if got == nil {
			t.Errorf("For(%q) returned nil", key)
			continue
		}
		if m := got.Meta(); m == nil {
			t.Errorf("For(%q).Meta() returned nil", key)
		} else if m.Key != key {
			t.Errorf("For(%q).Meta().Key = %q, want %q", key, m.Key, key)
		}
	}
}

// TestAllMatchesRegistryLength asserts All() yields one Integration per
// registered agent.
func TestAllMatchesRegistryLength(t *testing.T) {
	if got, want := len(All()), len(agents.Registry()); got != want {
		t.Errorf("len(All()) = %d, want %d", got, want)
	}
}
