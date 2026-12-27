package simple

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"github.com/torr9522/n6-ui/database"
	"github.com/torr9522/n6-ui/database/model"
	n5model "github.com/torr9522/n6-ui/database/model/n5"
	n5service "github.com/torr9522/n6-ui/web/service/n5"
)

func regBoolPtr(v bool) *bool { return &v }

func TestBUG02_DeletedCustomGroupSnapshotStillEditableAndConflictSafe(t *testing.T) {
	initSimpleTestDB(t)
	groupSvc := NewTrafficRuleGroupService()
	ruleSvc := NewRuleService()

	egA := createTestRuleEgress(t, "b02-eg-a")
	egB := createTestRuleEgress(t, "b02-eg-b")
	in1 := createTestRuleInbound(t, 44001, "b02-in-1")

	grp1, err := groupSvc.CreateGroup(&CreateTrafficRuleGroupRequest{Name: "组一", GroupType: simpleTrafficCustom})
	if err != nil {
		t.Fatalf("create grp1 failed: %v", err)
	}
	if _, err := groupSvc.AddDomainRule(&AddTrafficRuleDomainRequest{GroupId: grp1.Id, Domain: "domain:alpha.example"}); err != nil {
		t.Fatalf("add rule to grp1 failed: %v", err)
	}
	grp2, err := groupSvc.CreateGroup(&CreateTrafficRuleGroupRequest{Name: "组二", GroupType: simpleTrafficCustom})
	if err != nil {
		t.Fatalf("create grp2 failed: %v", err)
	}
	if _, err := groupSvc.AddDomainRule(&AddTrafficRuleDomainRequest{GroupId: grp2.Id, Domain: "domain:beta.example"}); err != nil {
		t.Fatalf("add rule to grp2 failed: %v", err)
	}

	created, err := ruleSvc.CreateSimpleRule(&CreateSimpleRuleRequest{
		InboundId: in1.Id, TrafficType: simpleTrafficGroup, GroupId: grp1.Id, EgressId: egA.Id,
	})
	if err != nil {
		t.Fatalf("create rule failed: %v", err)
	}

	// Deleting grp1 via normal API must be blocked while in use!
	if err := groupSvc.DeleteGroup(grp1.Id); err == nil {
		t.Fatal("expected deleting in-use custom group to be rejected")
	}

	// Simulate historical DB where grp1 was deleted before BUG-02 fix.
	if err := database.GetDB().Where("policy_id = ?", grp1.Id).Delete(&n5model.TrafficPolicyRule{}).Error; err != nil {
		t.Fatalf("simulate legacy delete rules failed: %v", err)
	}
	if err := database.GetDB().Delete(&n5model.TrafficPolicy{}, grp1.Id).Error; err != nil {
		t.Fatalf("simulate legacy delete group failed: %v", err)
	}

	// Conflict check must succeed and MUST NOT confuse deleted grp1 with grp2!
	preview, err := ruleSvc.CheckSimpleRuleConflicts(&CreateSimpleRuleRequest{
		InboundId: in1.Id, TrafficType: simpleTrafficGroup, GroupId: grp1.Id, EgressId: egB.Id,
	}, created.RuleId)
	if err != nil {
		t.Fatalf("conflict check for deleted custom group failed: %v", err)
	}
	if preview == nil {
		t.Fatal("expected non-nil conflict preview")
	}

	// UpdateSimpleRule must succeed cleanly and keep alpha.example snapshot (not beta.example from grp2)!
	updated, err := ruleSvc.UpdateSimpleRule(created.RuleId, &CreateSimpleRuleRequest{
		InboundId: in1.Id, TrafficType: simpleTrafficGroup, GroupId: grp1.Id, EgressId: egB.Id,
	})
	if err != nil {
		t.Fatalf("UpdateSimpleRule for deleted custom group failed: %v", err)
	}
	if updated.EgressId != egB.Id {
		t.Fatalf("expected updated egress %d, got %d", egB.Id, updated.EgressId)
	}
	snap := mustExecutionItemSnapshot(t, ruleSvc, in1.Id, simpleTrafficCustom)
	if strings.Join(snap, ",") != "alpha.example" {
		t.Fatalf("expected original snapshot alpha.example, got %v", snap)
	}

	// ListSimpleRules should report SyncState=group_deleted.
	listed, err := ruleSvc.ListSimpleRules()
	if err != nil {
		t.Fatalf("ListSimpleRules failed: %v", err)
	}
	if len(listed.Rules) != 1 || listed.Rules[0].SyncState != assocStateGroupDeleted {
		t.Fatalf("expected group_deleted state, got %#v", listed.Rules)
	}
}

func TestBUG05_SimpleEgressEnabledTriStateAndRefProtection(t *testing.T) {
	initSimpleTestDB(t)
	egSvc := NewEgressService()
	ruleSvc := NewRuleService()
	in1 := createTestRuleInbound(t, 44010, "b05-in-1")

	// 1. Create with Enabled=nil -> defaults true
	eg1, err := egSvc.CreateSimpleEgress(&CreateSimpleEgressRequest{Name: "b05-default-true", Protocol: "socks5", Address: "127.0.0.1", Port: 44101})
	if err != nil || !eg1.Enabled {
		t.Fatalf("expected Enabled=nil on create to default true: eg=%#v err=%v", eg1, err)
	}

	// 2. Create with Enabled=false -> persists false
	eg2, err := egSvc.CreateSimpleEgress(&CreateSimpleEgressRequest{Name: "b05-explicit-false", Protocol: "socks5", Address: "127.0.0.1", Port: 44102, Enabled: regBoolPtr(false)})
	if err != nil || eg2.Enabled {
		t.Fatalf("expected Enabled=false on create to persist false: eg=%#v err=%v", eg2, err)
	}

	// 3. Creating simple rule targeting disabled egress must fail!
	if _, err := ruleSvc.CreateSimpleRule(&CreateSimpleRuleRequest{
		InboundId: in1.Id, TrafficType: simpleTrafficAll, EgressId: eg2.Id,
	}); err == nil {
		t.Fatal("expected simple rule targeting disabled egress to fail")
	}

	// 4. Update eg2 with Enabled=nil -> preserves false!
	eg2Upd, err := egSvc.UpdateSimpleEgress(eg2.Id, &CreateSimpleEgressRequest{Name: "b05-still-false", Protocol: "socks5", Address: "127.0.0.1", Port: 44102})
	if err != nil || eg2Upd.Enabled {
		t.Fatalf("expected Update with Enabled=nil to preserve false: eg=%#v err=%v", eg2Upd, err)
	}

	// 5. Bind eg1, then try disabling eg1 via SimpleEgressService -> must be rejected by reference protection!
	if _, err := ruleSvc.CreateSimpleRule(&CreateSimpleRuleRequest{
		InboundId: in1.Id, TrafficType: simpleTrafficAll, EgressId: eg1.Id,
	}); err != nil {
		t.Fatalf("bind eg1 failed: %v", err)
	}
	if _, err := egSvc.UpdateSimpleEgress(eg1.Id, &CreateSimpleEgressRequest{Name: "b05-default-true", Protocol: "socks5", Address: "127.0.0.1", Port: 44101, Enabled: regBoolPtr(false)}); err == nil {
		t.Fatal("expected disabling referenced egress via SimpleEgressService to fail")
	}
}

func TestLiveRuleGroupAutoSyncMultiInboundIndependentEgresses(t *testing.T) {
	initSimpleTestDB(t)
	groupSvc := NewTrafficRuleGroupService()
	ruleSvc := NewRuleService()

	egA := createTestRuleEgress(t, "live-eg-a")
	egB := createTestRuleEgress(t, "live-eg-b")
	egC := createTestRuleEgress(t, "live-eg-c")
	inA := createTestRuleInbound(t, 44101, "live-in-a")
	inB := createTestRuleInbound(t, 44102, "live-in-b")
	inC := createTestRuleInbound(t, 44103, "live-in-c")

	aiGroup, _ := mustGetBuiltinGroup(groupSvc, simpleTrafficAI)

	// Bind AI group to 3 inbounds with 3 DIFFERENT egresses, plus custom-domain & default rules on inA!
	if _, err := ruleSvc.CreateSimpleRule(&CreateSimpleRuleRequest{InboundId: inA.Id, TrafficType: simpleTrafficAI, EgressId: egA.Id}); err != nil {
		t.Fatalf("bind inA AI failed: %v", err)
	}
	if _, err := ruleSvc.CreateSimpleRule(&CreateSimpleRuleRequest{InboundId: inA.Id, TrafficType: simpleTrafficCustomDomain, CustomDomain: "domain:keep-custom.test", EgressId: egC.Id}); err != nil {
		t.Fatalf("bind inA custom failed: %v", err)
	}
	if _, err := ruleSvc.CreateSimpleRule(&CreateSimpleRuleRequest{InboundId: inA.Id, TrafficType: simpleTrafficAll, EgressId: egB.Id}); err != nil {
		t.Fatalf("bind inA all failed: %v", err)
	}
	if _, err := ruleSvc.CreateSimpleRule(&CreateSimpleRuleRequest{InboundId: inB.Id, TrafficType: simpleTrafficAI, EgressId: egB.Id}); err != nil {
		t.Fatalf("bind inB AI failed: %v", err)
	}
	if _, err := ruleSvc.CreateSimpleRule(&CreateSimpleRuleRequest{InboundId: inC.Id, TrafficType: simpleTrafficAI, EgressId: egC.Id}); err != nil {
		t.Fatalf("bind inC AI failed: %v", err)
	}

	// Verify Associations list shows 3 live associations with independent egresses!
	assocs, err := groupSvc.ListGroupAssociations(aiGroup.Id)
	if err != nil || len(assocs) != 3 {
		t.Fatalf("expected 3 associations, got len=%d err=%v", len(assocs), err)
	}

	// Reload group to get rules and UpdatedAt
	fullGrp, err := groupSvc.GetGroup(aiGroup.Id)
	if err != nil {
		t.Fatalf("get ai group failed: %v", err)
	}
	var inputs []SaveTrafficRuleGroupRuleInput
	for _, r := range fullGrp.Rules {
		en := r.Enabled
		inputs = append(inputs, SaveTrafficRuleGroupRuleInput{Id: r.Id, Domain: r.DisplayValue, Enabled: &en})
	}
	// Batch add new-ai.test + modify one + toggle one
	inputs = append(inputs, SaveTrafficRuleGroupRuleInput{Domain: "domain:new-ai.test", Enabled: regBoolPtr(true)})
	inputs[0].Enabled = regBoolPtr(false)

	preview, err := groupSvc.PreviewSaveGroup(aiGroup.Id, &SaveTrafficRuleGroupRequest{
		Name: fullGrp.Name, Rules: inputs, ExpectedUpdatedAt: fullGrp.UpdatedAt,
	})
	if err != nil {
		t.Fatalf("preview save failed: %v", err)
	}
	if !preview.HasChanges || len(preview.Diff.Added) != 1 || len(preview.Diff.Toggled) != 1 || len(preview.AffectedAssociations) != 3 {
		t.Fatalf("unexpected preview: %#v", preview)
	}

	// Optimistic lock test: stale ExpectedUpdatedAt must fail!
	if _, err := groupSvc.SaveGroupBatch(aiGroup.Id, &SaveTrafficRuleGroupRequest{
		Name: fullGrp.Name, Rules: inputs, ExpectedUpdatedAt: fullGrp.UpdatedAt - 999,
	}); err == nil {
		t.Fatal("expected stale ExpectedUpdatedAt save to be rejected")
	}

	// Atomic batch save!
	saveRes, err := groupSvc.SaveGroupBatch(aiGroup.Id, &SaveTrafficRuleGroupRequest{
		Name: fullGrp.Name, Rules: inputs, ExpectedUpdatedAt: fullGrp.UpdatedAt,
	})
	if err != nil {
		t.Fatalf("SaveGroupBatch failed: %v", err)
	}
	if saveRes.SyncedCount != 3 || !saveRes.NeedRestart {
		t.Fatalf("unexpected save result: %#v", saveRes)
	}

	// Verify all 3 inbounds received new-ai.test AND preserved their own independent egresses AND inA kept custom-domain + all!
	for _, tc := range []struct{ inb *model.Inbound; eg *n5model.Egress }{{inA, egA}, {inB, egB}, {inC, egC}} {
		snap := mustExecutionItemSnapshot(t, ruleSvc, tc.inb.Id, simpleTrafficAI)
		if !containsSnapshotValue(snap, "new-ai.test") {
			t.Fatalf("inbound %s missing synced new-ai.test", tc.inb.Remark)
		}
		if containsSnapshotValue(snap, fullGrp.Rules[0].MatchValue) {
			t.Fatalf("inbound %s still has disabled rule %s", tc.inb.Remark, fullGrp.Rules[0].MatchValue)
		}
	}
	listed, err := ruleSvc.ListSimpleRules()
	if err != nil {
		t.Fatalf("list rules failed: %v", err)
	}
	egMap := map[string]int{}
	for _, r := range listed.Rules {
		egMap[fmt.Sprintf("%d:%s", r.InboundId, r.TrafficType)] = r.EgressId
	}
	if egMap[fmt.Sprintf("%d:%s", inA.Id, simpleTrafficGroup)] != egA.Id ||
		egMap[fmt.Sprintf("%d:%s", inB.Id, simpleTrafficGroup)] != egB.Id ||
		egMap[fmt.Sprintf("%d:%s", inC.Id, simpleTrafficGroup)] != egC.Id ||
		egMap[fmt.Sprintf("%d:%s", inA.Id, simpleTrafficCustomDomain)] != egC.Id ||
		egMap[fmt.Sprintf("%d:%s", inA.Id, simpleTrafficAll)] != egB.Id {
		t.Fatalf("egress mapping corrupted after sync: %#v", egMap)
	}

	// Block emptying last enabled rule of an in-use group!
	var allOff []SaveTrafficRuleGroupRuleInput
	for _, r := range saveRes.Group.Rules {
		allOff = append(allOff, SaveTrafficRuleGroupRuleInput{Id: r.Id, Domain: r.DisplayValue, Enabled: regBoolPtr(false)})
	}
	if _, err := groupSvc.SaveGroupBatch(aiGroup.Id, &SaveTrafficRuleGroupRequest{
		Name: saveRes.Group.Name, Rules: allOff, ExpectedUpdatedAt: saveRes.Group.UpdatedAt,
	}); err == nil {
		t.Fatal("expected disabling all rules in an in-use group to be rejected")
	}
}

func TestLiveGroupScale50InboundsSingleTxAndRollback(t *testing.T) {
	initSimpleTestDB(t)
	groupSvc := NewTrafficRuleGroupService()
	ruleSvc := NewRuleService()

	eg1 := createTestRuleEgress(t, "scale-eg-1")
	eg2 := createTestRuleEgress(t, "scale-eg-2")
	grp, err := groupSvc.CreateGroup(&CreateTrafficRuleGroupRequest{Name: "scale-grp", GroupType: simpleTrafficCustom})
	if err != nil {
		t.Fatalf("create scale group failed: %v", err)
	}
	if _, err := groupSvc.AddDomainRule(&AddTrafficRuleDomainRequest{GroupId: grp.Id, Domain: "domain:scale-init.test"}); err != nil {
		t.Fatalf("add initial rule failed: %v", err)
	}

	inbounds := make([]*model.Inbound, 0, 50)
	for i := 0; i < 50; i++ {
		inb := createTestRuleInbound(t, 45000+i, fmt.Sprintf("scale-in-%02d", i))
		inbounds = append(inbounds, inb)
		eg := eg1
		if i%2 == 1 {
			eg = eg2
		}
		if _, err := ruleSvc.CreateSimpleRule(&CreateSimpleRuleRequest{
			InboundId: inb.Id, TrafficType: simpleTrafficGroup, GroupId: grp.Id, EgressId: eg.Id,
		}); err != nil {
			t.Fatalf("bind scale inbound %d failed: %v", i, err)
		}
	}

	fullGrp, _ := groupSvc.GetGroup(grp.Id)
	res, err := groupSvc.SaveGroupBatch(grp.Id, &SaveTrafficRuleGroupRequest{
		Name: "scale-grp-renamed",
		Rules: []SaveTrafficRuleGroupRuleInput{
			{Id: fullGrp.Rules[0].Id, Domain: "domain:scale-init.test", Enabled: regBoolPtr(true)},
			{Domain: "domain:scale-added.test", Enabled: regBoolPtr(true)},
		},
		ExpectedUpdatedAt: fullGrp.UpdatedAt,
	})
	if err != nil {
		t.Fatalf("50-inbound batch sync failed: %v", err)
	}
	if res.SyncedCount != 50 || !res.NeedRestart {
		t.Fatalf("expected SyncedCount=50 NeedRestart=true, got %#v", res)
	}

	// Verify all 50 inbounds synced + preserved alternating egresses!
	listed, err := ruleSvc.ListSimpleRules()
	if err != nil || len(listed.Rules) != 50 {
		t.Fatalf("expected 50 rules, got %d err=%v", len(listed.Rules), err)
	}
	for _, r := range listed.Rules {
		if r.GroupName != "scale-grp-renamed" || r.RuleCount != 2 {
			t.Fatalf("rule not synced: %#v", r)
		}
	}

	// Transaction rollback test via SQLite trigger on 5th inbound execution policy update!
	ctx5 := mustLoadSimplePolicyContext(t, ruleSvc, inbounds[4].Id)
	if err := database.GetDB().Exec(fmt.Sprintf(`
		CREATE TRIGGER fail_sync_rollback BEFORE UPDATE ON n5_traffic_policies
		WHEN NEW.id = %d
		BEGIN
			SELECT RAISE(ABORT, 'simulated-tx-failure');
		END;
	`, ctx5.Policy.Id)).Error; err != nil {
		t.Fatalf("create trigger failed: %v", err)
	}
	defer database.GetDB().Exec(`DROP TRIGGER IF EXISTS fail_sync_rollback;`)

	if _, err := groupSvc.SaveGroupBatch(grp.Id, &SaveTrafficRuleGroupRequest{
		Name: "should-rollback-name",
		Rules: []SaveTrafficRuleGroupRuleInput{
			{Domain: "domain:rolled-back.test", Enabled: regBoolPtr(true)},
		},
		ExpectedUpdatedAt: res.Group.UpdatedAt,
	}); err == nil {
		t.Fatal("expected SaveGroupBatch to fail due to trigger")
	}

	// Verify full rollback: group name still scale-grp-renamed AND inbound 0 still has scale-init.test + scale-added.test!
	afterFail, _ := groupSvc.GetGroup(grp.Id)
	if afterFail.Name != "scale-grp-renamed" || afterFail.RuleCount != 2 {
		t.Fatalf("rollback failed on group: %#v", afterFail)
	}
	snap0 := mustExecutionItemSnapshot(t, ruleSvc, inbounds[0].Id, simpleTrafficCustom)
	if containsSnapshotValue(snap0, "rolled-back.test") || !containsSnapshotValue(snap0, "scale-added.test") {
		t.Fatalf("rollback failed on inbound 0: %v", snap0)
	}
}

func TestAITemplate26DomainsAndNonDestructiveUpdates(t *testing.T) {
	initSimpleTestDB(t)
	groupSvc := NewTrafficRuleGroupService()
	ruleSvc := NewRuleService()
	eg := createTestRuleEgress(t, "ai-upd-eg")
	inb := createTestRuleInbound(t, 44201, "ai-upd-in")

	aiGroup, err := mustGetBuiltinGroup(groupSvc, simpleTrafficAI)
	if err != nil {
		t.Fatalf("get ai group failed: %v", err)
	}
	if aiGroup.RuleCount != 26 {
		t.Fatalf("expected 26 default AI rules, got %d", aiGroup.RuleCount)
	}
	// Verify muse.ai, manus.im, aistudio.google.com, generativelanguage.googleapis.com exist and NO broad root domains exist!
	fullAI, _ := groupSvc.GetGroup(aiGroup.Id)
	has := map[string]string{}
	for _, r := range fullAI.Rules {
		has[r.MatchValue] = r.MatchMode
	}
	for _, mustDomain := range []string{"openai.com", "chatgpt.com", "claude.ai", "gemini.google.com", "muse.ai", "meta.ai", "manus.im", "aistudio.google.com", "generativelanguage.googleapis.com", "antigravity.google", "cursor.com", "mistral.ai", "character.ai"} {
		if _, ok := has[mustDomain]; !ok {
			t.Fatalf("missing required AI domain: %s", mustDomain)
		}
	}
	for _, forbidden := range []string{"google.com", "googleapis.com", "meta.com", "facebook.com", "instagram.com", "microsoft.com", "github.com", "x.com"} {
		if _, ok := has[forbidden]; ok {
			t.Fatalf("forbidden broad root domain present in AI group: %s", forbidden)
		}
	}
	if has["generativelanguage.googleapis.com"] != "exact" || has["api.x.ai"] != "exact" {
		t.Fatalf("expected dedicated API hosts to use exact mode: %#v", has)
	}

	// Simulate historical DB with only old 12 AI domains -> EnsureBuiltinGroups must NOT auto-overwrite!
	var delIDs []int
	for _, r := range fullAI.Rules {
		if r.MatchValue == "muse.ai" || r.MatchValue == "manus.im" {
			delIDs = append(delIDs, r.Id)
		}
	}
	database.GetDB().Where("id IN ?", delIDs).Delete(&n5model.TrafficPolicyRule{})

	if err := groupSvc.EnsureBuiltinGroups(); err != nil {
		t.Fatalf("EnsureBuiltinGroups failed: %v", err)
	}
	afterEnsure, _ := groupSvc.GetGroup(aiGroup.Id)
	if afterEnsure.RuleCount != 24 {
		t.Fatalf("EnsureBuiltinGroups auto-overwrote historical AI rules! count=%d", afterEnsure.RuleCount)
	}

	// Bind inbound, then check GetTemplateUpdates & ApplyTemplateUpdates!
	if _, err := ruleSvc.CreateSimpleRule(&CreateSimpleRuleRequest{InboundId: inb.Id, TrafficType: simpleTrafficAI, EgressId: eg.Id}); err != nil {
		t.Fatalf("bind ai failed: %v", err)
	}
	updPreview, err := groupSvc.GetTemplateUpdates(aiGroup.Id)
	if err != nil {
		t.Fatalf("GetTemplateUpdates failed: %v", err)
	}
	if !updPreview.HasUpdates || len(updPreview.MissingRules) != 2 || updPreview.AffectedLive != 1 {
		t.Fatalf("unexpected template updates preview: %#v", updPreview)
	}

	// Apply ONLY muse.ai -> appends muse.ai and auto-syncs live inbound!
	applyRes, err := groupSvc.ApplyTemplateUpdates(aiGroup.Id, []string{"domain:muse.ai"})
	if err != nil {
		t.Fatalf("ApplyTemplateUpdates failed: %v", err)
	}
	if applyRes.SyncedCount != 1 || applyRes.Group.RuleCount != 25 {
		t.Fatalf("unexpected apply result: %#v", applyRes)
	}
	snap := mustExecutionItemSnapshot(t, ruleSvc, inb.Id, simpleTrafficAI)
	if !containsSnapshotValue(snap, "muse.ai") || containsSnapshotValue(snap, "manus.im") {
		t.Fatalf("unexpected synced AI snapshot after selective template update: %v", snap)
	}

	// Verify SyncSimpleRuleToGroup restores a diverged historical snapshot!
	ctxAI := mustLoadSimplePolicyContext(t, ruleSvc, inb.Id)
	pol := *ctxAI.Policy
	meta, _ := decodeSimpleExecutionRemark(pol.Remark)
	keepID := meta.Items[0].RuleIDs[0]
	if len(meta.Items[0].RuleIDs) > 1 {
		database.GetDB().Where("id IN ?", meta.Items[0].RuleIDs[1:]).Delete(&n5model.TrafficPolicyRule{})
	}
	database.GetDB().Model(&n5model.TrafficPolicyRule{}).Where("id = ?", keepID).Updates(map[string]interface{}{
		"match_mode":  "suffix",
		"match_value": "old-snap.test",
	})
	meta.Items[0].RuleIDs = []int{keepID}
	meta.Items[0].SyncMode = ""
	enc, _, _ := buildSimpleExecutionRemark(meta)
	database.GetDB().Model(&n5model.TrafficPolicy{}).Where("id = ?", pol.Id).Update("remark", enc)

	listedBefore, _ := ruleSvc.ListSimpleRules()
	if listedBefore.Rules[0].SyncState != assocStateSnapshotDiverged {
		t.Fatalf("expected snapshot_diverged, got %s", listedBefore.Rules[0].SyncState)
	}
	syncedRule, err := ruleSvc.SyncSimpleRuleToGroup(listedBefore.Rules[0].RuleId, 0)
	if err != nil || syncedRule.SyncState != assocStateLive || syncedRule.RuleCount != 25 {
		t.Fatalf("SyncSimpleRuleToGroup failed: rule=%#v err=%v", syncedRule, err)
	}
}

func TestBUG03_ConcurrentSimpleRuleAndGroupDelete100Rounds(t *testing.T) {
	initSimpleTestDB(t)
	groupSvc := NewTrafficRuleGroupService()
	ruleSvc := NewRuleService()
	eg := createTestRuleEgress(t, "race-s-eg")

	var bothSucceeded int64
	var lockedErrors int64
	for round := 0; round < 100; round++ {
		inb := createTestRuleInbound(t, 46000+round, fmt.Sprintf("race-s-in-%d", round))
		grp, err := groupSvc.CreateGroup(&CreateTrafficRuleGroupRequest{Name: fmt.Sprintf("race-grp-%d", round), GroupType: simpleTrafficCustom})
		if err != nil {
			t.Fatalf("create grp failed: %v", err)
		}
		if _, err := groupSvc.AddDomainRule(&AddTrafficRuleDomainRequest{GroupId: grp.Id, Domain: "domain:race.test"}); err != nil {
			t.Fatalf("add rule failed: %v", err)
		}

		var wg sync.WaitGroup
		var delErr, bindErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			delErr = groupSvc.DeleteGroup(grp.Id)
		}()
		go func() {
			defer wg.Done()
			_, bindErr = ruleSvc.CreateSimpleRule(&CreateSimpleRuleRequest{
				InboundId: inb.Id, TrafficType: simpleTrafficGroup, GroupId: grp.Id, EgressId: eg.Id,
			})
		}()
		wg.Wait()

		if delErr != nil && strings.Contains(strings.ToLower(delErr.Error()), "locked") {
			atomic.AddInt64(&lockedErrors, 1)
		}
		if bindErr != nil && strings.Contains(strings.ToLower(bindErr.Error()), "locked") {
			atomic.AddInt64(&lockedErrors, 1)
		}
		if delErr == nil && bindErr == nil {
			atomic.AddInt64(&bothSucceeded, 1)
		}
	}

	if lockedErrors > 0 {
		t.Fatalf("encountered %d SQLite locked errors in 100 simple group delete vs bind rounds", lockedErrors)
	}
	if bothSucceeded > 0 {
		t.Fatalf("TOCTOU race: group delete and simple rule bind both succeeded in %d/100 rounds", bothSucceeded)
	}
}

func TestConcurrentEgressDeleteVsSimpleRuleCreate100Rounds(t *testing.T) {
	initSimpleTestDB(t)
	egSvc := &n5service.EgressService{}
	ruleSvc := NewRuleService()

	var bothSucceeded int64
	var lockedErrors int64
	for round := 0; round < 100; round++ {
		inb := createTestRuleInbound(t, 47000+round, fmt.Sprintf("race-eg-in-%d", round))
		eg := createTestRuleEgress(t, fmt.Sprintf("race-eg-s-%d", round))

		var wg sync.WaitGroup
		var delErr, bindErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			delErr = egSvc.Delete(eg.Id)
		}()
		go func() {
			defer wg.Done()
			_, bindErr = ruleSvc.CreateSimpleRule(&CreateSimpleRuleRequest{
				InboundId: inb.Id, TrafficType: simpleTrafficAll, EgressId: eg.Id,
			})
		}()
		wg.Wait()

		if delErr != nil && strings.Contains(strings.ToLower(delErr.Error()), "locked") {
			atomic.AddInt64(&lockedErrors, 1)
		}
		if bindErr != nil && strings.Contains(strings.ToLower(bindErr.Error()), "locked") {
			atomic.AddInt64(&lockedErrors, 1)
		}
		if delErr == nil && bindErr == nil {
			atomic.AddInt64(&bothSucceeded, 1)
		}
	}

	if lockedErrors > 0 {
		t.Fatalf("encountered %d SQLite locked errors in 100 egress delete vs simple rule bind rounds", lockedErrors)
	}
	if bothSucceeded > 0 {
		t.Fatalf("TOCTOU race: egress delete and simple rule bind both succeeded in %d/100 rounds", bothSucceeded)
	}
}
