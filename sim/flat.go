package sim

import (
	"context"
	"fmt"
	"strings"

	"go.escoza.com/mangosim/shard"
)

// flat is a shard.Backend that drops the "<target>/<image>/<shard-id>/" prefix
// the shard runner puts on every key, so a local sweep lands in
// mangosim-out/<name>/{summary.jsonl,shard.json,fail/<seed>/...}. A scenario has
// one such directory (sweep clears it first), so nothing is ambiguous.
type flat struct {
	// inner is the wrapped shard.Backend; it sees keys with the runner's "<target>/<image>/<shard-id>/" prefix stripped.
	inner shard.Backend
}

// strip removes the first three path elements of key.
func strip(key string) string {
	parts := strings.SplitN(key, "/", 4)
	if len(parts) < 4 {
		return ""
	}
	return parts[3]
}

func prefix3(key string) string {
	parts := strings.SplitN(key, "/", 4)
	if len(parts) < 4 {
		return key
	}
	return strings.Join(parts[:3], "/") + "/"
}

func (f flat) Put(ctx context.Context, key string, data []byte) error {
	if strip(key) == "" {
		return fmt.Errorf("sim: unexpected shard key %q", key)
	}
	return f.inner.Put(ctx, strip(key), data)
}

func (f flat) Get(ctx context.Context, key string) ([]byte, error) {
	return f.inner.Get(ctx, strip(key))
}

// List returns keys in the runner's namespace (the original prefix restored).
func (f flat) List(ctx context.Context, prefix string) ([]string, error) {
	keys, err := f.inner.List(ctx, strip(prefix))
	for i, k := range keys {
		keys[i] = prefix3(prefix) + k
	}
	return keys, err
}

// DeletePrefix is a no-op for the shard's own prefix: sweep has already
// cleared the scenario directory.
func (f flat) DeletePrefix(ctx context.Context, prefix string) error {
	if p := strip(prefix); p != "" {
		return f.inner.DeletePrefix(ctx, p)
	}
	return nil
}

func (f flat) String() string { return f.inner.String() }
