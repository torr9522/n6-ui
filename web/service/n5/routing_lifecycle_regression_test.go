package n5

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"github.com/torr9522/n6-ui/database"
	"github.com/torr9522/n6-ui/database/model"
	n5model "github.com/torr9522/n6-ui/database/model/n5"
	"github.com/torr9522/n6-ui/util/json_util"
	"github.com/torr9522/n6-ui/xray"
)

func createRegressionInbound(t *testing.T, port int, remark string, enable bool) *model.Inbound {
	t.Helper()
	inbound := &model.Inbound{
		UserId:         1,
		Remark:         remark,
		Enable:         enable,
		Listen:         "",
		Port:           port,
		Protocol:       model.Socks,
		Settings:       `{"auth":"noauth","udp":true}`,
		StreamSettings: `{}`,
		Tag:            fmt.Sprintf("inbound-%d", port),
		Sniffing:       `{"enabled":true,"destOverride":["http","tls"]}`,
	}
	if err := database.GetDB().Create(inbound).Error; err != nil {
		t.Fatalf("create inbound failed: %v", err)
	}
	if !enable {
		// GORM bool default/zero handling safeguard
		if err := database.GetDB().Model(inbound).Update("enable", false).Error; err != nil {
			t.Fatalf("disable inbound failed: %v", err)
		}
		inbound.Enable = false
	}
	return inbound
}

func createRegressionEgress(t *testing.T, name string, port int, enabled bool) *n5model.Egress {
	t.Helper()
	svc := &EgressService{}
	rec, err := svc.Create(&n5model.Egress{
		Name:         name,
		Protocol:     "socks",
		Enabled:      true,
		OutboundJSON: fmt.Sprintf(`{"protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":%d}]}}`, port),
	})
	if err != nil {
		t.Fatalf("create egress %s failed: %v", name, err)
	}
	if !enabled {
		rec.Enabled = false
		if _, err := svc.Update(rec); err != nil {
			t.Fatalf("disable egress %s failed: %v", name, err)
		}
	}
	return rec
}

func findRuleForInboundTag(t *testing.T, cfg *xray.Config, inboundTag string) []map[string]interface{} {
	t.Helper()
	if cfg == nil || len(cfg.RouterConfig) == 0 {
		return nil
	}
	var router map[string]interface{}
	if err := json.Unmarshal(cfg.RouterConfig, &router); err != nil {
		t.Fatalf("unmarshal router config failed: %v", err)
	}
	rawRules, _ := router["rules"].([]interface{})
	var out []map[string]interface{}
	for _, r := range rawRules {
		m, ok := r.(map[string]interface{})
		if !ok {
			continue
		}
		tags, _ := m["inboundTag"].([]interface{})
		for _, tag := range tags {
			if s, ok := tag.(string); ok && s == inboundTag {
				out = append(out, m)
			}
		}
	}
	return out
}

func hasBlackholeOutbound(t *testing.T, cfg *xray.Config) bool {
	t.Helper()
	var outbounds []map[string]interface{}
	if err := json.Unmarshal(cfg.OutboundConfigs, &outbounds); err != nil {
		t.Fatalf("unmarshal outbounds failed: %v", err)
	}
	for _, ob := range outbounds {
		if ob["tag"] == InvalidTargetBlockOutboundTag && ob["protocol"] == "blackhole" {
			return true
		}
	}
	return false
}

func TestBUG01_EgressDeleteAndDisableReferenceProtection(t *testing.T) {
	initTestDB(t)
	egressSvc := &EgressService{}
	policySvc := &TrafficPolicyService{}
	poolSvc := &EgressPoolService{}

	in1 := createRegressionInbound(t, 41001, "in-ref-1", true)
	in2 := createRegressionInbound(t, 41002, "in-ref-2", true)
	egDefault := createRegressionEgress(t, "eg-default", 42001, true)
	egRule := createRegressionEgress(t, "eg-rule", 42002, true)
	egPoolMember := createRegressionEgress(t, "eg-pool-member", 42003, true)
	egPoolFallback := createRegressionEgress(t, "eg-pool-fallback", 42004, true)
	egFree := createRegressionEgress(t, "eg-free", 42005, true)

	policy, err := policySvc.Create(&n5model.TrafficPolicy{
		Name:              "ref-policy",
		Enabled:           true,
		DefaultTargetType: targetTypeEgress,
		DefaultTargetId:   egDefault.Id,
	})
	if err != nil {
		t.Fatalf("create policy failed: %v", err)
	}
	if _, err := policySvc.AddRule(&n5model.TrafficPolicyRule{
		PolicyId:   policy.Id,
		RuleType:   "domain",
		MatchMode:  "suffix",
		MatchValue: "openai.com",
		TargetType: targetTypeEgress,
		TargetId:   egRule.Id,
		Enabled:    true,
		SortOrder:  1,
	}); err != nil {
		t.Fatalf("add rule failed: %v", err)
	}
	if _, err := policySvc.BindInboundPolicy(in1.Id, policy.Id); err != nil {
		t.Fatalf("bind inbound failed: %v", err)
	}

	pool, err := poolSvc.Create(&n5model.EgressPool{
		Name:               "ref-pool",
		Strategy:           "random",
		Enabled:            true,
		FallbackType: targetTypeEgress,
		FallbackTargetId:   egPoolFallback.Id,
	})
	if err != nil {
		t.Fatalf("create pool failed: %v", err)
	}
	if _, err := poolSvc.AddMember(pool.Id, egPoolMember.Id, 1, 1); err != nil {
		t.Fatalf("add pool member failed: %v", err)
	}
	_ = in2

	// All 4 referenced egresses must reject BOTH Delete and Disable (Update enabled=false).
	for _, eg := range []*n5model.Egress{egDefault, egRule, egPoolMember, egPoolFallback} {
		if err := egressSvc.Delete(eg.Id); err == nil {
			t.Fatalf("expected delete of referenced egress %s to fail", eg.Name)
		}
		cp := *eg
		cp.Enabled = false
		if _, err := egressSvc.Update(&cp); err == nil {
			t.Fatalf("expected disable of referenced egress %s to fail", eg.Name)
		}
		// Editing remark while keeping enabled=true must still succeed!
		cp2 := *eg
		cp2.Remark = "updated-remark"
		if _, err := egressSvc.Update(&cp2); err != nil {
			t.Fatalf("expected non-disabling update of referenced egress %s to succeed: %v", eg.Name, err)
		}
	}

	// Unreferenced egress can be disabled and deleted freely.
	egFree.Enabled = false
	if _, err := egressSvc.Update(egFree); err != nil {
		t.Fatalf("expected disable of unreferenced egress to succeed: %v", err)
	}
	if err := egressSvc.Delete(egFree.Id); err != nil {
		t.Fatalf("expected delete of unreferenced egress to succeed: %v", err)
	}
}

func TestBUG01_ReverseValidationBlocksDisabledOrMissingTargets(t *testing.T) {
	initTestDB(t)
	policySvc := &TrafficPolicyService{}
	poolSvc := &EgressPoolService{}

	egEnabled := createRegressionEgress(t, "eg-ok", 42010, true)
	egDisabled := createRegressionEgress(t, "eg-off", 42011, false)

	// 1. Policy default target = disabled egress -> reject
	if _, err := policySvc.Create(&n5model.TrafficPolicy{
		Name: "p-bad-default", Enabled: true, DefaultTargetType: targetTypeEgress, DefaultTargetId: egDisabled.Id,
	}); err == nil {
		t.Fatal("expected policy create with disabled egress default target to fail")
	}

	// 2. Policy rule target = disabled egress -> reject
	pGood, err := policySvc.Create(&n5model.TrafficPolicy{
		Name: "p-good", Enabled: true, DefaultTargetType: targetTypeEgress, DefaultTargetId: egEnabled.Id,
	})
	if err != nil {
		t.Fatalf("create good policy failed: %v", err)
	}
	if _, err := policySvc.AddRule(&n5model.TrafficPolicyRule{
		PolicyId: pGood.Id, RuleType: "domain", MatchMode: "suffix", MatchValue: "example.com",
		TargetType: targetTypeEgress, TargetId: egDisabled.Id, Enabled: true, SortOrder: 1,
	}); err == nil {
		t.Fatal("expected add rule with disabled egress to fail")
	}

	// 3. Policy update to disabled egress -> reject
	pGood.DefaultTargetId = egDisabled.Id
	if _, err := policySvc.UpdatePolicy(pGood); err == nil {
		t.Fatal("expected update policy to disabled egress to fail")
	}

	// 4. Pool fallback target = disabled egress -> reject
	if _, err := poolSvc.Create(&n5model.EgressPool{
		Name: "pool-bad-fb", Strategy: "random", Enabled: true,
		FallbackType: targetTypeEgress, FallbackTargetId: egDisabled.Id,
	}); err == nil {
		t.Fatal("expected pool create with disabled fallback egress to fail")
	}

	// 5. Pool member = disabled egress -> reject
	pool, err := poolSvc.Create(&n5model.EgressPool{Name: "pool-ok", Strategy: "random", Enabled: true})
	if err != nil {
		t.Fatalf("create pool failed: %v", err)
	}
	if _, err := poolSvc.AddMember(pool.Id, egDisabled.Id, 1, 1); err == nil {
		t.Fatal("expected add disabled egress to pool to fail")
	}
}

func TestBUG01_And_EgressPool_RuntimeIsolationToBlackholeNeverDirect(t *testing.T) {
	initTestDB(t)
	policySvc := &TrafficPolicyService{}
	poolSvc := &EgressPoolService{}
	ext := &XrayMergeService{}

	inNormal := createRegressionInbound(t, 41101, "in-normal", true)
	inBadEgress := createRegressionInbound(t, 41102, "in-bad-egress", true)
	inBadRuleEgress := createRegressionInbound(t, 41103, "in-bad-rule", true)
	inBadPoolEmpty := createRegressionInbound(t, 41104, "in-pool-empty", true)
	inBadPoolDisabled := createRegressionInbound(t, 41105, "in-pool-disabled", true)
	inPoolWithFallback := createRegressionInbound(t, 41106, "in-pool-fb", true)
	inPoolBadFallback := createRegressionInbound(t, 41107, "in-pool-bad-fb", true)

	egGood := createRegressionEgress(t, "eg-good", 42101, true)
	egGood2 := createRegressionEgress(t, "eg-good-2", 42102, true)
	egCorrupt := createRegressionEgress(t, "eg-corrupt", 42103, true)
	egDeleted := createRegressionEgress(t, "eg-deleted-later", 42104, true)
	egDisabledLater := createRegressionEgress(t, "eg-disabled-later", 42105, true)
	egPoolMemberOff := createRegressionEgress(t, "eg-pool-off", 42106, true)

	// 1. Normal inbound -> egGood
	pNorm, _ := policySvc.Create(&n5model.TrafficPolicy{Name: "p-norm", Enabled: true, DefaultTargetType: targetTypeEgress, DefaultTargetId: egGood.Id})
	_, _ = policySvc.BindInboundPolicy(inNormal.Id, pNorm.Id)

	// 2. Corrupt JSON egress inbound -> egCorrupt
	pCorrupt, _ := policySvc.Create(&n5model.TrafficPolicy{Name: "p-corrupt", Enabled: true, DefaultTargetType: targetTypeEgress, DefaultTargetId: egCorrupt.Id})
	_, _ = policySvc.BindInboundPolicy(inBadEgress.Id, pCorrupt.Id)

	// 3. Policy with deleted rule egress & disabled default egress
	pMixed, _ := policySvc.Create(&n5model.TrafficPolicy{Name: "p-mixed", Enabled: true, DefaultTargetType: targetTypeEgress, DefaultTargetId: egDisabledLater.Id})
	_, _ = policySvc.AddRule(&n5model.TrafficPolicyRule{
		PolicyId: pMixed.Id, RuleType: "domain", MatchMode: "suffix", MatchValue: "muse.ai",
		TargetType: targetTypeEgress, TargetId: egDeleted.Id, Enabled: true, SortOrder: 1,
	})
	_, _ = policySvc.BindInboundPolicy(inBadRuleEgress.Id, pMixed.Id)

	// 4. Empty pool (no members, no fallback)
	poolEmpty, _ := poolSvc.Create(&n5model.EgressPool{Name: "pool-empty", Strategy: "random", Enabled: true})
	pPoolEmpty, _ := policySvc.Create(&n5model.TrafficPolicy{Name: "p-pool-empty", Enabled: true, DefaultTargetType: targetTypePool, DefaultTargetId: poolEmpty.Id})
	_, _ = policySvc.BindInboundPolicy(inBadPoolEmpty.Id, pPoolEmpty.Id)

	// 5. Disabled pool
	poolDis, _ := poolSvc.Create(&n5model.EgressPool{Name: "pool-dis", Strategy: "random", Enabled: true})
	pPoolDis, _ := policySvc.Create(&n5model.TrafficPolicy{Name: "p-pool-dis", Enabled: true, DefaultTargetType: targetTypePool, DefaultTargetId: poolDis.Id})
	_, _ = policySvc.BindInboundPolicy(inBadPoolDisabled.Id, pPoolDis.Id)

	// 6. Pool whose only member is disabled, WITH valid fallback egGood2
	poolFb, _ := poolSvc.Create(&n5model.EgressPool{
		Name: "pool-fb", Strategy: "random", Enabled: true,
		FallbackType: targetTypeEgress, FallbackTargetId: egGood2.Id,
	})
	_, _ = poolSvc.AddMember(poolFb.Id, egPoolMemberOff.Id, 1, 1)
	pPoolFb, _ := policySvc.Create(&n5model.TrafficPolicy{Name: "p-pool-fb", Enabled: true, DefaultTargetType: targetTypePool, DefaultTargetId: poolFb.Id})
	_, _ = policySvc.BindInboundPolicy(inPoolWithFallback.Id, pPoolFb.Id)

	// 7. Pool with no active member and disabled fallback -> must block, NEVER direct
	poolBadFb, _ := poolSvc.Create(&n5model.EgressPool{
		Name: "pool-bad-fb", Strategy: "random", Enabled: true,
		FallbackType: targetTypeEgress, FallbackTargetId: egDisabledLater.Id,
	})
	pPoolBadFb, _ := policySvc.Create(&n5model.TrafficPolicy{Name: "p-pool-bad-fb", Enabled: true, DefaultTargetType: targetTypePool, DefaultTargetId: poolBadFb.Id})
	_, _ = policySvc.BindInboundPolicy(inPoolBadFallback.Id, pPoolBadFb.Id)

	// Simulate historical DB corruption / forced DB changes
	database.GetDB().Model(&n5model.Egress{}).Where("id = ?", egCorrupt.Id).Update("outbound_json", "{not-valid-json")
	database.GetDB().Delete(&n5model.Egress{}, egDeleted.Id)
	database.GetDB().Model(&n5model.Egress{}).Where("id = ?", egDisabledLater.Id).Update("enabled", false)
	database.GetDB().Model(&n5model.Egress{}).Where("id = ?", egPoolMemberOff.Id).Update("enabled", false)
	database.GetDB().Model(&n5model.EgressPool{}).Where("id = ?", poolDis.Id).Update("enabled", false)

	base := &xray.Config{
		InboundConfigs: []xray.InboundConfig{
			{Tag: inNormal.Tag},
			{Tag: inBadEgress.Tag},
			{Tag: inBadRuleEgress.Tag},
			{Tag: inBadPoolEmpty.Tag},
			{Tag: inBadPoolDisabled.Tag},
			{Tag: inPoolWithFallback.Tag},
			{Tag: inPoolBadFallback.Tag},
		},
		OutboundConfigs: json_util.RawMessage(`[{"tag":"direct","protocol":"freedom"}]`),
		RouterConfig:    json_util.RawMessage(`{"domainStrategy":"AsIs","rules":[]}`),
	}

	res, err := ext.MergeWithMeta(base)
	var merged *xray.Config
	if res != nil { merged = res.Config }
	if err != nil {
		t.Fatalf("expected MergeWithMeta to isolate bad egresses/pools instead of crashing global config, got err: %v", err)
	}
	if res == nil || !hasBlackholeOutbound(t, merged) {
		t.Fatal("expected blackhole outbound n5-invalid-target-block to be injected")
	}

	// Verify normal inbound still routes to egGood!
	normRules := findRuleForInboundTag(t, merged, inNormal.Tag)
	if len(normRules) != 1 || normRules[0]["outboundTag"] != egGood.Tag {
		t.Fatalf("normal inbound affected by broken egresses: %#v", normRules)
	}

	// Verify pool with valid fallback routes to egGood2!
	fbRules := findRuleForInboundTag(t, merged, inPoolWithFallback.Tag)
	if len(fbRules) != 1 || fbRules[0]["outboundTag"] != egGood2.Tag {
		t.Fatalf("expected pool fallback to route to %s, got %#v", egGood2.Tag, fbRules)
	}

	// Verify ALL broken egress / pool inbounds route ONLY to blackhole, NEVER direct!
	for _, badTag := range []string{inBadEgress.Tag, inBadRuleEgress.Tag, inBadPoolEmpty.Tag, inBadPoolDisabled.Tag, inPoolBadFallback.Tag} {
		rules := findRuleForInboundTag(t, merged, badTag)
		if len(rules) == 0 {
			t.Fatalf("expected isolated blackhole rule for %s, got none (would leak to direct!)", badTag)
		}
		for _, r := range rules {
			if r["outboundTag"] != InvalidTargetBlockOutboundTag {
				t.Fatalf("broken target %s leaked to %v instead of blackhole", badTag, r["outboundTag"])
			}
		}
	}
}

func TestBUG04_DisabledAndSkippedInboundsEmitNoDeadRoutingTags(t *testing.T) {
	initTestDB(t)
	policySvc := &TrafficPolicyService{}
	ext := &XrayMergeService{}

	inEnabled := createRegressionInbound(t, 41201, "in-enabled", true)
	inDisabled := createRegressionInbound(t, 41202, "in-disabled", false)
	inSkippedByBase := createRegressionInbound(t, 41203, "in-skipped-invalid-transport", true)
	eg := createRegressionEgress(t, "eg-b04", 42201, true)

	for _, inb := range []*model.Inbound{inEnabled, inDisabled, inSkippedByBase} {
		p, err := policySvc.Create(&n5model.TrafficPolicy{
			Name: "p-" + inb.Remark, Enabled: true, DefaultTargetType: targetTypeEgress, DefaultTargetId: eg.Id,
		})
		if err != nil {
			t.Fatalf("create policy failed: %v", err)
		}
		if _, err := policySvc.BindInboundPolicy(inb.Id, p.Id); err != nil {
			t.Fatalf("bind failed: %v", err)
		}
	}

	// Base config contains ONLY inEnabled (inSkippedByBase simulated as skipped by xray.go invalid transport filter).
	base := &xray.Config{
		InboundConfigs:  []xray.InboundConfig{{Tag: inEnabled.Tag}},
		OutboundConfigs: json_util.RawMessage(`[{"tag":"direct","protocol":"freedom"}]`),
		RouterConfig:    json_util.RawMessage(`{"domainStrategy":"AsIs","rules":[]}`),
	}
	res1, err := ext.MergeWithMeta(base)
	var merged *xray.Config
	if res1 != nil { merged = res1.Config }
	if err != nil {
		t.Fatalf("MergeWithMeta failed: %v", err)
	}
	if len(findRuleForInboundTag(t, merged, inEnabled.Tag)) != 1 {
		t.Fatal("expected enabled inbound rule to exist")
	}
	if len(findRuleForInboundTag(t, merged, inDisabled.Tag)) != 0 {
		t.Fatal("disabled inbound must NOT emit routing rule")
	}
	if len(findRuleForInboundTag(t, merged, inSkippedByBase.Tag)) != 0 {
		t.Fatal("inbound missing from merged.InboundConfigs must NOT emit routing rule")
	}

	// Re-enable inDisabled and verify binding was preserved in DB and restores automatically!
	if err := database.GetDB().Model(&model.Inbound{}).Where("id = ?", inDisabled.Id).Update("enable", true).Error; err != nil {
		t.Fatalf("re-enable inbound failed: %v", err)
	}
	base2 := &xray.Config{
		InboundConfigs:  []xray.InboundConfig{{Tag: inEnabled.Tag}, {Tag: inDisabled.Tag}},
		OutboundConfigs: json_util.RawMessage(`[{"tag":"direct","protocol":"freedom"}]`),
		RouterConfig:    json_util.RawMessage(`{"domainStrategy":"AsIs","rules":[]}`),
	}
	res2, err := ext.MergeWithMeta(base2)
	var merged2 *xray.Config
	if res2 != nil { merged2 = res2.Config }
	if err != nil {
		t.Fatalf("MergeWithMeta after re-enable failed: %v", err)
	}
	if len(findRuleForInboundTag(t, merged2, inDisabled.Tag)) != 1 {
		t.Fatal("expected re-enabled inbound to automatically restore its routing rule")
	}
}

func TestBUG03_ConcurrentEgressDeleteVsPolicyCreate100Rounds(t *testing.T) {
	initTestDB(t)
	egressSvc := &EgressService{}
	policySvc := &TrafficPolicyService{}

	var bothSucceeded int64
	var busyErrors int64
	for round := 0; round < 100; round++ {
		eg := createRegressionEgress(t, fmt.Sprintf("race-eg-%d", round), 43000+round, true)
		var wg sync.WaitGroup
		var delErr, createErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			delErr = egressSvc.Delete(eg.Id)
		}()
		go func() {
			defer wg.Done()
			_, createErr = policySvc.Create(&n5model.TrafficPolicy{
				Name:              fmt.Sprintf("race-pol-%d", round),
				Enabled:           true,
				DefaultTargetType: targetTypeEgress,
				DefaultTargetId:   eg.Id,
			})
		}()
		wg.Wait()

		if delErr != nil && strings.Contains(strings.ToLower(delErr.Error()), "locked") {
			atomic.AddInt64(&busyErrors, 1)
		}
		if createErr != nil && strings.Contains(strings.ToLower(createErr.Error()), "locked") {
			atomic.AddInt64(&busyErrors, 1)
		}
		if delErr == nil && createErr == nil {
			atomic.AddInt64(&bothSucceeded, 1)
		}
	}

	if busyErrors > 0 {
		t.Fatalf("encountered %d SQLite database locked errors across 100 concurrent rounds", busyErrors)
	}
	if bothSucceeded > 0 {
		t.Fatalf("TOCTOU race violation: delete and bind both succeeded in %d/100 rounds", bothSucceeded)
	}

	// Verify zero dangling policy -> egress references remain in DB.
	var dangling int64
	if err := database.GetDB().Raw(`
		SELECT COUNT(*) FROM n5_traffic_policies p
		WHERE p.default_target_type = 'egress' AND p.default_target_id > 0
		AND NOT EXISTS (SELECT 1 FROM n5_egresses e WHERE e.id = p.default_target_id)
	`).Scan(&dangling).Error; err != nil {
		t.Fatalf("dangling check failed: %v", err)
	}
	if dangling != 0 {
		t.Fatalf("found %d dangling egress references after 100 concurrent rounds", dangling)
	}
}
