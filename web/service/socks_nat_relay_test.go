package service

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/torr9522/n6-ui/database"
	"github.com/torr9522/n6-ui/database/model"
	"github.com/torr9522/n6-ui/xray"
)

func TestParseGlobalPublicIPv4(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"43.161.237.76", "43.161.237.76"},
		{"  1.1.1.1\n", "1.1.1.1"},
		{"\t45.33.32.10\r\n", "45.33.32.10"},
		{"8.8.8.8", "8.8.8.8"},
	}
	for _, tc := range valid {
		got, ok := parseGlobalPublicIPv4(tc.in)
		if !ok || got != tc.want {
			t.Fatalf("parseGlobalPublicIPv4(%q) = (%q, %v), want (%q, true)", tc.in, got, ok, tc.want)
		}
	}

	invalid := []string{
		"", "   ", "127.0.0.1", "127.0.0.53",
		"10.0.0.1", "10.5.4.5", "172.16.0.1", "172.31.255.254",
		"192.168.1.1", "100.64.0.1", "100.127.255.254",
		"169.254.169.254", "0.0.0.0", "0.1.2.3",
		"224.0.0.1", "240.0.0.1", "255.255.255.255",
		"192.0.2.1", "198.51.100.10", "203.0.113.10",
		"198.18.0.1", "192.0.0.1", "192.88.99.1",
		"2001:4860:4860::8888", "::1", "999.1.1.1",
		"<html>502 Bad Gateway</html>",
		"43.161.237.76\n43.161.235.65",
		"43.161.237.76 extra",
		string(make([]byte, 80)),
	}
	for _, in := range invalid {
		if got, ok := parseGlobalPublicIPv4(in); ok {
			t.Fatalf("parseGlobalPublicIPv4(%q) unexpectedly accepted %q", in, got)
		}
	}
}

func TestClassifyHostInterfaces(t *testing.T) {
	t.Run("direct public VPS", func(t *testing.T) {
		cls := classifyHostInterfaces([]hostInterfaceSnapshot{
			{Name: "lo", Flags: net.FlagUp | net.FlagLoopback, Addrs: []net.IP{net.ParseIP("127.0.0.1")}},
			{Name: "eth0", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("45.33.33.20")}},
		})
		if !cls.HasGlobalPublicIPv4 {
			t.Fatalf("expected HasGlobalPublicIPv4=true")
		}
	})

	t.Run("public and private multi-NIC", func(t *testing.T) {
		cls := classifyHostInterfaces([]hostInterfaceSnapshot{
			{Name: "eth0", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("45.33.33.20")}},
			{Name: "eth1", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("10.37.110.2")}},
		})
		if !cls.HasGlobalPublicIPv4 || !cls.HasPrivateIPv4 {
			t.Fatalf("expected both public and private true, got %+v", cls)
		}
	})

	t.Run("NAT single private NIC with docker and wg", func(t *testing.T) {
		cls := classifyHostInterfaces([]hostInterfaceSnapshot{
			{Name: "lo", Flags: net.FlagUp | net.FlagLoopback, Addrs: []net.IP{net.ParseIP("127.0.0.1")}},
			{Name: "docker0", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("172.17.0.1")}},
			{Name: "wg0", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("45.33.33.99")}},
			{Name: "ens3", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("10.5.0.15")}},
		})
		if cls.HasGlobalPublicIPv4 || !cls.HasPrivateIPv4 || cls.Fingerprint != "10.5.0.15" {
			t.Fatalf("unexpected NAT classification: %+v", cls)
		}
	})

	t.Run("loopback only", func(t *testing.T) {
		cls := classifyHostInterfaces([]hostInterfaceSnapshot{
			{Name: "lo", Flags: net.FlagUp | net.FlagLoopback, Addrs: []net.IP{net.ParseIP("127.0.0.1")}},
		})
		if cls.HasGlobalPublicIPv4 || cls.HasPrivateIPv4 {
			t.Fatalf("expected no non-loopback IPv4, got %+v", cls)
		}
	})
}

func TestAutoNATEligibilityAndPriority(t *testing.T) {
	cases := []struct {
		name     string
		inbound  *model.Inbound
		eligible bool
	}{
		{"socks auto", &model.Inbound{Enable: true, Protocol: model.Socks, Listen: "", Settings: `{"auth":"noauth","udp":true}`}, true},
		{"mixed auto", &model.Inbound{Enable: true, Protocol: model.Mixed, Listen: "", Settings: `{"auth":"password","accounts":[{"user":"u","pass":"p"}],"udp":true}`}, true},
		{"socks wildcard 0.0.0.0", &model.Inbound{Enable: true, Protocol: model.Socks, Listen: "0.0.0.0", Settings: `{"auth":"noauth","udp":true}`}, true},
		{"socks wildcard ::", &model.Inbound{Enable: true, Protocol: model.Socks, Listen: "::", Settings: `{"auth":"noauth","udp":true}`}, true},
		{"manual public IP wins", &model.Inbound{Enable: true, Protocol: model.Socks, Listen: "", Settings: `{"auth":"noauth","udp":true,"ip":"45.33.32.10"}`}, false},
		{"manual private IP wins", &model.Inbound{Enable: true, Protocol: model.Socks, Listen: "", Settings: `{"auth":"noauth","udp":true,"ip":"10.37.110.2"}`}, false},
		{"manual CGNAT IP wins", &model.Inbound{Enable: true, Protocol: model.Socks, Listen: "", Settings: `{"auth":"noauth","udp":true,"ip":"100.64.0.1"}`}, false},
		{"manual loopback IP wins", &model.Inbound{Enable: true, Protocol: model.Socks, Listen: "", Settings: `{"auth":"noauth","udp":true,"ip":"127.0.0.1"}`}, false},
		{"explicit private listen protected", &model.Inbound{Enable: true, Protocol: model.Socks, Listen: "10.37.110.2", Settings: `{"auth":"noauth","udp":true}`}, false},
		{"explicit loopback listen protected", &model.Inbound{Enable: true, Protocol: model.Socks, Listen: "127.0.0.1", Settings: `{"auth":"noauth","udp":true}`}, false},
		{"udp disabled", &model.Inbound{Enable: true, Protocol: model.Socks, Listen: "", Settings: `{"auth":"noauth","udp":false}`}, false},
		{"inbound disabled", &model.Inbound{Enable: false, Protocol: model.Socks, Listen: "", Settings: `{"auth":"noauth","udp":true}`}, false},
		{"non-socks protocol", &model.Inbound{Enable: true, Protocol: model.Shadowsocks, Listen: "", Settings: `{"method":"aes-256-gcm","password":"p","network":"tcp,udp"}`}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isEligibleForAutoNATUDPRelay(tc.inbound); got != tc.eligible {
				t.Fatalf("isEligibleForAutoNATUDPRelay() = %v, want %v", got, tc.eligible)
			}
		})
	}
}

func TestAutoNATResolverCachingConsensusFallbackAndConcurrency(t *testing.T) {
	natIfaces := func() ([]hostInterfaceSnapshot, error) {
		return []hostInterfaceSnapshot{{Name: "ens3", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("10.5.0.15")}}}, nil
	}

	t.Run("2-of-2 consensus + cache hit + expiry + NIC change invalidation", func(t *testing.T) {
		var calls int32
		curTime := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
		curIP := "45.33.32.10"
		curNIC := "10.5.0.15"
		r := newAutoNATUDPRelayResolver()
		r.now = func() time.Time { return curTime }
		r.listInterfaces = func() ([]hostInterfaceSnapshot, error) {
			return []hostInterfaceSnapshot{{Name: "ens3", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP(curNIC)}}}, nil
		}
		r.fetchEndpoint = func(ctx context.Context, ep string) (string, error) {
			atomic.AddInt32(&calls, 1)
			return curIP + "\n", nil
		}

		if got := r.Resolve(context.Background()); got != "45.33.32.10" {
			t.Fatalf("got %q want 45.33.32.10", got)
		}
		if atomic.LoadInt32(&calls) != 2 {
			t.Fatalf("expected 2 consensus probes, got %d", calls)
		}
		if got := r.Resolve(context.Background()); got != "45.33.32.10" {
			t.Fatalf("cache hit mismatch: %q", got)
		}
		if atomic.LoadInt32(&calls) != 2 {
			t.Fatalf("expected cached result without new probes, got %d calls", calls)
		}
		curTime = curTime.Add(6 * time.Minute)
		curIP = "45.33.32.88"
		if got := r.Resolve(context.Background()); got != "45.33.32.88" {
			t.Fatalf("expected refreshed IP 45.33.32.88, got %q", got)
		}
		curNIC = "10.5.0.99"
		curIP = "45.33.32.99"
		if got := r.Resolve(context.Background()); got != "45.33.32.99" {
			t.Fatalf("expected NIC-change refreshed IP 45.33.32.99, got %q", got)
		}
	})

	t.Run("first endpoint fails, 2nd and 3rd reach consensus", func(t *testing.T) {
		r := newAutoNATUDPRelayResolver()
		r.listInterfaces = natIfaces
		r.fetchEndpoint = func(ctx context.Context, ep string) (string, error) {
			if ep == r.endpoints[0] {
				return "", errors.New("timeout")
			}
			return "45.33.32.10", nil
		}
		if got := r.Resolve(context.Background()); got != "45.33.32.10" {
			t.Fatalf("got %q want 45.33.32.10", got)
		}
	})

	t.Run("multi-source conflict aborts injection", func(t *testing.T) {
		r := newAutoNATUDPRelayResolver()
		r.listInterfaces = natIfaces
		r.fetchEndpoint = func(ctx context.Context, ep string) (string, error) {
			if ep == r.endpoints[0] {
				return "45.33.32.10", nil
			}
			return "45.33.32.11", nil
		}
		if got := r.Resolve(context.Background()); got != "" {
			t.Fatalf("expected empty on conflict, got %q", got)
		}
	})

	t.Run("all endpoints fail negative-caches without storm", func(t *testing.T) {
		var calls int32
		r := newAutoNATUDPRelayResolver()
		r.listInterfaces = natIfaces
		r.fetchEndpoint = func(ctx context.Context, ep string) (string, error) {
			atomic.AddInt32(&calls, 1)
			return "", errors.New("network unreachable")
		}
		if got := r.Resolve(context.Background()); got != "" {
			t.Fatalf("expected empty on total failure, got %q", got)
		}
		c1 := atomic.LoadInt32(&calls)
		if got := r.Resolve(context.Background()); got != "" {
			t.Fatalf("expected negative cache empty, got %q", got)
		}
		if atomic.LoadInt32(&calls) != c1 {
			t.Fatalf("negative cache missed: calls jumped %d -> %d", c1, calls)
		}
	})

	t.Run("ordinary public VPS triggers zero outbound probes", func(t *testing.T) {
		var calls int32
		r := newAutoNATUDPRelayResolver()
		r.listInterfaces = func() ([]hostInterfaceSnapshot, error) {
			return []hostInterfaceSnapshot{{Name: "eth0", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("45.33.33.20")}}}, nil
		}
		r.fetchEndpoint = func(ctx context.Context, ep string) (string, error) {
			atomic.AddInt32(&calls, 1)
			return "45.33.33.20", nil
		}
		if got := r.Resolve(context.Background()); got != "" {
			t.Fatalf("public VPS should return empty, got %q", got)
		}
		if atomic.LoadInt32(&calls) != 0 {
			t.Fatalf("public VPS must make 0 external probes, got %d", calls)
		}
	})

	t.Run("concurrent singleflight dedup under race detector", func(t *testing.T) {
		var calls int32
		r := newAutoNATUDPRelayResolver()
		r.listInterfaces = natIfaces
		r.fetchEndpoint = func(ctx context.Context, ep string) (string, error) {
			atomic.AddInt32(&calls, 1)
			time.Sleep(30 * time.Millisecond)
			return "45.33.32.10", nil
		}
		var wg sync.WaitGroup
		results := make([]string, 32)
		for i := 0; i < 32; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				results[idx] = r.Resolve(context.Background())
			}(i)
		}
		wg.Wait()
		for i, v := range results {
			if v != "45.33.32.10" {
				t.Fatalf("goroutine %d got %q", i, v)
			}
		}
		if atomic.LoadInt32(&calls) != 2 {
			t.Fatalf("expected exactly 2 consensus calls across 32 goroutines, got %d", calls)
		}
	})
}

func TestDefaultFetchEndpointRejectsRedirectsAndNon200(t *testing.T) {
	srvRedirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://example.com", http.StatusFound)
	}))
	defer srvRedirect.Close()

	srv500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("502"))
	}))
	defer srv500.Close()

	r := newAutoNATUDPRelayResolver()
	if _, err := r.defaultFetchEndpoint(context.Background(), srvRedirect.URL); err == nil {
		t.Fatalf("expected redirect to be rejected")
	}
	if _, err := r.defaultFetchEndpoint(context.Background(), srv500.URL); err == nil {
		t.Fatalf("expected 502 status to be rejected")
	}
}

func TestApplyAutoNATUDPRelayPreservesUnknownFieldsAndDBIsolation(t *testing.T) {
	r := newAutoNATUDPRelayResolver()
	r.listInterfaces = func() ([]hostInterfaceSnapshot, error) {
		return []hostInterfaceSnapshot{{Name: "ens3", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("10.5.0.15")}}}, nil
	}
	r.fetchEndpoint = func(ctx context.Context, ep string) (string, error) {
		return "45.33.32.10", nil
	}

	origSettings := `{"auth":"password","accounts":[{"user":"alice","pass":"secret123"}],"udp":true,"userLevel":2,"customCompat":"keepme"}`
	ibAuto := &model.Inbound{Enable: true, Protocol: model.Mixed, Listen: "", Port: 21001, Tag: "inbound-21001", Settings: origSettings}
	ibManual := &model.Inbound{Enable: true, Protocol: model.Socks, Listen: "", Port: 21002, Tag: "inbound-21002", Settings: `{"auth":"noauth","udp":true,"ip":"10.37.110.2"}`}
	ibPrivListen := &model.Inbound{Enable: true, Protocol: model.Socks, Listen: "10.37.110.2", Port: 21003, Tag: "inbound-21003", Settings: `{"auth":"noauth","udp":true}`}

	inbounds := []*model.Inbound{ibAuto, ibManual, ibPrivListen}
	cfgs := []xray.InboundConfig{*ibAuto.GenXrayInboundConfig(), *ibManual.GenXrayInboundConfig(), *ibPrivListen.GenXrayInboundConfig()}

	applyAutoNATUDPRelayToConfigs(context.Background(), r, inbounds, cfgs)

	if ibAuto.Settings != origSettings {
		t.Fatalf("model inbound.Settings was mutated: %s", ibAuto.Settings)
	}

	var mAuto map[string]interface{}
	if err := json.Unmarshal(cfgs[0].Settings, &mAuto); err != nil {
		t.Fatalf("unmarshal runtime auto settings: %v", err)
	}
	if mAuto["ip"] != "45.33.32.10" || mAuto["customCompat"] != "keepme" || mAuto["auth"] != "password" {
		t.Fatalf("unexpected auto runtime settings: %v", mAuto)
	}

	var mManual map[string]interface{}
	_ = json.Unmarshal(cfgs[1].Settings, &mManual)
	if mManual["ip"] != "10.37.110.2" {
		t.Fatalf("manual IP overwritten: %v", mManual)
	}

	var mPriv map[string]interface{}
	_ = json.Unmarshal(cfgs[2].Settings, &mPriv)
	if _, exists := mPriv["ip"]; exists {
		t.Fatalf("explicit private listen unexpectedly got ip: %v", mPriv)
	}
}

func TestGetXrayConfigDoesNotProbeWithoutEligibleSocks(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "n5-no-socks.db")
	if err := database.InitDB(dbPath); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}

	var calls int32
	origResolver := defaultAutoNATRelayResolver
	testResolver := newAutoNATUDPRelayResolver()
	testResolver.listInterfaces = func() ([]hostInterfaceSnapshot, error) {
		atomic.AddInt32(&calls, 1)
		return []hostInterfaceSnapshot{{Name: "ens3", Flags: net.FlagUp, Addrs: []net.IP{net.ParseIP("10.5.0.15")}}}, nil
	}
	testResolver.fetchEndpoint = func(ctx context.Context, ep string) (string, error) {
		atomic.AddInt32(&calls, 1)
		return "45.33.32.10", nil
	}
	defaultAutoNATRelayResolver = testResolver
	defer func() { defaultAutoNATRelayResolver = origResolver }()

	ibSvc := &InboundService{}
	if err := ibSvc.AddInbound(&model.Inbound{
		UserId:         1,
		Remark:         "ss-only",
		Enable:         true,
		Port:           25100,
		Protocol:       model.Shadowsocks,
		Settings:       `{"method":"aes-256-gcm","password":"testpassword","network":"tcp,udp"}`,
		StreamSettings: `{"network":"tcp","security":"none"}`,
		Tag:            "inbound-25100",
		Sniffing:       `{}`,
	}); err != nil {
		t.Fatalf("AddInbound failed: %v", err)
	}

	xraySvc := &XrayService{}
	if _, err := xraySvc.GetXrayConfig(); err != nil {
		t.Fatalf("GetXrayConfig failed: %v", err)
	}
	if atomic.LoadInt32(&calls) != 0 {
		t.Fatalf("expected 0 NAT resolver calls when no eligible SOCKS/Mixed inbound exists, got %d", calls)
	}
}
