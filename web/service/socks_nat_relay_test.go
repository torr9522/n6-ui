package service

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/torr9522/n6-ui/database/model"
	"github.com/torr9522/n6-ui/xray"
)

func TestParseGlobalPublicIPv4(t *testing.T) {
	valid := []string{"93.184.216.34", " 1.1.1.1\n", "8.8.4.4\r\n", "45.33.32.10"}
	for _, raw := range valid {
		ip, ok := parseGlobalPublicIPv4(raw)
		if !ok || ip == "" {
			t.Fatalf("expected valid public IPv4 for %q", raw)
		}
	}
	invalid := []string{
		"", "10.5.0.15", "10.37.110.2", "172.16.0.1", "192.168.1.1", "127.0.0.1",
		"169.254.1.1", "100.64.0.1", "0.0.0.0", "224.0.0.1", "240.0.0.1",
		"192.0.2.1", "198.51.100.1", "203.0.113.1", "198.18.0.1",
		"2001:4860:4860::8888", "01.02.03.04", "<html>502</html>", "1.1.1.1 2.2.2.2", "1.1.1.1\n2.2.2.2",
	}
	for _, raw := range invalid {
		if ip, ok := parseGlobalPublicIPv4(raw); ok {
			t.Fatalf("expected invalid for %q, got %q", raw, ip)
		}
	}
}

func TestClassifyHostInterfaces(t *testing.T) {
	pub := classifyHostInterfaces([]hostInterfaceSnapshot{
		{Name: "lo", Flags: net.FlagUp | net.FlagLoopback, Addrs: []net.IP{net.ParseIP("127.0.0.1")}},
		{Name: "eth0", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("45.33.33.20"), net.ParseIP("10.37.110.2")}},
		{Name: "docker0", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("172.17.0.1")}},
	})
	if !pub.HasGlobalPublicIPv4 {
		t.Fatalf("expected HasGlobalPublicIPv4=true")
	}

	nat := classifyHostInterfaces([]hostInterfaceSnapshot{
		{Name: "lo", Flags: net.FlagUp | net.FlagLoopback, Addrs: []net.IP{net.ParseIP("127.0.0.1")}},
		{Name: "eth0", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("10.5.0.15")}},
		{Name: "docker0", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("172.17.0.1")}},
		{Name: "wg0", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("10.99.0.1")}},
		{Name: "eth1", Flags: 0, Addrs: []net.IP{net.ParseIP("45.33.33.20")}}, // DOWN ignored
	})
	if nat.HasGlobalPublicIPv4 || !nat.HasPrivateIPv4 || nat.Fingerprint != "10.5.0.15" {
		t.Fatalf("unexpected NAT classification: %+v", nat)
	}
}

func TestAutoNATAutoRecoveryAndBackoff(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	online := false
	probes := 0

	r := newAutoNATUDPRelayResolver()
	r.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	r.listInterfaces = func() ([]hostInterfaceSnapshot, error) {
		return []hostInterfaceSnapshot{{Name: "eth0", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("10.5.0.15")}}}, nil
	}
	r.fetchEndpoint = func(ctx context.Context, ep string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		probes++
		if !online {
			return "", errors.New("network unreachable")
		}
		return "45.33.32.10\n", nil
	}

	// 1. Boot while offline -> Resolve returns ""
	if got := r.Resolve(context.Background()); got != "" {
		t.Fatalf("expected empty on offline boot, got %q", got)
	}
	r.recordAppliedState(true, "")
	p1 := probes
	if p1 == 0 {
		t.Fatalf("expected initial probe")
	}

	restarts := 0
	hasElig := func() (bool, error) { return true, nil }
	trig := func() { restarts++ }

	// 2. Tick 15s later (still inside 30s backoff) -> 0 probes, 0 restarts
	mu.Lock(); now = now.Add(15 * time.Second); mu.Unlock()
	if r.CheckAndRefresh(context.Background(), hasElig, trig) || probes != p1 || restarts != 0 {
		t.Fatalf("expected backoff skip, probes=%d/%d restarts=%d", probes, p1, restarts)
	}

	// 3. Tick at +31s still offline -> probes again, backs off to 60s, 0 restarts
	mu.Lock(); now = now.Add(16 * time.Second); mu.Unlock()
	if r.CheckAndRefresh(context.Background(), hasElig, trig) || restarts != 0 {
		t.Fatalf("expected still offline")
	}
	p2 := probes
	if p2 <= p1 {
		t.Fatalf("expected retry probe at 30s")
	}

	// 4. Tick at +45s (inside 60s backoff) -> skipped
	mu.Lock(); now = now.Add(45 * time.Second); mu.Unlock()
	if r.CheckAndRefresh(context.Background(), hasElig, trig) || probes != p2 {
		t.Fatalf("expected 60s backoff skip")
	}

	// 5. Network comes online; tick at +61s -> AUTOMATIC RECOVERY without user action!
	mu.Lock(); online = true; now = now.Add(16 * time.Second); mu.Unlock()
	if !r.CheckAndRefresh(context.Background(), hasElig, trig) || restarts != 1 {
		t.Fatalf("expected automatic recovery restart=1, got restarts=%d", restarts)
	}
	if got := r.Resolve(context.Background()); got != "45.33.32.10" {
		t.Fatalf("expected recovered IP 45.33.32.10, got %q", got)
	}
	r.recordAppliedState(true, "45.33.32.10")

	// 6. Steady state refresh 5m later with same IP -> 0 restarts!
	mu.Lock(); now = now.Add(6 * time.Minute); mu.Unlock()
	if r.CheckAndRefresh(context.Background(), hasElig, trig) || restarts != 1 {
		t.Fatalf("expected 0 restarts when IP unchanged, got %d", restarts)
	}
}

func TestAutoNATLastValidProtectionAndIPChangeHysteresis(t *testing.T) {
	now := time.Date(2026, 12, 29, 13, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	mode := "A"
	nicIP := "10.5.0.15"

	r := newAutoNATUDPRelayResolver()
	r.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	r.listInterfaces = func() ([]hostInterfaceSnapshot, error) {
		mu.Lock(); ip := nicIP; mu.Unlock()
		return []hostInterfaceSnapshot{{Name: "eth0", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP(ip)}}}, nil
	}
	r.fetchEndpoint = func(ctx context.Context, ep string) (string, error) {
		mu.Lock(); m := mode; mu.Unlock()
		switch m {
		case "A":
			return "45.33.32.10\n", nil
		case "B":
			return "45.33.32.77\n", nil
		case "B_2of3":
			if ep == r.endpoints[1] {
				return "45.33.32.99\n", nil
			}
			return "45.33.32.77\n", nil
		default:
			return "", errors.New("503 service unavailable")
		}
	}

	restarts := 0
	hasElig := func() (bool, error) { return true, nil }
	trig := func() { restarts++ }

	// Initial resolve -> A
	if got := r.Resolve(context.Background()); got != "45.33.32.10" {
		t.Fatalf("got %q", got)
	}
	r.recordAppliedState(true, "45.33.32.10")

	// 1. Transient third-party outage (A -> fail -> A): MUST preserve A and trigger 0 restarts!
	mu.Lock(); mode = "fail"; now = now.Add(6 * time.Minute); mu.Unlock()
	if r.CheckAndRefresh(context.Background(), hasElig, trig) || restarts != 0 {
		t.Fatalf("expected 0 restarts on transient outage, got %d", restarts)
	}
	if got := r.Resolve(context.Background()); got != "45.33.32.10" {
		t.Fatalf("expected lastValidIP 45.33.32.10 preserved during outage, got %q", got)
	}

	// 2. Single-cycle jitter (A -> B -> A): 1st check sees B (pending, 0 restarts), confirm sees A -> 0 restarts!
	mu.Lock(); mode = "B"; now = now.Add(2 * time.Minute); mu.Unlock()
	if r.CheckAndRefresh(context.Background(), hasElig, trig) || restarts != 0 {
		t.Fatalf("expected pending confirmation (0 restarts) on first B sighting")
	}
	mu.Lock(); mode = "A"; now = now.Add(16 * time.Second); mu.Unlock()
	if r.CheckAndRefresh(context.Background(), hasElig, trig) || restarts != 0 {
		t.Fatalf("expected jitter discarded (0 restarts), got %d", restarts)
	}

	// 3. Real IP change A -> B (2-of-3 consensus + 15s confirm): 1st check pending, 2nd check confirms -> EXACTLY 1 restart!
	mu.Lock(); mode = "B_2of3"; now = now.Add(6 * time.Minute); mu.Unlock()
	if r.CheckAndRefresh(context.Background(), hasElig, trig) || restarts != 0 {
		t.Fatalf("expected pending on first B_2of3")
	}
	mu.Lock(); now = now.Add(16 * time.Second); mu.Unlock()
	if !r.CheckAndRefresh(context.Background(), hasElig, trig) || restarts != 1 {
		t.Fatalf("expected confirmed A->B restart=1, got %d", restarts)
	}
	if got := r.Resolve(context.Background()); got != "45.33.32.77" {
		t.Fatalf("expected promoted B=45.33.32.77, got %q", got)
	}
	r.recordAppliedState(true, "45.33.32.77")

	// 4. Subsequent outage -> B (A -> fail -> B already tested via B -> fail -> A -> B): flip B -> A
	mu.Lock(); mode = "A"; now = now.Add(6 * time.Minute); mu.Unlock()
	r.CheckAndRefresh(context.Background(), hasElig, trig)
	mu.Lock(); now = now.Add(16 * time.Second); mu.Unlock()
	if !r.CheckAndRefresh(context.Background(), hasElig, trig) || restarts != 2 {
		t.Fatalf("expected confirmed B->A restart=2, got %d", restarts)
	}
	r.recordAppliedState(true, "45.33.32.10")

	// 5. Host NIC fingerprint changes during outage -> MUST invalidate stale lastValidIP!
	mu.Lock(); nicIP = "10.5.9.99"; mode = "fail"; now = now.Add(1 * time.Second); mu.Unlock()
	if got := r.Resolve(context.Background()); got != "" {
		t.Fatalf("expected stale IP cleared on NIC change + outage, got %q", got)
	}
}

func TestAutoNATZeroProbesWhenIneligibleOrPublic(t *testing.T) {
	var probes atomic.Int32
	r := newAutoNATUDPRelayResolver()
	r.listInterfaces = func() ([]hostInterfaceSnapshot, error) {
		return []hostInterfaceSnapshot{{Name: "eth0", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("10.5.0.15")}}}, nil
	}
	r.fetchEndpoint = func(ctx context.Context, ep string) (string, error) {
		probes.Add(1)
		return "45.33.32.10", nil
	}
	restarts := 0
	// No eligible inbounds (e.g. pure SS panel or last auto SOCKS deleted) -> 0 probes!
	r.CheckAndRefresh(context.Background(), func() (bool, error) { return false, nil }, func() { restarts++ })
	if probes.Load() != 0 || restarts != 0 {
		t.Fatalf("expected 0 probes/restarts when no eligible inbound, got probes=%d restarts=%d", probes.Load(), restarts)
	}

	// Direct public VPS -> 0 probes!
	r.listInterfaces = func() ([]hostInterfaceSnapshot, error) {
		return []hostInterfaceSnapshot{{Name: "eth0", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("45.33.33.20")}}}, nil
	}
	r.CheckAndRefresh(context.Background(), func() (bool, error) { return true, nil }, func() { restarts++ })
	if probes.Load() != 0 || restarts != 0 {
		t.Fatalf("expected 0 probes on public VPS, got probes=%d restarts=%d", probes.Load(), restarts)
	}
}

func TestAutoNATConcurrentResolveSingleFlight(t *testing.T) {
	var calls atomic.Int32
	r := newAutoNATUDPRelayResolver()
	r.listInterfaces = func() ([]hostInterfaceSnapshot, error) {
		return []hostInterfaceSnapshot{{Name: "eth0", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("10.5.0.15")}}}, nil
	}
	r.fetchEndpoint = func(ctx context.Context, ep string) (string, error) {
		calls.Add(1)
		time.Sleep(25 * time.Millisecond)
		return "45.33.32.10", nil
	}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := r.Resolve(context.Background()); got != "45.33.32.10" {
				t.Errorf("unexpected %q", got)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 2 {
		t.Fatalf("expected singleflight 2 consensus calls, got %d", calls.Load())
	}
}

func TestValidateAndNormalizeSocksSettings(t *testing.T) {
	// 1. Preserves unknown fields & omits accounts on noauth
	out, err := validateAndNormalizeSocksSettings(`{"auth":"noauth","udp":true,"ip":"","userLevel":2,"customTag":"keep-me","accounts":[{"user":"a","pass":"b"}]}`, true)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatal(err)
	}
	if _, hasIP := m["ip"]; hasIP {
		t.Fatalf("expected empty ip omitted: %s", out)
	}
	if _, hasAcc := m["accounts"]; hasAcc {
		t.Fatalf("expected accounts omitted in noauth: %s", out)
	}
	if m["customTag"] != "keep-me" || m["userLevel"] != float64(2) {
		t.Fatalf("unknown fields lost: %s", out)
	}

	// 2. Preserves multi-account password auth
	out2, err := validateAndNormalizeSocksSettings(`{"auth":"password","udp":true,"ip":"93.184.216.34","accounts":[{"user":"u1","pass":"p1"},{"user":"u2","pass":"p2"}]}`, true)
	if err != nil {
		t.Fatal(err)
	}
	var m2 map[string]interface{}
	_ = json.Unmarshal([]byte(out2), &m2)
	accs, _ := m2["accounts"].([]interface{})
	if len(accs) != 2 || m2["ip"] != "93.184.216.34" {
		t.Fatalf("multi-account or ip lost: %s", out2)
	}

	// 3. Rejects malformed/bad-type inputs in strict mode
	badInputs := []string{
		`not-json`,
		`null`,
		`{"auth":123,"udp":true}`,
		`{"auth":"bogus","udp":true}`,
		`{"auth":"password","udp":true,"accounts":[]}`,
		`{"auth":"password","udp":true,"accounts":"bad"}`,
		`{"auth":"noauth","udp":[]}`,
		`{"auth":"noauth","udp":{}}`,
		`{"auth":"noauth","udp":"maybe"}`,
		`{"auth":"noauth","udp":true,"ip":12345}`,
		`{"auth":"noauth","udp":true,"ip":["1.1.1.1"]}`,
		`{"auth":"noauth","udp":true,"ip":"01.02.03.04"}`,
		`{"auth":"noauth","udp":true,"ip":"2001:db8::1"}`,
		`{"auth":"noauth","udp":true,"ip":"example.com"}`,
	}
	for _, raw := range badInputs {
		if _, err := validateAndNormalizeSocksSettings(raw, true); err == nil {
			t.Fatalf("expected strict validation error for %s", raw)
		}
	}

	// 4. Preserves runtime injection non-mutation of manual/intranet/disabled
	ibManual := &model.Inbound{Enable: true, Protocol: model.Socks, Listen: "", Settings: `{"auth":"noauth","udp":true,"ip":"10.37.110.2"}`}
	ibIntranet := &model.Inbound{Enable: true, Protocol: model.Socks, Listen: "10.37.110.2", Settings: `{"auth":"noauth","udp":true}`}
	ibAuto := &model.Inbound{Enable: true, Protocol: model.Socks, Listen: "", Settings: `{"auth":"noauth","udp":true}`}
	if isEligibleForAutoNATUDPRelay(ibManual) || isEligibleForAutoNATUDPRelay(ibIntranet) || !isEligibleForAutoNATUDPRelay(ibAuto) {
		t.Fatalf("eligibility gate mismatch")
	}
	cfgs := []xray.InboundConfig{{Settings: []byte(ibAuto.Settings)}}
	updated, ok := injectRuntimeSocksRelayIP(cfgs[0].Settings, "45.33.32.10")
	if !ok {
		t.Fatalf("expected injection")
	}
	var cm map[string]interface{}
	_ = json.Unmarshal(updated, &cm)
	if cm["ip"] != "45.33.32.10" {
		t.Fatalf("unexpected injected config: %s", string(updated))
	}
}
