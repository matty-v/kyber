package limitstore_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/matty-v/kyber/pkg/limitstore"
	"github.com/matty-v/kyber/pkg/subscriptionlimits"
)

// Compile-time assertions: both implementations satisfy Store.
var (
	_ limitstore.Store = (*limitstore.MemoryStore)(nil)
	_ limitstore.Store = (*limitstore.RedisStore)(nil)
)

// fakeRedis answers the four commands the store issues from memory, through a
// go-redis hook, so the Redis implementation is exercised without a server.
// It honours the SET expiry against its own clock.
type fakeRedis struct {
	mu     sync.Mutex
	now    time.Time
	values map[string]string
	expiry map[string]time.Time
	ttls   map[string]time.Duration
	fail   error
}

func newFakeRedis(now time.Time) *fakeRedis {
	return &fakeRedis{now: now, values: map[string]string{}, expiry: map[string]time.Time{}, ttls: map[string]time.Duration{}}
}

func (f *fakeRedis) client() *redis.Client {
	// The address is never dialled: every command is answered by the hook.
	client := redis.NewClient(&redis.Options{Addr: "192.0.2.1:6379", Protocol: 2, DisableIdentity: true})
	client.AddHook(f)
	return client
}

func (f *fakeRedis) DialHook(redis.DialHook) redis.DialHook {
	return func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("fakeRedis: unexpected dial")
	}
}

func (f *fakeRedis) ProcessPipelineHook(redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(context.Context, []redis.Cmder) error { return errors.New("fakeRedis: unexpected pipeline") }
}

func (f *fakeRedis) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.fail != nil {
			cmd.SetErr(f.fail)
			return f.fail
		}
		args := cmd.Args()
		switch strings.ToLower(fmt.Sprint(args[0])) {
		case "set":
			key := fmt.Sprint(args[1])
			value, ok := args[2].([]byte)
			if !ok || len(args) != 5 || strings.ToLower(fmt.Sprint(args[3])) != "ex" {
				return fmt.Errorf("fakeRedis: unexpected SET %v", args[3:])
			}
			seconds, ok := args[4].(int64)
			if !ok {
				return fmt.Errorf("fakeRedis: unexpected SET expiry %T", args[4])
			}
			ttl := time.Duration(seconds) * time.Second
			f.values[key], f.expiry[key], f.ttls[key] = string(value), f.now.Add(ttl), ttl
			cmd.(*redis.StatusCmd).SetVal("OK")
		case "get":
			value, ok := f.live(fmt.Sprint(args[1]))
			if !ok {
				cmd.SetErr(redis.Nil)
				return redis.Nil
			}
			cmd.(*redis.StringCmd).SetVal(value)
		case "mget":
			out := make([]any, 0, len(args)-1)
			for _, key := range args[1:] {
				if value, ok := f.live(fmt.Sprint(key)); ok {
					out = append(out, value)
				} else {
					out = append(out, nil)
				}
			}
			cmd.(*redis.SliceCmd).SetVal(out)
		case "del":
			for _, key := range args[1:] {
				delete(f.values, fmt.Sprint(key))
			}
			cmd.(*redis.IntCmd).SetVal(1)
		default:
			return fmt.Errorf("fakeRedis: unexpected command %v", args[0])
		}
		return nil
	}
}

func (f *fakeRedis) live(key string) (string, bool) {
	value, ok := f.values[key]
	if !ok || !f.now.Before(f.expiry[key]) {
		return "", false
	}
	return value, true
}

func (f *fakeRedis) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

func reading(email string, percent float64, observedAt time.Time) *subscriptionlimits.Reading {
	reset := observedAt.Add(48 * time.Hour)
	return &subscriptionlimits.Reading{
		Provider:   subscriptionlimits.ProviderAnthropic,
		Account:    subscriptionlimits.Account{Email: email, Plan: "max"},
		Limits:     []subscriptionlimits.Limit{{Kind: subscriptionlimits.KindWeekly, Scope: "Fable", PercentUsed: percent, ResetsAt: &reset, WindowMinutes: 10080}},
		AgentUID:   "uid-" + email,
		ObservedAt: observedAt,
	}
}

// Both implementations must behave identically; advance moves each one's
// clock so the TTL can be crossed.
func TestStores(t *testing.T) {
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	implementations := []struct {
		name string
		open func() (store limitstore.Store, advance func(time.Duration))
	}{
		{"memory", func() (limitstore.Store, func(time.Duration)) {
			now := start
			var mu sync.Mutex
			store := limitstore.NewMemoryStoreWithClock(func() time.Time { mu.Lock(); defer mu.Unlock(); return now })
			return store, func(d time.Duration) { mu.Lock(); defer mu.Unlock(); now = now.Add(d) }
		}},
		{"redis", func() (limitstore.Store, func(time.Duration)) {
			fake := newFakeRedis(start)
			return limitstore.NewRedisStore(fake.client()), fake.advance
		}},
	}
	tests := []struct {
		name string
		run  func(t *testing.T, store limitstore.Store, advance func(time.Duration))
	}{
		{"get of a missing agent is nil without error", func(t *testing.T, store limitstore.Store, _ func(time.Duration)) {
			got, err := store.Get(context.Background(), "nobody")
			if err != nil || got != nil {
				t.Fatalf("Get = %+v, %v; want nil, nil", got, err)
			}
		}},
		{"put then get round-trips every field", func(t *testing.T, store limitstore.Store, _ func(time.Duration)) {
			want := reading("matt@example.com", 54, start)
			mustPut(t, store, "dave", want)
			got := mustGet(t, store, "dave")
			if got == nil || got.Provider != want.Provider || got.Account != want.Account || got.AgentUID != want.AgentUID || !got.ObservedAt.Equal(want.ObservedAt) {
				t.Fatalf("got %+v, want %+v", got, want)
			}
			if len(got.Limits) != 1 || got.Limits[0].Kind != subscriptionlimits.KindWeekly || got.Limits[0].Scope != "Fable" || got.Limits[0].PercentUsed != 54 ||
				got.Limits[0].WindowMinutes != 10080 || got.Limits[0].ResetsAt == nil || !got.Limits[0].ResetsAt.Equal(*want.Limits[0].ResetsAt) {
				t.Fatalf("limits = %+v", got.Limits)
			}
		}},
		{"put keeps only the latest reading", func(t *testing.T, store limitstore.Store, _ func(time.Duration)) {
			mustPut(t, store, "dave", reading("matt@example.com", 10, start))
			mustPut(t, store, "dave", reading("matt@example.com", 20, start.Add(time.Minute)))
			if got := mustGet(t, store, "dave"); got == nil || got.Limits[0].PercentUsed != 20 {
				t.Fatalf("got %+v, want the second reading", got)
			}
		}},
		{"readings are keyed by agent", func(t *testing.T, store limitstore.Store, _ func(time.Duration)) {
			mustPut(t, store, "dave", reading("matt@example.com", 10, start))
			mustPut(t, store, "k2so", reading("other@example.com", 70, start))
			if got := mustGet(t, store, "k2so"); got == nil || got.Account.Email != "other@example.com" {
				t.Fatalf("k2so = %+v", got)
			}
			if got := mustGet(t, store, "dave"); got == nil || got.Account.Email != "matt@example.com" {
				t.Fatalf("dave = %+v", got)
			}
		}},
		{"get many returns only agents with a reading", func(t *testing.T, store limitstore.Store, _ func(time.Duration)) {
			mustPut(t, store, "dave", reading("matt@example.com", 10, start))
			mustPut(t, store, "k2so", reading("other@example.com", 70, start))
			got, err := store.GetMany(context.Background(), []string{"dave", "ghost", "k2so"})
			if err != nil {
				t.Fatalf("GetMany: %v", err)
			}
			if len(got) != 2 || got["dave"] == nil || got["k2so"] == nil || got["k2so"].Limits[0].PercentUsed != 70 {
				t.Fatalf("GetMany = %+v", got)
			}
			if empty, err := store.GetMany(context.Background(), nil); err != nil || len(empty) != 0 {
				t.Fatalf("GetMany(nil) = %+v, %v", empty, err)
			}
		}},
		{"delete removes the reading and is idempotent", func(t *testing.T, store limitstore.Store, _ func(time.Duration)) {
			mustPut(t, store, "dave", reading("matt@example.com", 10, start))
			for i := 0; i < 2; i++ {
				if err := store.Delete(context.Background(), "dave"); err != nil {
					t.Fatalf("Delete #%d: %v", i+1, err)
				}
			}
			if got := mustGet(t, store, "dave"); got != nil {
				t.Fatalf("Get after Delete = %+v, want nil", got)
			}
		}},
		{"a reading lasts eight days and then expires", func(t *testing.T, store limitstore.Store, advance func(time.Duration)) {
			mustPut(t, store, "dave", reading("matt@example.com", 10, start))
			advance(8*24*time.Hour - time.Second)
			if got := mustGet(t, store, "dave"); got == nil {
				t.Fatal("reading expired before eight days")
			}
			advance(time.Second)
			if got := mustGet(t, store, "dave"); got != nil {
				t.Fatalf("reading survived eight days: %+v", got)
			}
			if many, err := store.GetMany(context.Background(), []string{"dave"}); err != nil || len(many) != 0 {
				t.Fatalf("GetMany after expiry = %+v, %v", many, err)
			}
		}},
		{"a new reading restarts the eight days", func(t *testing.T, store limitstore.Store, advance func(time.Duration)) {
			mustPut(t, store, "dave", reading("matt@example.com", 10, start))
			advance(7 * 24 * time.Hour)
			mustPut(t, store, "dave", reading("matt@example.com", 20, start.Add(7*24*time.Hour)))
			advance(7 * 24 * time.Hour)
			if got := mustGet(t, store, "dave"); got == nil || got.Limits[0].PercentUsed != 20 {
				t.Fatalf("got %+v, want the refreshed reading", got)
			}
		}},
		{"a stored reading cannot be changed through the caller's pointers", func(t *testing.T, store limitstore.Store, _ func(time.Duration)) {
			in := reading("matt@example.com", 10, start)
			mustPut(t, store, "dave", in)
			in.Limits[0].PercentUsed = 99
			first := mustGet(t, store, "dave")
			first.Limits[0].PercentUsed = 98
			if got := mustGet(t, store, "dave"); got.Limits[0].PercentUsed != 10 {
				t.Fatalf("stored percent = %v, want 10", got.Limits[0].PercentUsed)
			}
		}},
		{"a nil reading is refused", func(t *testing.T, store limitstore.Store, _ func(time.Duration)) {
			if err := store.Put(context.Background(), "dave", nil); err == nil {
				t.Fatal("Put(nil) succeeded")
			}
		}},
	}
	for _, impl := range implementations {
		for _, tc := range tests {
			t.Run(impl.name+"/"+tc.name, func(t *testing.T) {
				store, advance := impl.open()
				tc.run(t, store, advance)
			})
		}
	}
}

func TestRedisStoreUsesItsOwnPrefixAndEightDayTTL(t *testing.T) {
	fake := newFakeRedis(time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC))
	store := limitstore.NewRedisStore(fake.client())
	mustPut(t, store, "dave", reading("matt@example.com", 10, fake.now))
	if len(fake.values) != 1 {
		t.Fatalf("keys = %v, want exactly one", fake.values)
	}
	if _, ok := fake.values["subscription-limits:dave"]; !ok {
		t.Fatalf("keys = %v, want subscription-limits:dave", fake.values)
	}
	if got := fake.ttls["subscription-limits:dave"]; got != 8*24*time.Hour {
		t.Fatalf("TTL = %v, want 8 days", got)
	}
}

func TestRedisStoreSurfacesStorageFailures(t *testing.T) {
	fake := newFakeRedis(time.Now())
	store := limitstore.NewRedisStore(fake.client())
	mustPut(t, store, "dave", reading("matt@example.com", 10, fake.now))
	fake.fail = errors.New("connection refused")
	ctx := context.Background()
	if err := store.Put(ctx, "dave", reading("matt@example.com", 10, fake.now)); !errors.Is(err, fake.fail) {
		t.Errorf("Put error = %v", err)
	}
	if _, err := store.Get(ctx, "dave"); !errors.Is(err, fake.fail) {
		t.Errorf("Get error = %v", err)
	}
	if _, err := store.GetMany(ctx, []string{"dave"}); !errors.Is(err, fake.fail) {
		t.Errorf("GetMany error = %v", err)
	}
	if err := store.Delete(ctx, "dave"); !errors.Is(err, fake.fail) {
		t.Errorf("Delete error = %v", err)
	}
}

func TestRedisStoreRejectsCorruptEntry(t *testing.T) {
	fake := newFakeRedis(time.Now())
	store := limitstore.NewRedisStore(fake.client())
	fake.values["subscription-limits:dave"] = "{not json"
	fake.expiry["subscription-limits:dave"] = fake.now.Add(time.Hour)
	if got, err := store.Get(context.Background(), "dave"); err == nil {
		t.Errorf("Get = %+v, want an error", got)
	}
	if got, err := store.GetMany(context.Background(), []string{"dave"}); err == nil {
		t.Errorf("GetMany = %+v, want an error", got)
	}
}

func mustPut(t *testing.T, store limitstore.Store, agent string, r *subscriptionlimits.Reading) {
	t.Helper()
	if err := store.Put(context.Background(), agent, r); err != nil {
		t.Fatalf("Put %s: %v", agent, err)
	}
}

func mustGet(t *testing.T, store limitstore.Store, agent string) *subscriptionlimits.Reading {
	t.Helper()
	got, err := store.Get(context.Background(), agent)
	if err != nil {
		t.Fatalf("Get %s: %v", agent, err)
	}
	return got
}
