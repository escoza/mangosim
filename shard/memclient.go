package shard

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// MemClient is an in-memory ObjectClient: the object-storage test double.
type MemClient struct {
	mu   sync.Mutex        // guards objs
	objs map[string][]byte // bucket + "\x00" + name
}

func (m *MemClient) PutObject(_ context.Context, bucket, name string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.objs == nil {
		m.objs = map[string][]byte{}
	}
	m.objs[bucket+"\x00"+name] = append([]byte(nil), data...)
	return nil
}

func (m *MemClient) GetObject(_ context.Context, bucket, name string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objs[bucket+"\x00"+name]
	if !ok {
		return nil, fmt.Errorf("%w: gs://%s/%s", ErrNotFound, bucket, name)
	}
	return append([]byte(nil), b...), nil
}

func (m *MemClient) ListObjects(_ context.Context, bucket, prefix string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for k := range m.objs {
		b, n, _ := strings.Cut(k, "\x00")
		if b == bucket && strings.HasPrefix(n, prefix) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (m *MemClient) DeleteObject(_ context.Context, bucket, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objs, bucket+"\x00"+name)
	return nil
}
