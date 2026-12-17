package service

import (
	"encoding/json"
	"github.com/torr9522/n6-ui/database"
	legacyModel "github.com/torr9522/n6-ui/database/model"
	n5model "github.com/torr9522/n6-ui/database/model/n5"
	n5service "github.com/torr9522/n6-ui/web/service/n5"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func enableN5ExtensionForTest(t *testing.T) {
	t.Helper()
	settingSvc := &SettingService{}
	if err := settingSvc.setString("n5XrayExtensionEnable", "true"); err != nil {
		t.Fatalf("enable n5 extension failed: %v", err)
	}
}

func createTestEgress(t *testing.T, name string) *n5model.Egress {
	t.Helper()
	egressSvc := &n5service.EgressService{}
	egress, err := egressSvc.Create(&n5model.Egress{
		Name:         name,
		Protocol:     "socks",
		Enabled:      true,
		OutboundJSON: `{"protocol":"socks","settings":{"servers":[{"address":"10.220.1.2","port":10801}]}}`,
	})
	if err != nil {
		t.Fatalf("create egress %s failed: %v", name, err)
	}
	return egress
}

func createTestInbound(t *testing.T, port int, proto legacyModel.Protocol, settings string, stream string) *legacyModel.Inbound {
	t.Helper()
	inb := &legacyModel.Inbound{
		UserId:         1,
		Remark:         string(proto),
		Enable:         true,
		Port:           port,
		Protocol:       proto,
		Settings:       settings,
		StreamSettings: stream,
		Tag:            "inbound-" + string(proto) + "-" + itoaSimple(port),
		Sniffing:       `{}`,
	}
	if err := database.GetDB().Create(inb).Error; err != nil {
		t.Fatalf("create inbound %d failed: %v", port, err)
	}
	return inb
}

func itoaSimple(v int) string {
	if v == 0 {
		return "0"
	}
	buf := [20]byte{}
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

func getRoutingRules(t *testing.T) []map[string]interface{} {
	t.Helper()
	xraySvc := &XrayService{}
	cfg, err := xraySvc.GetXrayConfig()
	if err != nil {
		t.Fatalf("GetXrayConfig failed: %v", err)
	}
	raw := make(map[string]interface{})
	if err := json.Unmarshal(cfg.RouterConfig, &raw); err != nil {
		t.Fatalf("unmarshal router config failed: %v", err)
	}
	rulesRaw, _ := raw["rules"].([]interface{})
	rules := make([]map[string]interface{}, 0, len(rulesRaw))
	for _, item := range rulesRaw {
		m := item.(map[string]interface{})
		// Assert no empty inboundTag slice rule exists
		if itags, exists := m["inboundTag"]; exists {
			sl, _ := itags.([]interface{})
			if len(sl) == 0 {
				t.Fatalf("found empty inboundTag rule: %#v", m)
			}
		}
		rules = append(rules, m)
	}
	return rules
}

func ruleHasInboundTag(rule map[string]interface{}, target string) bool {
	itags, _ := rule["inboundTag"].([]interface{})
	for _, item := range itags {
		if s, ok := item.(string); ok && s == target {
			return true
		}
	}
	return false
}

func findRuleIndex(rules []map[string]interface{}, pred func(map[string]interface{}) bool) int {
	for i, r := range rules {
		if pred(r) {
			return i
		}
	}
	return -1
}

func TestDokodemoAndTunnelRoutingPriorityAndFallback(t *testing.T) {
	initServiceTestDB(t)
	enableN5ExtensionForTest(t)

	egressA := createTestEgress(t, "egress-a")
	egressB := createTestEgress(t, "egress-b")
	policySvc := &n5service.TrafficPolicyService{}

	// 1. Unbound Dokodemo & Unbound Tunnel + ordinary SOCKS proxy
	dokoUnbound := createTestInbound(t, 35001, legacyModel.Dokodemo, `{"address":"127.0.0.1","port":39089,"network":"tcp,udp"}`, `{}`)
	tunnelUnbound := createTestInbound(t, 35002, legacyModel.Tunnel, `{"address":"10.0.0.2","port":39089,"network":"tcp,udp"}`, `{}`)
	socksProxy := createTestInbound(t, 35003, legacyModel.Socks, `{"auth":"noauth","udp":true}`, `{}`)

	rules := getRoutingRules(t)
	apiIdx := findRuleIndex(rules, func(r map[string]interface{}) bool { return r["outboundTag"] == "api" })
	dokoFreeIdx := findRuleIndex(rules, func(r map[string]interface{}) bool { return r["outboundTag"] == dokodemoFreedomTag })
	privIdx := findRuleIndex(rules, func(r map[string]interface{}) bool {
		if r["outboundTag"] != "blocked" {
			return false
		}
		ips, _ := r["ip"].([]interface{})
		return len(ips) > 0 && ips[0] == "geoip:private"
	})
	if apiIdx != 0 {
		t.Fatalf("expected api rule at index 0, got %d", apiIdx)
	}
	if dokoFreeIdx <= apiIdx || dokoFreeIdx >= privIdx {
		t.Fatalf("expected dokodemo-freedom (%d) after api (%d) and before geoip:private (%d)", dokoFreeIdx, apiIdx, privIdx)
	}
	if !ruleHasInboundTag(rules[dokoFreeIdx], dokoUnbound.Tag) || !ruleHasInboundTag(rules[dokoFreeIdx], tunnelUnbound.Tag) {
		t.Fatalf("expected unbound dokodemo & tunnel in dokodemo-freedom rule: %#v", rules[dokoFreeIdx])
	}
	if ruleHasInboundTag(rules[dokoFreeIdx], socksProxy.Tag) {
		t.Fatalf("ordinary socks proxy must not be in dokodemo-freedom rule")
	}

	// 2. Bind Dokodemo to policyA (domain + IP -> egressA, default -> egressB)
	//    Bind Tunnel to policyB (domain -> egressB, NO default -> must fallback to dokodemo-freedom!)
	//    Bind Socks to policySocks (default -> egressA -> must stay AFTER geoip:private!)
	polA, err := policySvc.Create(&n5model.TrafficPolicy{
		Name: "doko-pol-a", Enabled: true, DefaultTargetType: "egress", DefaultTargetId: egressB.Id,
	})
	if err != nil { t.Fatalf("create polA: %v", err) }
	if _, err := policySvc.AddRule(&n5model.TrafficPolicyRule{
		PolicyId: polA.Id, RuleType: "domain", MatchMode: "exact", MatchValue: "dom-a.test",
		TargetType: "egress", TargetId: egressA.Id, Enabled: true,
	}); err != nil { t.Fatalf("add domain rule: %v", err) }
	if _, err := policySvc.AddRule(&n5model.TrafficPolicyRule{
		PolicyId: polA.Id, RuleType: "ip", MatchMode: "cidr", MatchValue: "11.220.3.10/32",
		TargetType: "egress", TargetId: egressA.Id, Enabled: true,
	}); err != nil { t.Fatalf("add ip rule: %v", err) }
	_, err = policySvc.BindInboundPolicy(dokoUnbound.Id, polA.Id)
	if err != nil { t.Fatalf("bind doko: %v", err) }

	polB, err := policySvc.Create(&n5model.TrafficPolicy{
		Name: "tunnel-pol-b-nodef", Enabled: true,
	})
	if err != nil { t.Fatalf("create polB: %v", err) }
	if _, err := policySvc.AddRule(&n5model.TrafficPolicyRule{
		PolicyId: polB.Id, RuleType: "domain", MatchMode: "exact", MatchValue: "dom-b.test",
		TargetType: "egress", TargetId: egressB.Id, Enabled: true,
	}); err != nil { t.Fatalf("add tunnel domain rule: %v", err) }
	if _, err := policySvc.BindInboundPolicy(tunnelUnbound.Id, polB.Id); err != nil { t.Fatalf("bind tunnel: %v", err) }

	polSocks, err := policySvc.Create(&n5model.TrafficPolicy{
		Name: "socks-pol", Enabled: true, DefaultTargetType: "egress", DefaultTargetId: egressA.Id,
	})
	if err != nil { t.Fatalf("create polSocks: %v", err) }
	if _, err := policySvc.BindInboundPolicy(socksProxy.Id, polSocks.Id); err != nil { t.Fatalf("bind socks: %v", err) }

	rules = getRoutingRules(t)
	apiIdx = findRuleIndex(rules, func(r map[string]interface{}) bool { return r["outboundTag"] == "api" })
	dokoDomIdx := findRuleIndex(rules, func(r map[string]interface{}) bool { return ruleHasInboundTag(r, dokoUnbound.Tag) && r["domain"] != nil && r["outboundTag"] == egressA.Tag })
	dokoIPIdx := findRuleIndex(rules, func(r map[string]interface{}) bool { return ruleHasInboundTag(r, dokoUnbound.Tag) && r["ip"] != nil && r["outboundTag"] == egressA.Tag })
	dokoDefIdx := findRuleIndex(rules, func(r map[string]interface{}) bool { return ruleHasInboundTag(r, dokoUnbound.Tag) && r["domain"] == nil && r["ip"] == nil && r["outboundTag"] == egressB.Tag })
	tunnelDomIdx := findRuleIndex(rules, func(r map[string]interface{}) bool { return ruleHasInboundTag(r, tunnelUnbound.Tag) && r["domain"] != nil && r["outboundTag"] == egressB.Tag })
	dokoFreeIdx = findRuleIndex(rules, func(r map[string]interface{}) bool { return r["outboundTag"] == dokodemoFreedomTag })
	privIdx = findRuleIndex(rules, func(r map[string]interface{}) bool {
		ips, _ := r["ip"].([]interface{})
		return r["outboundTag"] == "blocked" && len(ips) > 0 && ips[0] == "geoip:private"
	})
	socksRuleIdx := findRuleIndex(rules, func(r map[string]interface{}) bool { return ruleHasInboundTag(r, socksProxy.Tag) && r["outboundTag"] == egressA.Tag })

	if apiIdx != 0 { t.Fatalf("api rule must stay at index 0, got %d", apiIdx) }
	if dokoDomIdx < 0 || dokoIPIdx < 0 || dokoDefIdx < 0 || tunnelDomIdx < 0 {
		t.Fatalf("missing expected dokodemo/tunnel rules: dom=%d ip=%d def=%d tunDom=%d", dokoDomIdx, dokoIPIdx, dokoDefIdx, tunnelDomIdx)
	}
	if !(apiIdx < dokoDomIdx && dokoDomIdx < dokoIPIdx && dokoIPIdx < dokoDefIdx && dokoDefIdx < dokoFreeIdx && tunnelDomIdx < dokoFreeIdx && dokoFreeIdx < privIdx) {
		t.Fatalf("invalid dokodemo/tunnel rule order: api=%d dom=%d ip=%d def=%d tunDom=%d free=%d priv=%d", apiIdx, dokoDomIdx, dokoIPIdx, dokoDefIdx, tunnelDomIdx, dokoFreeIdx, privIdx)
	}
	// Multi-inbound isolation & zero dead tag: dokoUnbound has default rule so must NOT be in dokodemo-freedom; tunnelUnbound has NO default so MUST stay in dokodemo-freedom!
	if ruleHasInboundTag(rules[dokoFreeIdx], dokoUnbound.Tag) {
		t.Fatalf("dokoUnbound has default egress rule and should not remain as dead tag in dokodemo-freedom: %#v", rules[dokoFreeIdx])
	}
	if !ruleHasInboundTag(rules[dokoFreeIdx], tunnelUnbound.Tag) {
		t.Fatalf("tunnelUnbound has no default rule and must stay in dokodemo-freedom fallback: %#v", rules[dokoFreeIdx])
	}
	// Ordinary proxy must remain AFTER geoip:private -> blocked!
	if socksRuleIdx <= privIdx {
		t.Fatalf("ordinary proxy rule (%d) must remain AFTER geoip:private (%d)", socksRuleIdx, privIdx)
	}

	// 3. When BOTH doko & tunnel have default egress policies, dokodemo-freedom rule must be omitted completely (no empty inboundTag rule!)
	polB.DefaultTargetType = "egress"
	polB.DefaultTargetId = egressB.Id
	if _, err := policySvc.UpdatePolicy(polB); err != nil { t.Fatalf("update polB default: %v", err) }
	rules = getRoutingRules(t)
	if idx := findRuleIndex(rules, func(r map[string]interface{}) bool { return r["outboundTag"] == dokodemoFreedomTag }); idx != -1 {
		t.Fatalf("expected dokodemo-freedom rule omitted when all dokodemo/tunnel inbounds have default target, found at %d: %#v", idx, rules[idx])
	}

	// 4. Disable policy A -> dokoUnbound immediately falls back to dokodemo-freedom direct!
	if _, err := policySvc.DisablePolicy(polA.Id); err != nil { t.Fatalf("disable polA: %v", err) }
	rules = getRoutingRules(t)
	dokoFreeIdx = findRuleIndex(rules, func(r map[string]interface{}) bool { return r["outboundTag"] == dokodemoFreedomTag })
	if dokoFreeIdx < 0 || !ruleHasInboundTag(rules[dokoFreeIdx], dokoUnbound.Tag) {
		t.Fatalf("disabled policy should restore dokoUnbound to dokodemo-freedom fallback")
	}
	if ruleHasInboundTag(rules[dokoFreeIdx], tunnelUnbound.Tag) {
		t.Fatalf("tunnelUnbound still has enabled default policy and should not leak into dokodemo-freedom")
	}

	// 5. Re-enable polA then delete binding -> dokoUnbound restores dokodemo-freedom direct!
	if _, err := policySvc.EnablePolicy(polA.Id); err != nil { t.Fatalf("re-enable polA: %v", err) }
	if err := policySvc.UnbindInboundPolicy(dokoUnbound.Id); err != nil { t.Fatalf("unbind doko: %v", err) }
	rules = getRoutingRules(t)
	dokoFreeIdx = findRuleIndex(rules, func(r map[string]interface{}) bool { return r["outboundTag"] == dokodemoFreedomTag })
	if dokoFreeIdx < 0 || !ruleHasInboundTag(rules[dokoFreeIdx], dokoUnbound.Tag) {
		t.Fatalf("deleted binding should restore dokoUnbound to dokodemo-freedom fallback")
	}

	// 6. Optional real xray run -test validation when fixed xray binary is available
	if xrayBin := os.Getenv("XUI_TEST_XRAY_BIN"); xrayBin != "" {
		xraySvc := &XrayService{}
		cfg, err := xraySvc.GetXrayConfig()
		if err != nil { t.Fatalf("GetXrayConfig for xray -test: %v", err) }
		cfg.LogConfig = []byte(`{"loglevel":"warning"}`)
		data, err := json.MarshalIndent(cfg, "", "  ")
		if err != nil { t.Fatalf("marshal cfg: %v", err) }
		cfgFile := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(cfgFile, data, 0600); err != nil { t.Fatalf("write cfg: %v", err) }
		cmd := exec.Command(xrayBin, "run", "-test", "-c", cfgFile)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("xray run -test failed: %v\n%s", err, string(out))
		}
	}
}
