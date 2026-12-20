package limitstore

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/matty-v/kyber/pkg/subscriptionlimits"
)

var errNilReading = errors.New("storing subscription limits: reading is nil")

// MemoryStore is the in-memory Store used when Redis is not configured, and
// in tests. Readings do not survive a restart and are not shared across
// control-plane replicas. It applies the same TTL as the Redis store.
type MemoryStore struct {
	mu    sync.Mutex
	now   func() time.Time
	items map[string]memoryItem
}

type memoryItem struct {
	reading *subscriptionlimits.Reading
	expires time.Time
}

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return NewMemoryStoreWithClock(time.Now)
}

// NewMemoryStoreWithClock returns an empty MemoryStore that reads the time
// from now, so tests can move past the TTL.
func NewMemoryStoreWithClock(now func() time.Time) *MemoryStore {
	return &MemoryStore{now: now, items: make(map[string]memoryItem)}
}

// Put replaces the agent's reading and restarts its TTL.
func (m *MemoryStore) Put(_ context.Context, agentName string, reading *subscriptionlimits.Reading) error {
	if reading == nil {
		return errNilReading
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items[agentName] = memoryItem{reading: reading.Clone(), expires: m.now().Add(TTL)}
	return nil
}

// Get returns a copy of the agent's reading, or nil when absent or expired.
func (m *MemoryStore) Get(_ context.Context, agentName string) (*subscriptionlimits.Reading, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.getLocked(agentName), nil
}

// GetMany returns copies of the readings that exist for agentNames.
func (m *MemoryStore) GetMany(_ context.Context, agentNames []string) (map[string]*subscriptionlimits.Reading, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]*subscriptionlimits.Reading, len(agentNames))
	for _, name := range agentNames {
		if reading := m.getLocked(name); reading != nil {
			out[name] = reading
		}
	}
	return out, nil
}

// Delete removes the agent's reading. A missing reading is a no-op.
func (m *MemoryStore) Delete(_ context.Context, agentName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, agentName)
	return nil
}

func (m *MemoryStore) getLocked(agentName string) *subscriptionlimits.Reading {
	item, ok := m.items[agentName]
	if !ok {
		return nil
	}
	if !m.now().Before(item.expires) {
		delete(m.items, agentName)
		return nil
	}
	return item.reading.Clone()
}
