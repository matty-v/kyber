package limitstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/redis/go-redis/v9"

	"github.com/matty-v/kyber/pkg/subscriptionlimits"
)

const redisKeyPrefix = "subscription-limits:"

// RedisStore is the Redis-backed Store. Each reading is JSON under
// "subscription-limits:{agent-name}" with the package TTL.
type RedisStore struct {
	client *redis.Client
}

// NewRedisStore returns a RedisStore backed by the given client.
func NewRedisStore(client *redis.Client) *RedisStore {
	return &RedisStore{client: client}
}

// Put replaces the agent's reading and restarts its TTL.
func (r *RedisStore) Put(ctx context.Context, agentName string, reading *subscriptionlimits.Reading) error {
	if reading == nil {
		return errNilReading
	}
	data, err := json.Marshal(reading)
	if err != nil {
		return fmt.Errorf("marshaling reading: %w", err)
	}
	if err := r.client.Set(ctx, redisKeyPrefix+agentName, data, TTL).Err(); err != nil {
		return fmt.Errorf("setting redis key: %w", err)
	}
	return nil
}

// Get returns the agent's reading, or (nil, nil) when absent or expired.
func (r *RedisStore) Get(ctx context.Context, agentName string) (*subscriptionlimits.Reading, error) {
	raw, err := r.client.Get(ctx, redisKeyPrefix+agentName).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("getting redis key: %w", err)
	}
	return decodeReading(raw)
}

// GetMany returns the readings that exist for agentNames in one round trip.
func (r *RedisStore) GetMany(ctx context.Context, agentNames []string) (map[string]*subscriptionlimits.Reading, error) {
	out := make(map[string]*subscriptionlimits.Reading, len(agentNames))
	if len(agentNames) == 0 {
		return out, nil
	}
	keys := make([]string, len(agentNames))
	for i, name := range agentNames {
		keys[i] = redisKeyPrefix + name
	}
	values, err := r.client.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, fmt.Errorf("getting redis keys: %w", err)
	}
	if len(values) != len(agentNames) {
		return nil, fmt.Errorf("getting redis keys: got %d values for %d keys", len(values), len(agentNames))
	}
	for i, value := range values {
		raw, ok := value.(string)
		if !ok {
			continue // nil: no reading for this agent
		}
		reading, err := decodeReading([]byte(raw))
		if err != nil {
			return nil, err
		}
		out[agentNames[i]] = reading
	}
	return out, nil
}

// Delete removes the agent's reading. DEL of a missing key is a no-op.
func (r *RedisStore) Delete(ctx context.Context, agentName string) error {
	if err := r.client.Del(ctx, redisKeyPrefix+agentName).Err(); err != nil {
		return fmt.Errorf("deleting redis key: %w", err)
	}
	return nil
}

func decodeReading(raw []byte) (*subscriptionlimits.Reading, error) {
	var reading subscriptionlimits.Reading
	if err := json.Unmarshal(raw, &reading); err != nil {
		return nil, fmt.Errorf("unmarshaling reading: %w", err)
	}
	return &reading, nil
}
