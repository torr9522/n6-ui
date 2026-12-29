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
	"github.com/torr9522/n6-ui/util/common"
	"github.com/torr9522/n6-ui/xray"
)

const (
	defaultAutoNATPublicIPCacheTTL      = 5 * time.Minute
	defaultAutoNATConfirmDelay          = 15 * time.Second
	defaultAutoNATPerEndpointTimeout    = 1500 * time.Millisecond
	defaultAutoNATTotalResolutionBudget = 2000 * time.Millisecond
	defaultAutoNATMaxResponseBytes      = 128
	defaultAutoNATWarnDedupeInterval    = 30 * time.Minute
)

var defaultAutoNATFailureBackoffs = []time.Duration{
	30 * time.Second,
	60 * time.Second,
	120 * time.Second,
	300 * time.Second,
}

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

type autoNATApplyMeta struct {
	Eligible bool
	IP       string
}

type autoNATRelayInFlight struct {
	done   chan struct{}
	seq    uint64
	ip     string
	reason string
}

type autoNATUDPRelayResolver struct {
	mu                   sync.Mutex
	baseCtx              context.Context
	cache                autoNATRelayCacheEntry
	lastValidIP          string
	lastValidFingerprint string
	appliedIP            string
	appliedEligible      bool
	pendingIP            string
	pendingFingerprint   string
	pendingFirstAt       time.Time
	pendingProbeSeq      uint64
	probeSeq             uint64
	consecutiveFailures  int
	nextCheckAt          time.Time
	applyFailureCount    int
	applyRetryAt         time.Time
	lastApplyFailIP      string
	lastApplyFailWarnAt  time.Time
	lastCheckedFP        string
	lastWarnReason       string
	lastWarnAt           time.Time
	inFlight             *autoNATRelayInFlight

	endpoints          []string
	positiveTTL        time.Duration
	confirmDelay       time.Duration
	failureBackoffs    []time.Duration
	warnDedupeInterval time.Duration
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
		confirmDelay:       defaultAutoNATConfirmDelay,
		failureBackoffs:    append([]time.Duration(nil), defaultAutoNATFailureBackoffs...),
		warnDedupeInterval: defaultAutoNATWarnDedupeInterval,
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

// isCanonicalIPv4 matches frontend isValidIPv4 strictly (no IPv6, no leading zeros, no spaces/CIDR).
func isCanonicalIPv4(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return false
	}
	parsed := net.ParseIP(raw)
	if parsed == nil {
		return false
	}
	ip4 := parsed.To4()
	return ip4 != nil && ip4.String() == raw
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
	if !isCanonicalIPv4(trimmed) {
		return "", false
	}
	ip4 := net.ParseIP(trimmed).To4()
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

// validateAndNormalizeSocksSettings provides identical strict validation & unknown-field-preserving
// normalization for SOCKS5 and Mixed inbounds across both N5 and N6.
func validateAndNormalizeSocksSettings(rawSettings string, strict bool) (string, error) {
	trimmed := strings.TrimSpace(rawSettings)
	if trimmed == "" {
		return rawSettings, nil
	}
	var raw map[string]interface{}
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		if strict {
			return "", common.NewError("SOCKS/Mixed 配置 JSON 格式无效")
		}
		return rawSettings, nil
	}
	if raw == nil {
		if strict {
			return "", common.NewError("SOCKS/Mixed 配置不能为空")
		}
		return rawSettings, nil
	}

	// 1. Validate & normalize udp
	udp := true
	if rawUDP, exists := raw["udp"]; exists && rawUDP != nil {
		switch v := rawUDP.(type) {
		case bool:
			udp = v
		case string:
			switch strings.TrimSpace(strings.ToLower(v)) {
			case "1", "true", "yes", "on":
				udp = true
			case "0", "false", "no", "off", "":
				udp = false
			default:
				if strict {
					return "", common.NewError("SOCKS/Mixed udp 参数无效")
				}
				udp = true
			}
		case float64:
			udp = v != 0
		default:
			if strict {
				return "", common.NewError("SOCKS/Mixed udp 参数类型无效")
			}
			udp = true
		}
	}

	// 2. Validate & normalize accounts
	validAccountCount := 0
	if rawAccounts, exists := raw["accounts"]; exists && rawAccounts != nil {
		arr, ok := rawAccounts.([]interface{})
		if !ok {
			if strict {
				return "", common.NewError("SOCKS/Mixed accounts 必须是数组")
			}
		} else {
			for _, item := range arr {
				obj, ok := item.(map[string]interface{})
				if !ok {
					if strict {
						return "", common.NewError("SOCKS/Mixed 账号项格式无效")
					}
					continue
				}
				uRaw, hasU := obj["user"]
				pRaw, hasP := obj["pass"]
				u, uOK := uRaw.(string)
				p, pOK := pRaw.(string)
				if strict && ((hasU && uRaw != nil && !uOK) || (hasP && pRaw != nil && !pOK)) {
					return "", common.NewError("SOCKS/Mixed 用户名和密码必须是字符串")
				}
				if strings.TrimSpace(u) != "" && strings.TrimSpace(p) != "" {
					validAccountCount++
				}
			}
		}
	}

	// 3. Validate & normalize auth
	authStr := ""
	if rawAuth, exists := raw["auth"]; exists && rawAuth != nil {
		s, ok := rawAuth.(string)
		if !ok {
			if strict {
				return "", common.NewError("SOCKS/Mixed auth 参数类型无效")
			}
		} else {
			authStr = strings.TrimSpace(strings.ToLower(s))
			if strict && authStr != "" && authStr != "password" && authStr != "noauth" {
				return "", common.NewError("SOCKS/Mixed auth 仅支持 noauth 或 password")
			}
		}
	}
	auth := normalizeSocksAuth(authStr, validAccountCount > 0)
	if strict && auth == "password" && validAccountCount == 0 {
		return "", common.NewError("SOCKS/Mixed 密码认证模式下至少需要一个有效账号")
	}

	// 4. Validate & normalize ip (UDP Relay IP)
	ipStr := ""
	if rawIP, exists := raw["ip"]; exists && rawIP != nil {
		s, ok := rawIP.(string)
		if !ok {
			if strict {
				return "", common.NewError("UDP Relay IP 必须是字符串")
			}
		} else {
			ipStr = strings.TrimSpace(s)
		}
	}
	if udp && ipStr != "" {
		if !isCanonicalIPv4(ipStr) {
			if strict {
				return "", common.NewError("UDP Relay IP 必须是合法 IPv4 地址")
			}
		}
	}

	// 5. Write back canonicalized fields while preserving ALL unknown valid JSON fields
	raw["auth"] = auth
	raw["udp"] = udp
	if !udp || ipStr == "" {
		delete(raw, "ip")
	} else {
		raw["ip"] = ipStr
	}
	if auth != "password" {
		delete(raw, "accounts")
	}

	data, err := json.Marshal(raw)
	if err != nil {
		if strict {
			return "", err
		}
		return rawSettings, nil
	}
	return string(data), nil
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
	if len(valid) >= 2 && valid[0] == valid[1] {
		return valid[0], "consensus-2"
	}

	// Tie-break or recover with remaining endpoints
	for i := initialCount; i < len(r.endpoints); i++ {
		if budgetCtx.Err() != nil {
			break
		}
		res := runOne(r.endpoints[i])
		if res.err == nil && res.ip != "" {
			valid = append(valid, res.ip)
			counts := make(map[string]int, len(valid))
			for _, candidate := range valid {
				counts[candidate]++
				if counts[candidate] >= 2 {
					return candidate, "consensus-2-of-3"
				}
			}
		}
	}

	if len(valid) >= 2 {
		return "", fmt.Sprintf("conflicting public IPv4 responses (%s)", strings.Join(valid, ", "))
	}
	if len(valid) == 1 && len(r.endpoints) == 1 {
		return valid[0], "single-endpoint"
	}
	if len(valid) == 1 {
		return "", "insufficient consensus (only 1 endpoint succeeded)"
	}
	return "", "all public IPv4 endpoints failed"
}

func (r *autoNATUDPRelayResolver) currentFailureBackoffLocked() time.Duration {
	if len(r.failureBackoffs) == 0 {
		return 30 * time.Second
	}
	idx := r.consecutiveFailures - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(r.failureBackoffs) {
		idx = len(r.failureBackoffs) - 1
	}
	return r.failureBackoffs[idx]
}

func (r *autoNATUDPRelayResolver) maybeLogFailureLocked(now time.Time, reason string, preservedIP string) {
	if reason == r.lastWarnReason && !r.lastWarnAt.IsZero() && now.Sub(r.lastWarnAt) < r.warnDedupeInterval {
		return
	}
	r.lastWarnReason = reason
	r.lastWarnAt = now
	if preservedIP != "" {
		logger.Warningf("auto NAT SOCKS UDP relay: public IPv4 refresh failed (%s); preserving last valid public IPv4 %s", reason, preservedIP)
	} else {
		logger.Warningf("auto NAT SOCKS UDP relay: skipped automatic public IPv4 injection (%s); keeping native Xray behavior", reason)
	}
}

func (r *autoNATUDPRelayResolver) SetBaseContext(ctx context.Context) {
	r.mu.Lock()
	r.baseCtx = ctx
	r.mu.Unlock()
}

func SetAutoNATBaseContext(ctx context.Context) {
	defaultAutoNATRelayResolver.SetBaseContext(ctx)
}

func (r *autoNATUDPRelayResolver) runSingleFlightProbe(ctx context.Context) (string, string, uint64) {
	r.mu.Lock()
	if r.inFlight != nil {
		flight := r.inFlight
		r.mu.Unlock()
		select {
		case <-flight.done:
			return flight.ip, flight.reason, flight.seq
		case <-ctx.Done():
			return "", "context canceled", 0
		}
	}
	r.probeSeq++
	seq := r.probeSeq
	flight := &autoNATRelayInFlight{done: make(chan struct{}), seq: seq}
	r.inFlight = flight
	baseCtx := r.baseCtx
	r.mu.Unlock()

	probeParent := baseCtx
	if probeParent == nil {
		probeParent = context.Background()
	}
	go func() {
		ip, reason := r.probePublicIPv4(probeParent)
		r.mu.Lock()
		flight.ip = ip
		flight.reason = reason
		close(flight.done)
		r.inFlight = nil
		r.mu.Unlock()
	}()

	select {
	case <-flight.done:
		return flight.ip, flight.reason, flight.seq
	case <-ctx.Done():
		return "", "context canceled", 0
	}
}

func (r *autoNATUDPRelayResolver) backoffForCountLocked(failures int) time.Duration {
	if len(r.failureBackoffs) == 0 {
		return 30 * time.Second
	}
	idx := failures - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(r.failureBackoffs) {
		idx = len(r.failureBackoffs) - 1
	}
	return r.failureBackoffs[idx]
}

// applyProbeResultLocked is the single unified state machine shared by foreground Resolve()
// and background CheckAndRefresh().
func (r *autoNATUDPRelayResolver) applyProbeResultLocked(
	cls hostNATClassification,
	ip string,
	reason string,
	probeSeq uint64,
	finishTime time.Time,
) (effectiveIP string, shouldRestart bool) {
	r.lastCheckedFP = cls.Fingerprint

	if ip == "" {
		preserved := ""
		if r.lastValidIP != "" && r.lastValidFingerprint == cls.Fingerprint {
			preserved = r.lastValidIP
		}
		if reason == "context canceled" {
			return preserved, false
		}
		r.consecutiveFailures++
		backoff := r.backoffForCountLocked(r.consecutiveFailures)
		r.maybeLogFailureLocked(finishTime, reason, preserved)
		r.cache = autoNATRelayCacheEntry{
			ip:          preserved,
			fingerprint: cls.Fingerprint,
			expiresAt:   finishTime.Add(backoff),
		}
		r.nextCheckAt = finishTime.Add(backoff)
		return preserved, false
	}

	r.consecutiveFailures = 0
	r.lastWarnReason = ""
	r.lastWarnAt = time.Time{}

	if r.lastValidIP == "" || r.lastValidFingerprint != cls.Fingerprint {
		r.lastValidIP = ip
		r.lastValidFingerprint = cls.Fingerprint
		r.pendingIP = ""
		r.pendingFingerprint = ""
		r.pendingFirstAt = time.Time{}
		r.pendingProbeSeq = 0
		r.cache = autoNATRelayCacheEntry{
			ip:          ip,
			fingerprint: cls.Fingerprint,
			expiresAt:   finishTime.Add(r.positiveTTL),
		}
		r.nextCheckAt = finishTime.Add(r.positiveTTL)
		logger.Infof("auto NAT SOCKS UDP relay: resolved public IPv4 %s (%s)", ip, reason)
		return ip, r.appliedIP != ip
	}

	if ip == r.lastValidIP {
		r.pendingIP = ""
		r.pendingFingerprint = ""
		r.pendingFirstAt = time.Time{}
		r.pendingProbeSeq = 0
		r.cache = autoNATRelayCacheEntry{
			ip:          ip,
			fingerprint: cls.Fingerprint,
			expiresAt:   finishTime.Add(r.positiveTTL),
		}
		r.nextCheckAt = finishTime.Add(r.positiveTTL)
		return ip, r.appliedIP != ip
	}

	if r.pendingIP == ip && r.pendingFingerprint == cls.Fingerprint {
		if probeSeq != 0 && probeSeq != r.pendingProbeSeq && !r.pendingFirstAt.IsZero() && finishTime.Sub(r.pendingFirstAt) >= r.confirmDelay {
			oldIP := r.lastValidIP
			r.lastValidIP = ip
			r.lastValidFingerprint = cls.Fingerprint
			r.pendingIP = ""
			r.pendingFingerprint = ""
			r.pendingFirstAt = time.Time{}
			r.pendingProbeSeq = 0
			r.applyFailureCount = 0
			r.applyRetryAt = time.Time{}
			r.lastApplyFailIP = ""
			r.cache = autoNATRelayCacheEntry{
				ip:          ip,
				fingerprint: cls.Fingerprint,
				expiresAt:   finishTime.Add(r.positiveTTL),
			}
			r.nextCheckAt = finishTime.Add(r.positiveTTL)
			if r.appliedIP != ip {
				logger.Infof("auto NAT SOCKS UDP relay: confirmed public IPv4 change %s -> %s (%s); scheduling config apply", oldIP, ip, reason)
				return ip, true
			}
			return ip, false
		}
		confirmDue := r.pendingFirstAt.Add(r.confirmDelay)
		if confirmDue.Before(finishTime) {
			confirmDue = finishTime.Add(r.confirmDelay)
		}
		r.cache = autoNATRelayCacheEntry{
			ip:          r.lastValidIP,
			fingerprint: cls.Fingerprint,
			expiresAt:   confirmDue,
		}
		r.nextCheckAt = confirmDue
		return r.lastValidIP, false
	}

	r.pendingIP = ip
	r.pendingFingerprint = cls.Fingerprint
	r.pendingFirstAt = finishTime
	r.pendingProbeSeq = probeSeq
	confirmDue := finishTime.Add(r.confirmDelay)
	r.cache = autoNATRelayCacheEntry{
		ip:          r.lastValidIP,
		fingerprint: cls.Fingerprint,
		expiresAt:   confirmDue,
	}
	r.nextCheckAt = confirmDue
	logger.Infof("auto NAT SOCKS UDP relay: detected candidate public IPv4 change %s -> %s; awaiting confirmation in %s", r.lastValidIP, ip, r.confirmDelay)
	return r.lastValidIP, false
}

func (r *autoNATUDPRelayResolver) Resolve(ctx context.Context) string {
	ifaces, err := r.listInterfaces()
	if err != nil {
		logger.Warningf("auto NAT SOCKS UDP relay: failed to inspect host interfaces: %v", err)
		return ""
	}
	cls := classifyHostInterfaces(ifaces)
	if cls.HasGlobalPublicIPv4 || !cls.HasPrivateIPv4 {
		r.mu.Lock()
		r.clearNATStateLocked()
		r.mu.Unlock()
		return ""
	}

	now := r.now()
	r.mu.Lock()
	if r.cache.fingerprint == cls.Fingerprint && now.Before(r.cache.expiresAt) {
		ip := r.cache.ip
		r.mu.Unlock()
		return ip
	}
	if r.lastValidFingerprint != "" && r.lastValidFingerprint != cls.Fingerprint {
		r.lastValidIP = ""
		r.lastValidFingerprint = ""
		r.pendingIP = ""
		r.pendingFingerprint = ""
		r.pendingFirstAt = time.Time{}
		r.pendingProbeSeq = 0
	}
	r.mu.Unlock()

	ip, reason, seq := r.runSingleFlightProbe(ctx)
	finishTime := r.now()

	r.mu.Lock()
	defer r.mu.Unlock()
	effectiveIP, _ := r.applyProbeResultLocked(cls, ip, reason, seq, finishTime)
	return effectiveIP
}

func (r *autoNATUDPRelayResolver) clearNATStateLocked() {
	r.cache = autoNATRelayCacheEntry{}
	r.lastValidIP = ""
	r.lastValidFingerprint = ""
	r.pendingIP = ""
	r.pendingFingerprint = ""
	r.pendingFirstAt = time.Time{}
	r.pendingProbeSeq = 0
	r.consecutiveFailures = 0
	r.nextCheckAt = time.Time{}
	r.applyFailureCount = 0
	r.applyRetryAt = time.Time{}
	r.lastApplyFailIP = ""
	r.lastApplyFailWarnAt = time.Time{}
	r.lastCheckedFP = ""
	r.lastWarnReason = ""
	r.lastWarnAt = time.Time{}
}

func (r *autoNATUDPRelayResolver) recordAppliedState(eligible bool, ip string) {
	r.mu.Lock()
	r.appliedEligible = eligible
	r.appliedIP = ip
	if !eligible {
		r.pendingIP = ""
		r.pendingFingerprint = ""
		r.pendingFirstAt = time.Time{}
		r.pendingProbeSeq = 0
		r.consecutiveFailures = 0
		r.nextCheckAt = time.Time{}
		r.applyFailureCount = 0
		r.applyRetryAt = time.Time{}
		r.lastApplyFailIP = ""
		r.lastApplyFailWarnAt = time.Time{}
	} else if ip != "" && ip == r.lastValidIP {
		r.applyFailureCount = 0
		r.applyRetryAt = time.Time{}
		r.lastApplyFailIP = ""
		r.lastApplyFailWarnAt = time.Time{}
	}
	r.mu.Unlock()
}

func (r *autoNATUDPRelayResolver) recordApplyFailure(targetIP string) {
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if targetIP != r.lastApplyFailIP {
		r.applyFailureCount = 0
		r.lastApplyFailIP = targetIP
	}
	r.applyFailureCount++
	backoff := r.backoffForCountLocked(r.applyFailureCount)
	r.applyRetryAt = now.Add(backoff)
	if r.lastApplyFailWarnAt.IsZero() || now.Sub(r.lastApplyFailWarnAt) >= r.warnDedupeInterval {
		r.lastApplyFailWarnAt = now
		logger.Warningf("auto NAT SOCKS UDP relay: config apply for %q failed; backing off automatic retry for %s (applied=%q)", targetIP, backoff, r.appliedIP)
	}
}

func (r *autoNATUDPRelayResolver) AppliedState() autoNATApplyMeta {
	r.mu.Lock()
	defer r.mu.Unlock()
	return autoNATApplyMeta{
		Eligible: r.appliedEligible,
		IP:       r.appliedIP,
	}
}

func (r *autoNATUDPRelayResolver) CheckAndRefresh(ctx context.Context, hasEligibleFn func() (bool, error), triggerRestartFn func()) bool {
	if ctx.Err() != nil {
		return false
	}
	eligible, err := hasEligibleFn()
	if err != nil {
		return false
	}
	if !eligible {
		r.mu.Lock()
		r.appliedEligible = false
		r.appliedIP = ""
		r.pendingIP = ""
		r.pendingFingerprint = ""
		r.pendingFirstAt = time.Time{}
		r.pendingProbeSeq = 0
		r.consecutiveFailures = 0
		r.nextCheckAt = time.Time{}
		r.applyFailureCount = 0
		r.applyRetryAt = time.Time{}
		r.lastApplyFailIP = ""
		r.mu.Unlock()
		return false
	}

	ifaces, err := r.listInterfaces()
	if err != nil {
		return false
	}
	cls := classifyHostInterfaces(ifaces)
	if cls.HasGlobalPublicIPv4 || !cls.HasPrivateIPv4 {
		r.mu.Lock()
		hadInjected := r.appliedIP != ""
		r.clearNATStateLocked()
		r.mu.Unlock()
		if hadInjected {
			stillEligible, chkErr := hasEligibleFn()
			if chkErr == nil && stillEligible && triggerRestartFn != nil {
				triggerRestartFn()
				return true
			}
		}
		return false
	}

	now := r.now()
	r.mu.Lock()
	fpChanged := r.lastCheckedFP != "" && r.lastCheckedFP != cls.Fingerprint
	if fpChanged && r.lastValidFingerprint != "" && r.lastValidFingerprint != cls.Fingerprint {
		r.lastValidIP = ""
		r.lastValidFingerprint = ""
		r.pendingIP = ""
		r.pendingFingerprint = ""
		r.pendingFirstAt = time.Time{}
		r.pendingProbeSeq = 0
	}

	needApplyRetry := !fpChanged && r.lastValidIP != "" && r.lastValidFingerprint == cls.Fingerprint && r.appliedIP != r.lastValidIP
	if needApplyRetry && (r.applyRetryAt.IsZero() || !now.Before(r.applyRetryAt)) {
		r.applyRetryAt = now.Add(r.backoffForCountLocked(r.applyFailureCount + 1))
		r.mu.Unlock()
		stillEligible, chkErr := hasEligibleFn()
		if chkErr == nil && stillEligible && triggerRestartFn != nil {
			triggerRestartFn()
			return true
		}
		return false
	}

	if !fpChanged && !r.nextCheckAt.IsZero() && now.Before(r.nextCheckAt) {
		r.mu.Unlock()
		return false
	}
	r.mu.Unlock()

	ip, reason, seq := r.runSingleFlightProbe(ctx)
	finishTime := r.now()

	r.mu.Lock()
	_, shouldRestart := r.applyProbeResultLocked(cls, ip, reason, seq, finishTime)
	if shouldRestart && !r.applyRetryAt.IsZero() && finishTime.Before(r.applyRetryAt) {
		shouldRestart = false
	}
	r.mu.Unlock()

	if shouldRestart {
		stillEligible, chkErr := hasEligibleFn()
		if chkErr == nil && stillEligible && triggerRestartFn != nil {
			triggerRestartFn()
			return true
		}
	}
	return false
}

func (r *autoNATUDPRelayResolver) ResetCache() {
	r.mu.Lock()
	r.clearNATStateLocked()
	r.appliedIP = ""
	r.appliedEligible = false
	r.mu.Unlock()
}

func injectRuntimeSocksRelayIP(rawSettings []byte, relayIP string) ([]byte, bool) {
	if relayIP == "" || len(rawSettings) == 0 {
		return rawSettings, false
	}
	var m map[string]interface{}
	if err := json.Unmarshal(rawSettings, &m); err != nil || m == nil {
		return rawSettings, false
	}
	if !normalizeSocksUDPValue(m["udp"]) {
		return rawSettings, false
	}
	if existing, ok := m["ip"].(string); ok && strings.TrimSpace(existing) != "" {
		return rawSettings, false
	}
	m["ip"] = relayIP
	encoded, err := json.Marshal(m)
	if err != nil {
		return rawSettings, false
	}
	return encoded, true
}

func applyAutoNATUDPRelayToConfigs(ctx context.Context, resolver *autoNATUDPRelayResolver, inbounds []*model.Inbound, configs []xray.InboundConfig) autoNATApplyMeta {
	if resolver == nil {
		resolver = defaultAutoNATRelayResolver
	}
	if len(inbounds) == 0 || len(configs) == 0 {
		return autoNATApplyMeta{Eligible: false, IP: ""}
	}
	eligibleIndices := make([]int, 0)
	for i := 0; i < len(inbounds) && i < len(configs); i++ {
		if isEligibleForAutoNATUDPRelay(inbounds[i]) {
			eligibleIndices = append(eligibleIndices, i)
		}
	}
	if len(eligibleIndices) == 0 {
		return autoNATApplyMeta{Eligible: false, IP: ""}
	}
	relayIP := resolver.Resolve(ctx)
	if relayIP == "" {
		return autoNATApplyMeta{Eligible: true, IP: ""}
	}
	for _, idx := range eligibleIndices {
		if updated, ok := injectRuntimeSocksRelayIP(configs[idx].Settings, relayIP); ok {
			configs[idx].Settings = updated
		}
	}
	return autoNATApplyMeta{Eligible: true, IP: relayIP}
}

func CheckAutoNATUDPRelay(ctx context.Context) bool {
	inboundSvc := InboundService{}
	xraySvc := XrayService{}
	return defaultAutoNATRelayResolver.CheckAndRefresh(
		ctx,
		func() (bool, error) {
			return inboundSvc.HasAutoNATSocksInbound()
		},
		func() {
			xraySvc.SetToNeedRestart()
		},
	)
}
