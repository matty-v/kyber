// Package limitstore keeps the most recent subscription-limits reading per
// agent (MAT-237) so GET /api/v1/usage/limits can answer without reaching
// into agent pods. It holds the latest reading only, never history.
//
// It is deliberately separate from pkg/tokenstore, whose contract is a
// five-minute live snapshot: a reading here must outlive a weekly window.
package limitstore

import (
	"context"
	"time"

	"github.com/matty-v/kyber/pkg/subscriptionlimits"
)

// TTL is how long a reading is kept without being replaced: one weekly
// window plus a day, so the last reading of an idle or stopped agent is still
// there when its weekly limit resets.
const TTL = 8 * 24 * time.Hour

// Store is the storage interface for per-agent readings. agentName is always
// the server-trusted agent name (from the pod token on write, from the Agent
// list on read), never a value taken from a request body.
type Store interface {
	// Put replaces the agent's reading and restarts its TTL.
	Put(ctx context.Context, agentName string, reading *subscriptionlimits.Reading) error

	// Get returns the agent's reading, or (nil, nil) when absent or expired.
	// Errors are reserved for storage failures.
	Get(ctx context.Context, agentName string) (*subscriptionlimits.Reading, error)

	// GetMany returns the readings that exist for agentNames, keyed by agent
	// name. Agents with no reading are simply missing from the map.
	GetMany(ctx context.Context, agentNames []string) (map[string]*subscriptionlimits.Reading, error)

	// Delete removes the agent's reading. Deleting a missing reading is a
	// no-op. Called by the agent delete finalizer.
	Delete(ctx context.Context, agentName string) error
}
