package service

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/torr9522/n6-ui/database/model"
	"github.com/torr9522/n6-ui/logger"
	"github.com/torr9522/n6-ui/xray"
)

const (
	defaultAutoNATPublicIPCacheTTL      = 5 * time.Minute
	defaultAutoNATPublicIPNegativeTTL   = 2 * time.Minute
	defaultAutoNATPerEndpointTimeout    = 2500 * time.Millisecond
	defaultAutoNATTotalResolutionBudget = 4 * time.Second
	defaultAutoNATMaxResponseBytes      = 128
)

var defaultAutoNATPublicIPEndpoints = []string{
	"https://api64.ipify.org",
	"https://ipv4.icanhazip.com",
	"https://ifconfig.me/ip",
}

var ignoredAutoNATInterfacePrefixes = []string{
	"lo",
	"docker",
	"br-",
	"veth",
	"virbr",
	"cni",
	"flannel",
	"cali",
	"kube",
	"tun",
	"tap",
	"wg",
	"tailscale",
	"zt",
	"utun",
	"podman",
	"lxc",
	"dummy",
	"cilium",
	"weave",
}

var nonGlobalIPv4CIDRs = mustParseIPv4CIDRs([]string{
	"0.0.0.0/8",
	"10.0.0.0/8",
	"100.64.0.0/10",
	"127.0.0.0/8",
	"169.254.0.0/16",
	"172.16.0.0/12",
	"192.0.0.0/24",
	"192.0.2.0/24",
	"192.88.99.0/24",
	"192.168.0.0/16",
	"198.18.0.0/15",
	"198.51.100.0/24",
	"203.0.113.0/24",
	"224.0.0.0/4",
	"240.0.0.0/4",
})

var privateOrCGNATIPv4CIDRs = mustParseIPv4CIDRs([]string{
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"100.64.0.0/10",
})

func mustParseIPv4CIDRs(raw []string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(raw))
	for _, s := range raw {
		_, n, err := net.ParseCIDR(s)
		if err != nil {
			panic(err)
		}
		out = append(out, n)
	}
	return out
}

type hostInterfaceSnapshot struct {
	Name  string
	Flags net.Flags
	Addrs []net.IP
}

type hostNATClassification struct {
	HasGlobalPublicIPv4 bool
	HasPrivateIPv4      bool
	Fingerprint         string
}

type autoNATRelayCacheEntry struct {
	ip          string
	fingerprint string
	expiresAt   time.Time
}

type autoNATRelayInFlight struct {
	done chan struct{}
	ip   string
}

type autoNATUDPRelayResolver struct {
	mu                 sync.Mutex
	cache              autoNATRelayCacheEntry
	inFlight           *autoNATRelayInFlight
	endpoints          []string
	positiveTTL        time.Duration
	negativeTTL        time.Duration
	perEndpointTimeout time.Duration
	totalBudget        time.Duration
	now                func() time.Time
	listInterfaces     func() ([]hostInterfaceSnapshot, error)
	fetchEndpoint      func(ctx context.Context, endpoint string) (string, error)
}

func newAutoNATUDPRelayResolver() *autoNATUDPRelayResolver {
	r := &autoNATUDPRelayResolver{
		endpoints:          append([]string(nil), defaultAutoNATPublicIPEndpoints...),
		positiveTTL:        defaultAutoNATPublicIPCacheTTL,
		negativeTTL:        defaultAutoNATPublicIPNegativeTTL,
		perEndpointTimeout: defaultAutoNATPerEndpointTimeout,
		totalBudget:        defaultAutoNATTotalResolutionBudget,
		now:                time.Now,
		listInterfaces:     collectHostInterfaces,
	}
	r.fetchEndpoint = r.defaultFetchEndpoint
	return r
}

var defaultAutoNATRelayResolver = newAutoNATUDPRelayResolver()

func collectHostInterfaces() ([]hostInterfaceSnapshot, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	snaps := make([]hostInterfaceSnapshot, 0, len(ifaces))
	for _, iface := range ifaces {
		addrs, addrErr := iface.Addrs()
		if addrErr != nil {
			continue
		}
		ips := make([]net.IP, 0, len(addrs))
		for _, a := range addrs {
			switch v := a.(type) {
			case *net.IPNet:
				if v != nil && v.IP != nil {
					ips = append(ips, v.IP)
				}
			case *net.IPAddr:
				if v != nil && v.IP != nil {
					ips = append(ips, v.IP)
				}
			}
		}
		snaps = append(snaps, hostInterfaceSnapshot{
			Name:  iface.Name,
			Flags: iface.Flags,
			Addrs: ips,
		})
	}
	return snaps, nil
}

func isIgnoredAutoNATInterface(name string, flags net.Flags) bool {
	if flags&net.FlagUp == 0 || flags&net.FlagLoopback != 0 {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, prefix := range ignoredAutoNATInterfacePrefixes {
		if lower == prefix || strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func isGlobalPublicIPv4(ip net.IP) bool {
	if ip == nil {
		return false
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	for _, cidr := range nonGlobalIPv4CIDRs {
		if cidr.Contains(ip4) {
			return false
		}
	}
	return true
}

func isPrivateOrCGNATIPv4(ip net.IP) bool {
	if ip == nil {
		return false
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	for _, cidr := range privateOrCGNATIPv4CIDRs {
		if cidr.Contains(ip4) {
			return true
		}
	}
	return false
}

// parseGlobalPublicIPv4 strictly validates a canonical public unicast IPv4 address.
func parseGlobalPublicIPv4(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 64 {
		return "", false
	}
	if strings.ContainsAny(trimmed, " \t\r\n<>/:;\"'\\") {
		return "", false
	}
	parsed := net.ParseIP(trimmed)
	if parsed == nil {
		return "", false
	}
	ip4 := parsed.To4()
	if ip4 == nil || ip4.String() != trimmed {
		return "", false
	}
	if !isGlobalPublicIPv4(ip4) {
		return "", false
	}
	return ip4.String(), true
}

func classifyHostInterfaces(ifaces []hostInterfaceSnapshot) hostNATClassification {
	var res hostNATClassification
	privSet := make(map[string]struct{})
	for _, iface := range ifaces {
		if isIgnoredAutoNATInterface(iface.Name, iface.Flags) {
			continue
		}
		for _, ip := range iface.Addrs {
			ip4 := ip.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsUnspecified() || ip4.IsLinkLocalUnicast() {
				continue
			}
			if isGlobalPublicIPv4(ip4) {
				res.HasGlobalPublicIPv4 = true
			} else if isPrivateOrCGNATIPv4(ip4) {
				res.HasPrivateIPv4 = true
				privSet[ip4.String()] = struct{}{}
			}
		}
	}
	if len(privSet) > 0 {
		list := make([]string, 0, len(privSet))
		for s := range privSet {
			list = append(list, s)
		}
		sort.Strings(list)
		res.Fingerprint = strings.Join(list, ",")
	}
	return res
}

func isWildcardSocksListen(listen string) bool {
	switch strings.TrimSpace(listen) {
	case "", "0.0.0.0", "::", "[::]":
		return true
	default:
		return false
	}
}

func isEligibleForAutoNATUDPRelay(inbound *model.Inbound) bool {
	if inbound == nil || !inbound.Enable {
		return false
	}
	if inbound.Protocol != model.Socks && inbound.Protocol != model.Mixed {
		return false
	}
	if !isWildcardSocksListen(inbound.Listen) {
		return false
	}
	raw := strings.TrimSpace(inbound.Settings)
	if raw == "" {
		return false
	}
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return false
	}
	if !normalizeSocksUDPValue(m["udp"]) {
		return false
	}
	if ipVal, ok := m["ip"].(string); ok && strings.TrimSpace(ipVal) != "" {
		return false
	}
	return true
}

func (r *autoNATUDPRelayResolver) defaultFetchEndpoint(ctx context.Context, endpoint string) (string, error) {
	dialer := &net.Dialer{
		Timeout:   r.perEndpointTimeout,
		KeepAlive: -1,
	}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(dctx context.Context, _, addr string) (net.Conn, error) {
			return dialer.DialContext(dctx, "tcp4", addr)
		},
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
		TLSHandshakeTimeout: r.perEndpointTimeout,
		DisableKeepAlives:   true,
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		Timeout:   r.perEndpointTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "x-ui-nat-relay-probe/1.0")

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, defaultAutoNATMaxResponseBytes))
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func (r *autoNATUDPRelayResolver) probePublicIPv4(ctx context.Context) (string, string) {
	if len(r.endpoints) == 0 {
		return "", "no endpoints configured"
	}
	budgetCtx, cancel := context.WithTimeout(ctx, r.totalBudget)
	defer cancel()

	type probeRes struct {
		ip  string
		err error
	}
	runOne := func(ep string) probeRes {
		epCtx, epCancel := context.WithTimeout(budgetCtx, r.perEndpointTimeout)
		defer epCancel()
		raw, err := r.fetchEndpoint(epCtx, ep)
		if err != nil {
			return probeRes{err: err}
		}
		ip, ok := parseGlobalPublicIPv4(raw)
		if !ok {
			return probeRes{err: fmt.Errorf("invalid public IPv4 candidate")}
		}
		return probeRes{ip: ip}
	}

	initialCount := 2
	if len(r.endpoints) < initialCount {
		initialCount = len(r.endpoints)
	}
	results := make([]probeRes, initialCount)
	var wg sync.WaitGroup
	for i := 0; i < initialCount; i++ {
		wg.Add(1)
		go func(idx int, ep string) {
			defer wg.Done()
			results[idx] = runOne(ep)
		}(i, r.endpoints[i])
	}
	wg.Wait()

	valid := make([]string, 0, len(r.endpoints))
	for _, res := range results {
		if res.err == nil && res.ip != "" {
			valid = append(valid, res.ip)
		}
	}

	if len(valid) >= 2 {
		if valid[0] == valid[1] {
			return valid[0], "consensus"
		}
		return "", "conflicting public IPv4 responses across endpoints (multi-egress or unstable exit)"
	}

	for i := initialCount; i < len(r.endpoints); i++ {
		if budgetCtx.Err() != nil {
			break
		}
		res := runOne(r.endpoints[i])
		if res.err == nil && res.ip != "" {
			if len(valid) == 1 {
				if valid[0] == res.ip {
					return res.ip, "consensus-fallback"
				}
				return "", "conflicting public IPv4 responses across endpoints (multi-egress or unstable exit)"
			}
			valid = append(valid, res.ip)
			if i+1 >= len(r.endpoints) {
				return res.ip, "single-endpoint-fallback"
			}
		}
	}

	if len(valid) == 1 {
		return valid[0], "single-endpoint-fallback"
	}
	return "", "all public IPv4 endpoints failed"
}

// Resolve returns a verified public IPv4 ONLY when the host has no direct global public IPv4
// on non-virtual interfaces and holds at least one private/CGNAT IPv4 (1:1 NAT candidate).
func (r *autoNATUDPRelayResolver) Resolve(ctx context.Context) string {
	ifaces, err := r.listInterfaces()
	if err != nil {
		logger.Warningf("auto NAT SOCKS UDP relay: failed to inspect host interfaces: %v", err)
		return ""
	}
	cls := classifyHostInterfaces(ifaces)
	if cls.HasGlobalPublicIPv4 || !cls.HasPrivateIPv4 {
		return ""
	}

	now := r.now()
	r.mu.Lock()
	if r.cache.fingerprint == cls.Fingerprint && now.Before(r.cache.expiresAt) {
		ip := r.cache.ip
		r.mu.Unlock()
		return ip
	}
	if r.inFlight != nil {
		flight := r.inFlight
		r.mu.Unlock()
		<-flight.done
		return flight.ip
	}
	flight := &autoNATRelayInFlight{done: make(chan struct{})}
	r.inFlight = flight
	r.mu.Unlock()

	ip, reason := r.probePublicIPv4(ctx)

	ttl := r.positiveTTL
	if ip == "" {
		ttl = r.negativeTTL
		logger.Warningf("auto NAT SOCKS UDP relay: skipped automatic public IPv4 injection (%s); keeping native Xray behavior", reason)
	} else {
		logger.Infof("auto NAT SOCKS UDP relay: resolved public IPv4 %s (%s)", ip, reason)
	}

	finishTime := r.now()
	r.mu.Lock()
	r.cache = autoNATRelayCacheEntry{
		ip:          ip,
		fingerprint: cls.Fingerprint,
		expiresAt:   finishTime.Add(ttl),
	}
	flight.ip = ip
	close(flight.done)
	r.inFlight = nil
	r.mu.Unlock()

	return ip
}

func (r *autoNATUDPRelayResolver) ResetCache() {
	r.mu.Lock()
	r.cache = autoNATRelayCacheEntry{}
	r.mu.Unlock()
}

func injectRuntimeSocksRelayIP(settingsJSON []byte, relayIP string) ([]byte, bool) {
	if strings.TrimSpace(relayIP) == "" || len(settingsJSON) == 0 {
		return settingsJSON, false
	}
	var m map[string]interface{}
	if err := json.Unmarshal(settingsJSON, &m); err != nil {
		return settingsJSON, false
	}
	if !normalizeSocksUDPValue(m["udp"]) {
		return settingsJSON, false
	}
	if existing, ok := m["ip"].(string); ok && strings.TrimSpace(existing) != "" {
		return settingsJSON, false
	}
	m["ip"] = relayIP
	encoded, err := json.Marshal(m)
	if err != nil {
		return settingsJSON, false
	}
	return encoded, true
}

func applyAutoNATUDPRelayToConfigs(ctx context.Context, resolver *autoNATUDPRelayResolver, inbounds []*model.Inbound, configs []xray.InboundConfig) {
	if resolver == nil || len(inbounds) == 0 || len(inbounds) != len(configs) {
		return
	}
	eligibleIndices := make([]int, 0)
	for i, ib := range inbounds {
		if isEligibleForAutoNATUDPRelay(ib) {
			eligibleIndices = append(eligibleIndices, i)
		}
	}
	if len(eligibleIndices) == 0 {
		return
	}
	resolvedIP := resolver.Resolve(ctx)
	if resolvedIP == "" {
		return
	}
	for _, idx := range eligibleIndices {
		if updated, ok := injectRuntimeSocksRelayIP([]byte(configs[idx].Settings), resolvedIP); ok {
			configs[idx].Settings = updated
		}
	}
}
