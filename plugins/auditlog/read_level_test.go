package auditlog

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

type readLevelFixture struct {
	mu      sync.Mutex
	at      time.Time
	floor   plugin.AuditReadLevel
	tenants map[uuid.UUID]plugin.AuditReadLevel
	calls   map[uuid.UUID]int
	err     error
}

func newReadLevelFixture() *readLevelFixture {
	return &readLevelFixture{at: time.Unix(1000, 0), floor: plugin.AuditReadWritesOnly, tenants: make(map[uuid.UUID]plugin.AuditReadLevel), calls: make(map[uuid.UUID]int)}
}
func (f *readLevelFixture) read(_ context.Context, tenantID uuid.UUID) (plugin.AuditReadLevels, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[tenantID]++
	return plugin.AuditReadLevels{Tenant: f.tenants[tenantID], Floor: f.floor}, f.err
}
func (f *readLevelFixture) newPlugin() *Plugin {
	return &Plugin{readLevels: f.read, now: func() time.Time { return f.at }}
}
func expectReadLevel(t *testing.T, p *Plugin, tid uuid.UUID, want plugin.AuditReadLevel, f *readLevelFixture, wantCalls int) {
	t.Helper()
	if got := p.EffectiveReadLevel(context.Background(), tid); got != want {
		t.Fatalf("tenant %s at %s: level = %q, want %q", tid, f.at, got, want)
	}
	calls := 0
	for _, n := range f.calls {
		calls += n
	}
	if calls != wantCalls {
		t.Fatalf("at %s: reader calls = %d, want %d", f.at, calls, wantCalls)
	}
}

func TestTheEffectiveReadLevelIsTheMoreLoggingOfFloorAndTenant(t *testing.T) {
	for _, floor := range []plugin.AuditReadLevel{plugin.AuditReadAll, plugin.AuditReadWritesOnly} {
		for _, tenant := range []plugin.AuditReadLevel{plugin.AuditReadAll, plugin.AuditReadWritesOnly} {
			t.Run(string(floor)+"/"+string(tenant), func(t *testing.T) {
				f := newReadLevelFixture()
				tid := uuid.New()
				f.floor = floor
				f.tenants[tid] = tenant
				want := plugin.AuditReadAll
				if floor == plugin.AuditReadWritesOnly && tenant == plugin.AuditReadWritesOnly {
					want = plugin.AuditReadWritesOnly
				}
				expectReadLevel(t, f.newPlugin(), tid, want, f, 1)
				if f.calls[tid] != 1 {
					t.Fatal("reader did not receive requested tenant")
				}
			})
		}
	}
}
func TestAFloorChangeReachesACachedTenantWithinOneTTL(t *testing.T) {
	f := newReadLevelFixture()
	a, b := uuid.New(), uuid.New()
	f.tenants[a] = plugin.AuditReadWritesOnly
	f.tenants[b] = plugin.AuditReadWritesOnly
	p := f.newPlugin()
	expectReadLevel(t, p, a, plugin.AuditReadWritesOnly, f, 1)
	f.at = f.at.Add(20 * time.Second)
	expectReadLevel(t, p, b, plugin.AuditReadWritesOnly, f, 2)
	f.at = f.at.Add(11 * time.Second)
	f.floor = plugin.AuditReadAll
	expectReadLevel(t, p, a, plugin.AuditReadAll, f, 3)
	expectReadLevel(t, p, b, plugin.AuditReadAll, f, 3)
}
func TestAnUnreadableReadLevelFailsTowardRecording(t *testing.T) {
	t.Run("a_reader_error_records_the_request", func(t *testing.T) {
		f := newReadLevelFixture()
		a := uuid.New()
		f.tenants[a] = plugin.AuditReadWritesOnly
		f.err = errors.New("unreadable")
		expectReadLevel(t, f.newPlugin(), a, plugin.AuditReadAll, f, 1)
	})
	t.Run("an_error_is_cached_for_one_TTL", func(t *testing.T) {
		f := newReadLevelFixture()
		a, b := uuid.New(), uuid.New()
		f.tenants[a] = plugin.AuditReadWritesOnly
		f.tenants[b] = plugin.AuditReadWritesOnly
		p := f.newPlugin()
		expectReadLevel(t, p, b, plugin.AuditReadWritesOnly, f, 1)
		f.err = errors.New("unreadable")
		expectReadLevel(t, p, a, plugin.AuditReadAll, f, 2)
		f.at = f.at.Add(10 * time.Second)
		expectReadLevel(t, p, a, plugin.AuditReadAll, f, 2)
		expectReadLevel(t, p, b, plugin.AuditReadAll, f, 2)
		f.at = f.at.Add(10 * time.Second)
		expectReadLevel(t, p, a, plugin.AuditReadAll, f, 2)
		f.at = f.at.Add(11 * time.Second)
		expectReadLevel(t, p, a, plugin.AuditReadAll, f, 3)
	})
}
func TestNoConfigValueCanActAsTheFloor(t *testing.T) {
	f := newReadLevelFixture()
	tid := uuid.New()
	f.tenants[tid] = plugin.AuditReadWritesOnly
	p1, p2 := f.newPlugin(), f.newPlugin()
	p1.config = Config{RetentionDays: 1}
	p2.config = Config{RetentionDays: 90}
	expectReadLevel(t, p1, tid, plugin.AuditReadWritesOnly, f, 1)
	expectReadLevel(t, p2, tid, plugin.AuditReadWritesOnly, f, 2)
}
func TestTwoTenantsOnOnePluginResolveIndependently(t *testing.T) {
	f := newReadLevelFixture()
	a, b := uuid.New(), uuid.New()
	f.tenants[a] = plugin.AuditReadAll
	f.tenants[b] = plugin.AuditReadWritesOnly
	p := f.newPlugin()
	expectReadLevel(t, p, a, plugin.AuditReadAll, f, 1)
	expectReadLevel(t, p, b, plugin.AuditReadWritesOnly, f, 2)
	f.at = f.at.Add(30 * time.Second)
	f.tenants[a], f.tenants[b] = plugin.AuditReadWritesOnly, plugin.AuditReadAll
	expectReadLevel(t, p, a, plugin.AuditReadWritesOnly, f, 3)
	expectReadLevel(t, p, b, plugin.AuditReadAll, f, 4)
	if f.calls[a] != 2 || f.calls[b] != 2 {
		t.Fatalf("per-tenant calls = %v, want 2 each", f.calls)
	}
}
func TestANilReaderRecordsEveryRequest(t *testing.T) {
	f := newReadLevelFixture()
	p := f.newPlugin()
	p.readLevels = nil
	for _, tid := range []uuid.UUID{uuid.New(), uuid.New()} {
		expectReadLevel(t, p, tid, plugin.AuditReadAll, f, 0)
	}
}
func TestAnUnknownReadLevelIsTreatedAsAll(t *testing.T) {
	for _, unknown := range []plugin.AuditReadLevel{"", "louder"} {
		for _, leg := range []string{"tenant", "floor"} {
			t.Run(leg+"/"+string(unknown), func(t *testing.T) {
				f := newReadLevelFixture()
				tid := uuid.New()
				f.tenants[tid] = plugin.AuditReadWritesOnly
				if leg == "tenant" {
					f.tenants[tid] = unknown
				} else {
					f.floor = unknown
				}
				expectReadLevel(t, f.newPlugin(), tid, plugin.AuditReadAll, f, 1)
			})
		}
	}
}
func TestInitWiresTheReadLevelReaderIntoThePlugin(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "read", true: "error"}[fail], func(t *testing.T) {
			f := newReadLevelFixture()
			tid := uuid.New()
			f.tenants[tid] = plugin.AuditReadWritesOnly
			want := plugin.AuditReadWritesOnly
			if fail {
				f.err = errors.New("unreadable")
				want = plugin.AuditReadAll
			}
			p := &Plugin{}
			if err := p.Init(context.Background(), &plugin.Environment{ReadAuditLevels: f.read}); err != nil {
				t.Fatal(err)
			}
			expectReadLevel(t, p, tid, want, f, 1)
		})
	}
}
