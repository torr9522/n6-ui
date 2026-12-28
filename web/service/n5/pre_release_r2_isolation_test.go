package n5

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"github.com/torr9522/n6-ui/database"
	"github.com/torr9522/n6-ui/database/model"
	n5model "github.com/torr9522/n6-ui/database/model/n5"
	"github.com/torr9522/n6-ui/util/json_util"
	"github.com/torr9522/n6-ui/xray"
)

func setupR2N5TestDB(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "r2_n5.db")
	if err := database.InitDB(dbPath); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}
	return dbPath
}

func TestNEW_P1_04_AdvancedAPIProtectsSimpleRuleGroups(t *testing.T) {
	setupR2N5TestDB(t)
	tpSvc := &TrafficPolicyService{}
	egSvc := &EgressService{}
	eg, err := egSvc.Create(&n5model.Egress{
		Name: "OUT-P104", Protocol: "socks", Enabled: true,
		OutboundJSON: `{"protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":18401}]}}`,
	})
	if err != nil {
		t.Fatalf("create egress: %v", err)
	}
	// Create a simple rule group policy directly (as simple service does)
	grpPol, err := tpSvc.Create(&n5model.TrafficPolicy{
		Name: "AI", Remark: "n5-simple-group|type=ai|uid=builtin:ai", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create group policy: %v", err)
	}

	// Advanced API MUST reject rule add / policy update / policy delete on n5-simple-group|!
	if _, err := tpSvc.AddRuleFromAdvanced(&n5model.TrafficPolicyRule{
		PolicyId: grpPol.Id, RuleType: "domain", MatchMode: "suffix", MatchValue: "bypass.test",
		TargetType: "egress", TargetId: eg.Id, Enabled: true,
	}); err == nil {
		t.Fatalf("NEW-P1-04 REGRESSION: AddRuleFromAdvanced mutated n5-simple-group| policy")
	}
	if err := tpSvc.DeletePolicyFromAdvanced(grpPol.Id); err == nil {
		t.Fatalf("NEW-P1-04 REGRESSION: DeletePolicyFromAdvanced deleted n5-simple-group| policy")
	}

	// Ordinary advanced policy MUST still work normally!
	ordPol, err := tpSvc.Create(&n5model.TrafficPolicy{Name: "ORD-POL", Remark: "user advanced", Enabled: true})
	if err != nil {
		t.Fatalf("ordinary Create failed: %v", err)
	}
	if _, err := tpSvc.AddRuleFromAdvanced(&n5model.TrafficPolicyRule{
		PolicyId: ordPol.Id, RuleType: "domain", MatchMode: "suffix", MatchValue: "ord.test",
		TargetType: "egress", TargetId: eg.Id, Enabled: true,
	}); err != nil {
		t.Fatalf("ordinary AddRuleFromAdvanced failed: %v", err)
	}
}

func TestNEW_P1_05_SQLiteWriteContentionZeroUserErrors(t *testing.T) {
	setupR2N5TestDB(t)
	database.ResetSQLiteContentionStats()

	// Verify journal_mode remains delete (single-file x-ui.db backup compatibility) and busy_timeout=10000
	var jMode string
	var bTimeout int
	database.GetDB().Raw("PRAGMA journal_mode;").Scan(&jMode)
	database.GetDB().Raw("PRAGMA busy_timeout;").Scan(&bTimeout)
	if jMode != "delete" {
		t.Fatalf("expected journal_mode=delete, got %q", jMode)
	}
	if bTimeout < 5000 {
		t.Fatalf("expected busy_timeout>=5000, got %d", bTimeout)
	}

	// Seed 20 inbounds
	for i := 0; i < 20; i++ {
		ib := &model.Inbound{
			UserId: 1, Remark: fmt.Sprintf("IB-%d", i), Enable: true, Port: 35000 + i,
			Protocol: model.Socks, Settings: `{}`, StreamSettings: `{}`, Tag: fmt.Sprintf("inbound-%d", 35000+i),
		}
		if err := database.GetDB().Create(ib).Error; err != nil {
			t.Fatalf("seed inbound: %v", err)
		}
	}

	// Hammer concurrent writers (simulating XrayTrafficJob + History writes + Policy writes) for 100 rounds
	var wg sync.WaitGroup
	var errCount int64
	mergeSvc := &XrayMergeService{}
	tpSvc := &TrafficPolicyService{}
	baseCfg := &xray.Config{OutboundConfigs: json_util.RawMessage(`[{"tag":"direct","protocol":"freedom","settings":{}}]`)}

	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			if err := database.WithWriteLock(func() error {
				return database.GetDB().Model(&model.Inbound{}).Where("port = ?", 35000+(i%20)).UpdateColumn("up", i+1).Error
			}); err != nil {
				atomic.AddInt64(&errCount, 1)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 50; i++ {
			res, err := mergeSvc.MergeWithMeta(baseCfg)
			if err != nil {
				atomic.AddInt64(&errCount, 1)
				continue
			}
			if err := mergeSvc.UpdateHistoryStatus(res.HistoryID, XrayHistoryStatusApplied(), nil); err != nil {
				atomic.AddInt64(&errCount, 1)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			p, err := tpSvc.Create(&n5model.TrafficPolicy{Name: fmt.Sprintf("CONC-%d", i), Enabled: true})
			if err != nil {
				atomic.AddInt64(&errCount, 1)
				continue
			}
			if err := tpSvc.DeletePolicy(p.Id); err != nil {
				atomic.AddInt64(&errCount, 1)
			}
		}
	}()
	wg.Wait()

	if errCount != 0 {
		t.Fatalf("NEW-P1-05 REGRESSION: encountered %d user-visible SQLite errors under concurrent load", errCount)
	}
}

func TestNEW_P2_02_BlackholeTagCollisionWithBaseFreedomAndBlackhole(t *testing.T) {
	setupR2N5TestDB(t)
	ib := &model.Inbound{
		UserId: 1, Remark: "IB-BH", Enable: true, Port: 36001,
		Protocol: model.Socks, Settings: `{}`, StreamSettings: `{}`, Tag: "inbound-36001",
	}
	database.GetDB().Create(ib)
	// Policy pointing to non-existent egress -> triggers invalid-target blackhole isolation
	pol := &n5model.TrafficPolicy{Name: "P-BAD", Enabled: true, DefaultTargetType: "egress", DefaultTargetId: 9999}
	database.GetDB().Create(pol)
	database.GetDB().Create(&n5model.TrafficPolicyBinding{InboundId: ib.Id, PolicyId: pol.Id, Enabled: true})

	mergeSvc := &XrayMergeService{}

	// Case 1: Base template already has a FREEDOM outbound tagged "n5-invalid-target-block"!
	// MUST NOT reuse freedom as blackhole, MUST NOT duplicate tag, MUST inject "n5-invalid-target-block-1" as blackhole!
	baseFreedom := &xray.Config{
		InboundConfigs: []xray.InboundConfig{{Tag: "inbound-36001"}},
		OutboundConfigs: json_util.RawMessage(`[
			{"tag":"direct","protocol":"freedom","settings":{}},
			{"tag":"n5-invalid-target-block","protocol":"freedom","settings":{}}
		]`),
	}
	res1, err := mergeSvc.MergeWithMeta(baseFreedom)
	if err != nil {
		t.Fatalf("MergeWithMeta(baseFreedom) failed: %v", err)
	}
	var obs1 []map[string]interface{}
	_ = json.Unmarshal(res1.Config.OutboundConfigs, &obs1)
	seen := map[string]string{}
	for _, ob := range obs1 {
		tag, _ := ob["tag"].(string)
		proto, _ := ob["protocol"].(string)
		if _, dup := seen[tag]; dup {
			t.Fatalf("duplicate outbound tag %q", tag)
		}
		seen[tag] = proto
	}
	if seen["n5-invalid-target-block"] != "freedom" {
		t.Fatalf("user freedom outbound was modified or dropped: %v", seen)
	}
	if seen["n5-invalid-target-block-1"] != "blackhole" {
		t.Fatalf("expected safe blackhole outbound n5-invalid-target-block-1, got: %v", seen)
	}
	var router1 map[string]interface{}
	_ = json.Unmarshal(res1.Config.RouterConfig, &router1)
	rules1, _ := router1["rules"].([]interface{})
	foundSafeRule := false
	for _, r := range rules1 {
		rm, _ := r.(map[string]interface{})
		if ot, _ := rm["outboundTag"].(string); ot == "n5-invalid-target-block-1" {
			foundSafeRule = true
		}
		if ot, _ := rm["outboundTag"].(string); ot == "n5-invalid-target-block" {
			t.Fatalf("SECURITY BUG: invalid-target rule pointed to user FREEDOM outbound!")
		}
	}
	if !foundSafeRule {
		t.Fatalf("expected routing rule rewritten to n5-invalid-target-block-1")
	}

	// Case 2: Base template already has a BLACKHOLE outbound tagged "n5-invalid-target-block" -> reuse without duplicate!
	baseBH := &xray.Config{
		InboundConfigs: []xray.InboundConfig{{Tag: "inbound-36001"}},
		OutboundConfigs: json_util.RawMessage(`[
			{"tag":"direct","protocol":"freedom","settings":{}},
			{"tag":"n5-invalid-target-block","protocol":"blackhole","settings":{}}
		]`),
	}
	res2, err := mergeSvc.MergeWithMeta(baseBH)
	if err != nil {
		t.Fatalf("MergeWithMeta(baseBH) failed: %v", err)
	}
	var obs2 []map[string]interface{}
	_ = json.Unmarshal(res2.Config.OutboundConfigs, &obs2)
	bhCount := 0
	for _, ob := range obs2 {
		if ob["tag"] == "n5-invalid-target-block" {
			bhCount++
		}
	}
	if bhCount != 1 {
		t.Fatalf("expected exactly 1 n5-invalid-target-block outbound, got %d", bhCount)
	}
}

func TestNEW_P2_04_InvalidHistoricalEgressIsolatedAndWriteRejected(t *testing.T) {
	setupR2N5TestDB(t)
	egSvc := &EgressService{}

	// Write-time must reject invalid port 99999 & removed kcp transport
	if _, err := egSvc.Create(&n5model.Egress{
		Name: "BAD-PORT", Protocol: "socks", Enabled: true,
		OutboundJSON: `{"protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":99999}]}}`,
	}); err == nil {
		t.Fatalf("expected Create to reject socks port 99999")
	}
	if _, err := egSvc.Create(&n5model.Egress{
		Name: "BAD-KCP", Protocol: "vmess", Enabled: true,
		OutboundJSON: `{"protocol":"vmess","settings":{"vnext":[{"address":"1.2.3.4","port":443,"users":[{"id":"11111111-1111-1111-1111-111111111111"}]}]},"streamSettings":{"network":"kcp"}}`,
	}); err == nil {
		t.Fatalf("expected Create to reject removed kcp transport")
	}

	// Historical DB row directly containing port 99999 alongside a valid egress:
	// Valid egress emitted; invalid egress skipped & its routing isolated to blackhole!
	good, err := egSvc.Create(&n5model.Egress{
		Name: "GOOD-EG", Protocol: "socks", Enabled: true,
		OutboundJSON: `{"protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":18501}]}}`,
	})
	if err != nil {
		t.Fatalf("create good egress: %v", err)
	}
	badHist := &n5model.Egress{
		Name: "HIST-BAD-99999", Protocol: "socks", Tag: "n5-egress-0000000099", Enabled: true,
		OutboundJSON: `{"tag":"n5-egress-0000000099","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":99999}]}}`,
	}
	database.GetDB().Create(badHist)

	extSvc := &XrayExtService{}
	obs, err := extSvc.GenerateOutboundFragments()
	if err != nil {
		t.Fatalf("GenerateOutboundFragments: %v", err)
	}
	if len(obs) != 1 || obs[0]["tag"] != good.Tag {
		t.Fatalf("expected only good egress %s, got %+v", good.Tag, obs)
	}
}
