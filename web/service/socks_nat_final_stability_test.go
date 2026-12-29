package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/torr9522/n6-ui/database"
	"github.com/torr9522/n6-ui/database/model"
	"github.com/torr9522/n6-ui/xray"
)

func setupStabilityTestDB(t *testing.T) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "x-ui.db")
	if err := database.InitDB(dbPath); err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() {
		if db := database.GetDB(); db != nil {
			if sqlDB, err := db.DB(); err == nil {
				_ = sqlDB.Close()
			}
		}
	})
}

func newTestResolver(nowFn func() time.Time, nicFn func() string, fetchFn func(context.Context, string) (string, error)) *autoNATUDPRelayResolver {
	r := newAutoNATUDPRelayResolver()
	r.now = nowFn
	r.listInterfaces = func() ([]hostInterfaceSnapshot, error) {
		return []hostInterfaceSnapshot{{Name: "eth0", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP(nicFn())}}}, nil
	}
	r.fetchEndpoint = fetchFn
	return r
}

// Chapter 7: Resolve() after cache expiry MUST NOT bypass 15s 2-check hysteresis confirmation.
func TestAutoNATResolveDoesNotBypassHysteresisOnCacheExpiry(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	nic := "10.5.0.15"
	mode := "A"

	r := newTestResolver(
		func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
		func() string { mu.Lock(); defer mu.Unlock(); return nic },
		func(ctx context.Context, ep string) (string, error) {
			mu.Lock()
			m := mode
			mu.Unlock()
			switch m {
			case "A":
				return "93.184.216.10\n", nil
			case "B":
				return "93.184.216.20\n", nil
			case "C":
				return "93.184.216.30\n", nil
			default:
				return "", errors.New("simulated outage")
			}
		},
	)

	// Cold start: initializes immediately to A
	if got := r.Resolve(context.Background()); got != "93.184.216.10" {
		t.Fatalf("cold start expected A, got %q", got)
	}
	r.recordAppliedState(true, "93.184.216.10")

	// 1. A -> B -> A at cache expiry via foreground Resolve()
	mu.Lock(); now = now.Add(6 * time.Minute); mode = "B"; mu.Unlock()
	if got := r.Resolve(context.Background()); got != "93.184.216.10" {
		t.Fatalf("A->B first foreground Resolve MUST keep A, got %q", got)
	}
	// Still inside 15s confirmation window -> repeated Resolve() MUST still return A
	mu.Lock(); now = now.Add(5 * time.Second); mu.Unlock()
	if got := r.Resolve(context.Background()); got != "93.184.216.10" {
		t.Fatalf("A->B within confirmDelay MUST keep A, got %q", got)
	}
	// Reverts to A at +16s -> stays A, pending cleared
	mu.Lock(); now = now.Add(11 * time.Second); mode = "A"; mu.Unlock()
	if got := r.Resolve(context.Background()); got != "93.184.216.10" {
		t.Fatalf("A->B->A expected A, got %q", got)
	}

	// 2. A -> B -> C (candidate switches mid-window, MUST NOT promote C early!)
	mu.Lock(); now = now.Add(6 * time.Minute); mode = "B"; mu.Unlock()
	if got := r.Resolve(context.Background()); got != "93.184.216.10" {
		t.Fatalf("A->B expected A, got %q", got)
	}
	mu.Lock(); now = now.Add(16 * time.Second); mode = "C"; mu.Unlock()
	if got := r.Resolve(context.Background()); got != "93.184.216.10" {
		t.Fatalf("A->B->C first C MUST stay A, got %q", got)
	}
	// Second C after >=15s promotes to C
	mu.Lock(); now = now.Add(16 * time.Second); mu.Unlock()
	if got := r.Resolve(context.Background()); got != "93.184.216.30" {
		t.Fatalf("A->B->C->C expected C, got %q", got)
	}
	r.recordAppliedState(true, "93.184.216.30")

	// 3. C -> fail -> B -> fail -> C (protects C across outages, never promotes unconfirmed B)
	mu.Lock(); now = now.Add(6 * time.Minute); mode = "FAIL"; mu.Unlock()
	if got := r.Resolve(context.Background()); got != "93.184.216.30" {
		t.Fatalf("C->fail MUST preserve C, got %q", got)
	}
	mu.Lock(); now = now.Add(31 * time.Second); mode = "B"; mu.Unlock()
	if got := r.Resolve(context.Background()); got != "93.184.216.30" {
		t.Fatalf("C->fail->B first B MUST stay C, got %q", got)
	}
	mu.Lock(); now = now.Add(16 * time.Second); mode = "FAIL"; mu.Unlock()
	if got := r.Resolve(context.Background()); got != "93.184.216.30" {
		t.Fatalf("C->B->fail MUST stay C, got %q", got)
	}
	mu.Lock(); now = now.Add(31 * time.Second); mode = "C"; mu.Unlock()
	if got := r.Resolve(context.Background()); got != "93.184.216.30" {
		t.Fatalf("C->B->fail->C expected C, got %q", got)
	}

	// 4. Genuine NIC fingerprint change -> fast promotion to new IP B
	mu.Lock(); nic = "10.5.9.99"; mode = "B"; mu.Unlock()
	if got := r.Resolve(context.Background()); got != "93.184.216.20" {
		t.Fatalf("NIC fingerprint change expected immediate B, got %q", got)
	}
}

// Chapter 7: Concurrent singleflight callers MUST NOT double-count one probe as 2 confirmations,
// and canceling Caller 1 MUST NOT abort Caller 2's probe.
func TestAutoNATSingleFlightNoDoubleCountAndCancelIsolation(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	mode := "A"
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	var blockOnce sync.Once

	r := newTestResolver(
		func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
		func() string { return "10.5.0.15" },
		func(ctx context.Context, ep string) (string, error) {
			mu.Lock()
			m := mode
			mu.Unlock()
			if m == "B" {
				blockOnce.Do(func() {
					entered <- struct{}{}
					<-release
				})
				return "93.184.216.20\n", nil
			}
			return "93.184.216.10\n", nil
		},
	)

	if got := r.Resolve(context.Background()); got != "93.184.216.10" {
		t.Fatalf("init expected A, got %q", got)
	}
	r.recordAppliedState(true, "93.184.216.10")

	// Expire cache and trigger 6 concurrent callers (foreground Resolve + background CheckAndRefresh)
	mu.Lock(); now = now.Add(6 * time.Minute); mode = "B"; mu.Unlock()
	results := make([]string, 5)
	var bgRestart int32
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = r.Resolve(context.Background())
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		if r.CheckAndRefresh(context.Background(), func() (bool, error) { return true, nil }, func() { atomic.AddInt32(&bgRestart, 1) }) {
			atomic.AddInt32(&bgRestart, 1)
		}
	}()

	<-entered
	// Simulate Caller 1 canceling its own context while probe is in flight
	shortCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := r.Resolve(shortCtx); got != "93.184.216.10" {
		t.Fatalf("canceled caller expected preserved A, got %q", got)
	}
	close(release)
	wg.Wait()

	for i, got := range results {
		if got != "93.184.216.10" {
			t.Fatalf("caller %d double-counted singleflight into %q", i, got)
		}
	}
	if atomic.LoadInt32(&bgRestart) != 0 {
		t.Fatalf("expected 0 restarts on single shared B probe, got %d", bgRestart)
	}
}

// Chapter 8: Fault injection for applied-state tracking across Preview, TestConfig fail,
// Start fail + Rollback, Persistent failure backoff, and All-inbounds-disabled cleanup.
func TestAutoNATAppliedStateAndRollbackConsistency(t *testing.T) {
	setupStabilityTestDB(t)
	inboundSvc := &InboundService{}
	xraySvc := &XrayService{}

	// Add 1 auto-NAT SOCKS5 inbound
	ib := &model.Inbound{
		UserId:   1,
		Enable:   true,
		Listen:   "",
		Port:     41234,
		Protocol: model.Socks,
		Tag:      "inbound-41234",
		Settings: `{"auth":"noauth","udp":true}`,
	}
	if err := inboundSvc.AddInbound(ib); err != nil {
		t.Fatalf("AddInbound: %v", err)
	}

	// Swap global resolver and Xray hooks safely with cleanup
	origResolver := defaultAutoNATRelayResolver
	origTestFn := xrayTestConfigFn
	origStartFn := xrayStartProcessFn
	origP := p
	origMeta := runningAutoNATMeta
	t.Cleanup(func() {
		lock.Lock()
		defaultAutoNATRelayResolver = origResolver
		xrayTestConfigFn = origTestFn
		xrayStartProcessFn = origStartFn
		p = origP
		runningAutoNATMeta = origMeta
		lock.Unlock()
	})

	var mu sync.Mutex
	now := time.Date(2026, 12, 29, 11, 0, 0, 0, time.UTC)
	curIP := "93.184.216.10"
	r := newTestResolver(
		func() time.Time { mu.Lock(); defer mu.Unlock(); return now },
		func() string { return "10.5.0.15" },
		func(ctx context.Context, ep string) (string, error) {
			mu.Lock(); ip := curIP; mu.Unlock()
			return ip + "\n", nil
		},
	)
	defaultAutoNATRelayResolver = r
	p = nil
	runningAutoNATMeta = autoNATApplyMeta{}

	// Scenario D: GetXrayConfig preview MUST NOT mutate AppliedState!
	if _, err := xraySvc.GetXrayConfig(); err != nil {
		t.Fatalf("GetXrayConfig preview: %v", err)
	}
	if st := r.AppliedState(); st.Eligible || st.IP != "" {
		t.Fatalf("Scenario D failed: preview polluted AppliedState=%+v", st)
	}

	// Mock Xray test/start hooks
	testErr := error(nil)
	startErr := error(nil)
	startCalls := 0
	var activeCfg *xray.Config
	xrayTestConfigFn = func(cfg *xray.Config) error { return testErr }
	xrayStartProcessFn = func(cfg *xray.Config) (*xray.Process, error) {
		startCalls++
		if startErr != nil && cfg != activeCfg {
			return nil, startErr
		}
		activeCfg = cfg
		// Return a stopped-nil-cmd xray.Process isRunning=false? No, use real config holder:
		return xray.NewProcess(cfg), nil
	}

	// Initial apply of A succeeds
	if err := xraySvc.RestartXray(true); err != nil {
		t.Fatalf("initial apply A: %v", err)
	}
	if st := r.AppliedState(); !st.Eligible || st.IP != "93.184.216.10" {
		t.Fatalf("expected AppliedState A, got %+v", st)
	}

	// Confirm public IP change A -> B (2 independent checks 16s apart)
	mu.Lock(); now = now.Add(6 * time.Minute); curIP = "93.184.216.20"; mu.Unlock()
	if r.CheckAndRefresh(context.Background(), inboundSvc.HasAutoNATSocksInbound, func() {}) {
		t.Fatalf("first B check must not restart")
	}
	mu.Lock(); now = now.Add(16 * time.Second); mu.Unlock()
	restarts := 0
	if !r.CheckAndRefresh(context.Background(), inboundSvc.HasAutoNATSocksInbound, func() { restarts++ }) || restarts != 1 {
		t.Fatalf("second B check expected restart=1, got %d", restarts)
	}

	// Scenario A: TestConfig FAILS for B -> AppliedState MUST NOT be polluted to B!
	testErr = errors.New("injected xray -test failure")
	if err := xraySvc.RestartXray(false); err == nil {
		t.Fatalf("expected TestConfig failure")
	}
	if st := r.AppliedState(); st.IP == "93.184.216.20" {
		t.Fatalf("Scenario A failed: TestConfig failure recorded B as applied! %+v", st)
	}

	// Scenario J: While error persists, immediate ticks MUST back off (no restart storm!)
	restarts = 0
	for i := 0; i < 4; i++ {
		mu.Lock(); now = now.Add(5 * time.Second); mu.Unlock()
		r.CheckAndRefresh(context.Background(), inboundSvc.HasAutoNATSocksInbound, func() { restarts++ })
	}
	if restarts != 0 {
		t.Fatalf("Scenario J failed: expected 0 restarts during 30s apply backoff, got %d", restarts)
	}

	// Scenario A recovery: clear TestConfig error + advance past 30s backoff -> auto-recovers to B!
	testErr = nil
	mu.Lock(); now = now.Add(20 * time.Second); mu.Unlock()
	if !r.CheckAndRefresh(context.Background(), inboundSvc.HasAutoNATSocksInbound, func() { restarts++ }) || restarts != 1 {
		t.Fatalf("Scenario A recovery expected retry after 30s backoff, got restarts=%d", restarts)
	}
	if err := xraySvc.RestartXray(false); err != nil {
		t.Fatalf("recovery apply B failed: %v", err)
	}
	if st := r.AppliedState(); !st.Eligible || st.IP != "93.184.216.20" {
		t.Fatalf("expected AppliedState B after recovery, got %+v", st)
	}

	// Scenario K: Disable last enabled inbound -> AppliedState cleans up to Eligible=false, IP=""!
	ib.Enable = false
	if err := inboundSvc.UpdateInbound(ib); err != nil {
		t.Fatalf("disable inbound: %v", err)
	}
	if err := xraySvc.RestartXray(false); err != nil {
		t.Fatalf("apply after disable: %v", err)
	}
	if st := r.AppliedState(); st.Eligible || st.IP != "" {
		t.Fatalf("Scenario K failed: expected cleared state after disabling all inbounds, got %+v", st)
	}
}

// Chapter 9: Concurrent user edit calling SetToNeedRestart() DURING RestartXray() MUST NOT be swallowed!
func TestRestartXrayDoesNotSwallowConcurrentRestartSignal(t *testing.T) {
	setupStabilityTestDB(t)
	inboundSvc := &InboundService{}
	xraySvc := &XrayService{}
	ib := &model.Inbound{
		UserId:   1,
		Enable:   true,
		Port:     42345,
		Protocol: model.Socks,
		Tag:      "inbound-42345",
		Settings: `{"auth":"noauth","udp":true,"ip":"93.184.216.10"}`,
	}
	if err := inboundSvc.AddInbound(ib); err != nil {
		t.Fatalf("AddInbound: %v", err)
	}

	origTestFn := xrayTestConfigFn
	origStartFn := xrayStartProcessFn
	origP := p
	t.Cleanup(func() {
		lock.Lock()
		xrayTestConfigFn = origTestFn
		xrayStartProcessFn = origStartFn
		p = origP
		isNeedXrayRestart.Store(false)
		lock.Unlock()
	})

	inStart := make(chan struct{})
	proceed := make(chan struct{})
	xrayTestConfigFn = func(cfg *xray.Config) error { return nil }
	xrayStartProcessFn = func(cfg *xray.Config) (*xray.Process, error) {
		close(inStart)
		<-proceed
		return xray.NewProcess(cfg), nil
	}

	done := make(chan error, 1)
	go func() {
		done <- xraySvc.RestartXray(true)
	}()

	<-inStart
	// User concurrently edits inbound and flags SetToNeedRestart while RestartXray is mid-flight!
	ib.Settings = `{"auth":"noauth","udp":true,"ip":"10.37.110.2"}`
	if err := inboundSvc.UpdateInbound(ib); err != nil {
		t.Fatalf("concurrent UpdateInbound: %v", err)
	}
	xraySvc.SetToNeedRestart()
	close(proceed)

	if err := <-done; err != nil {
		t.Fatalf("first RestartXray failed: %v", err)
	}
	if !xraySvc.IsNeedRestartAndSetFalse() {
		t.Fatalf("CONCURRENT EDIT LOST: RestartXray swallowed SetToNeedRestart()!")
	}
}

// Chapter 10: Lightweight HasAutoNATSocksInbound + 50 non-SOCKS inbounds = ZERO network probes + zero goroutine leak.
func TestHasAutoNATSocksInboundPureSS50InboundsZeroProbes(t *testing.T) {
	setupStabilityTestDB(t)
	inboundSvc := &InboundService{}

	for i := 0; i < 50; i++ {
		ib := &model.Inbound{
			UserId:   1,
			Enable:   true,
			Port:     30000 + i,
			Protocol: model.Shadowsocks,
			Tag:      fmt.Sprintf("inbound-%d", 30000+i),
			Settings: `{"method":"aes-256-gcm","password":"testpass12345678","network":"tcp,udp"}`,
		}
		if err := inboundSvc.AddInbound(ib); err != nil {
			t.Fatalf("AddInbound %d: %v", i, err)
		}
	}

	ok, err := inboundSvc.HasAutoNATSocksInbound()
	if err != nil || ok {
		t.Fatalf("expected false for 50 pure SS inbounds, got ok=%v err=%v", ok, err)
	}

	var probes int32
	r := newTestResolver(
		time.Now,
		func() string { return "10.5.0.15" },
		func(ctx context.Context, ep string) (string, error) {
			atomic.AddInt32(&probes, 1)
			return "93.184.216.10\n", nil
		},
	)
	baseGoroutines := runtime.NumGoroutine()
	for i := 0; i < 50; i++ {
		if r.CheckAndRefresh(context.Background(), inboundSvc.HasAutoNATSocksInbound, func() { t.Fatal("unexpected restart") }) {
			t.Fatal("unexpected restart on pure SS")
		}
	}
	if atomic.LoadInt32(&probes) != 0 {
		t.Fatalf("expected 0 network probes on pure SS server, got %d", probes)
	}
	if g := runtime.NumGoroutine(); g > baseGoroutines+4 {
		t.Fatalf("unexpected goroutine growth: base=%d now=%d", baseGoroutines, g)
	}

	// Verify manual SOCKS / disabled SOCKS / UDP-off SOCKS also return false
	cases := []*model.Inbound{
		{UserId: 1, Enable: false, Port: 31001, Protocol: model.Socks, Tag: "inbound-31001", Settings: `{"auth":"noauth","udp":true}`},
		{UserId: 1, Enable: true, Port: 31002, Protocol: model.Socks, Tag: "inbound-31002", Settings: `{"auth":"noauth","udp":false}`},
		{UserId: 1, Enable: true, Port: 31003, Protocol: model.Socks, Tag: "inbound-31003", Settings: `{"auth":"noauth","udp":true,"ip":"10.37.110.2"}`},
		{UserId: 1, Enable: true, Listen: "10.37.110.2", Port: 31004, Protocol: model.Mixed, Tag: "inbound-31004", Settings: `{"auth":"noauth","udp":true}`},
	}
	for _, c := range cases {
		if err := inboundSvc.AddInbound(c); err != nil {
			t.Fatalf("AddInbound case %d: %v", c.Port, err)
		}
	}
	if ok, err := inboundSvc.HasAutoNATSocksInbound(); err != nil || ok {
		t.Fatalf("expected false for disabled/udp-off/manual/listen-bound SOCKS, got ok=%v err=%v", ok, err)
	}
}

// Chapter 9: Deterministic barrier proving that if a user edits a SOCKS5 inbound to manual Relay IP
// while a background NAT probe is mid-flight, the background probe does NOT override or trigger stale restart,
// and generated Xray config strictly honors the user's manual IP.
func TestAutoNATConcurrentUserEditAlwaysWins(t *testing.T) {
	setupStabilityTestDB(t)
	inboundSvc := &InboundService{}
	xraySvc := &XrayService{}
	ib := &model.Inbound{
		UserId:   1,
		Enable:   true,
		Port:     43456,
		Protocol: model.Socks,
		Tag:      "inbound-43456",
		Settings: `{"auth":"noauth","udp":true}`,
	}
	if err := inboundSvc.AddInbound(ib); err != nil {
		t.Fatalf("AddInbound: %v", err)
	}

	origResolver := defaultAutoNATRelayResolver
	t.Cleanup(func() { defaultAutoNATRelayResolver = origResolver })

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	r := newTestResolver(
		time.Now,
		func() string { return "10.5.0.15" },
		func(ctx context.Context, ep string) (string, error) {
			once.Do(func() {
				close(entered)
				<-release
			})
			return "93.184.216.99\n", nil
		},
	)
	defaultAutoNATRelayResolver = r

	var bgRestart int32
	done := make(chan bool, 1)
	go func() {
		done <- r.CheckAndRefresh(context.Background(), inboundSvc.HasAutoNATSocksInbound, func() {
			atomic.AddInt32(&bgRestart, 1)
		})
	}()

	<-entered
	// While background probe is in flight, user switches inbound to manual private Relay IP
	ib.Settings = `{"auth":"noauth","udp":true,"ip":"10.37.110.2"}`
	if err := inboundSvc.UpdateInbound(ib); err != nil {
		t.Fatalf("UpdateInbound: %v", err)
	}
	close(release)
	triggered := <-done
	if triggered || atomic.LoadInt32(&bgRestart) != 0 {
		t.Fatalf("expected 0 background restarts after user switched to manual IP, triggered=%v bgRestart=%d", triggered, bgRestart)
	}

	cfg, err := xraySvc.GetXrayConfig()
	if err != nil {
		t.Fatalf("GetXrayConfig: %v", err)
	}
	found := false
	for _, c := range cfg.InboundConfigs {
		if c.Tag == "inbound-43456" {
			var m map[string]interface{}
			if err := json.Unmarshal(c.Settings, &m); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if m["ip"] != "10.37.110.2" {
				t.Fatalf("expected user manual IP 10.37.110.2, got %v", m["ip"])
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("inbound-43456 not found in config")
	}
}
