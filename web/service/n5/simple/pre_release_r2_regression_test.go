package simple

import (
	"fmt"
	"path/filepath"
	"testing"
	"github.com/torr9522/n6-ui/database"
	"github.com/torr9522/n6-ui/database/model"
	n5model "github.com/torr9522/n6-ui/database/model/n5"
	n5service "github.com/torr9522/n6-ui/web/service/n5"
)

func setupR2SimpleTestDB(t *testing.T) (*TrafficRuleGroupService, *RuleService, *n5service.EgressService) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "r2_simple.db")
	if err := database.InitDB(dbPath); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}
	return NewTrafficRuleGroupService(), NewRuleService(), &n5service.EgressService{}
}

func createTestInbound(t *testing.T, port int, remark string, enable bool) *model.Inbound {
	t.Helper()
	ib := &model.Inbound{
		UserId:         1,
		Remark:         remark,
		Enable:         enable,
		Port:           port,
		Protocol:       model.Socks,
		Settings:       `{"auth":"noauth","accounts":[],"udp":true,"ip":"0.0.0.0"}`,
		StreamSettings: `{}`,
		Tag:            fmt.Sprintf("inbound-%d", port),
		Sniffing:       `{"enabled":true,"destOverride":["http","tls"]}`,
	}
	if err := database.GetDB().Create(ib).Error; err != nil {
		t.Fatalf("create inbound failed: %v", err)
	}
	if !enable {
		if err := database.GetDB().Model(ib).Update("enable", false).Error; err != nil {
			t.Fatalf("disable inbound failed: %v", err)
		}
		ib.Enable = false
	}
	return ib
}

func createTestEgress(t *testing.T, svc *n5service.EgressService, name string, port int) *n5model.Egress {
	t.Helper()
	eg, err := svc.Create(&n5model.Egress{
		Name:         name,
		Protocol:     "socks",
		Enabled:      true,
		OutboundJSON: fmt.Sprintf(`{"protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":%d}]}}`, port),
	})
	if err != nil {
		t.Fatalf("create egress failed: %v", err)
	}
	return eg
}

func TestNEW_P0_01_PermanentGroupUidBlocksIdReuseHijack(t *testing.T) {
	gSvc, rSvc, eSvc := setupR2SimpleTestDB(t)
	if err := gSvc.EnsureBuiltinGroups(); err != nil {
		t.Fatalf("EnsureBuiltinGroups: %v", err)
	}
	ib := createTestInbound(t, 31001, "IN-HIJACK", true)
	eg := createTestEgress(t, eSvc, "OUT-A", 18001)

	// Create initial AI rule so exec policy gets a lower ID than custom groups
	if _, err := rSvc.CreateSimpleRule(&CreateSimpleRuleRequest{
		InboundId:   ib.Id,
		TrafficType: simpleTrafficAI,
		EgressId:    eg.Id,
	}); err != nil {
		t.Fatalf("create initial AI rule: %v", err)
	}

	// 30 rounds of max-ID custom group create -> bind -> simulate legacy pre-fix deletion -> unrelated recreate
	for round := 1; round <= 30; round++ {
		oldGrp, err := gSvc.CreateGroup(&CreateTrafficRuleGroupRequest{Name: fmt.Sprintf("OLD-%d", round), GroupType: "custom"})
		if err != nil {
			t.Fatalf("round %d create old group: %v", round, err)
		}
		if oldGrp.GroupUid == "" {
			t.Fatalf("round %d expected non-empty GroupUid", round)
		}
		if _, err := gSvc.AddDomainRule(&AddTrafficRuleDomainRequest{GroupId: oldGrp.Id, Domain: fmt.Sprintf("domain:old-%d.test", round)}); err != nil {
			t.Fatalf("round %d add domain: %v", round, err)
		}
		if _, err := rSvc.CreateSimpleRule(&CreateSimpleRuleRequest{
			InboundId:   ib.Id,
			TrafficType: simpleTrafficGroup,
			GroupId:     oldGrp.Id,
			EgressId:    eg.Id,
		}); err != nil {
			t.Fatalf("round %d bind old group: %v", round, err)
		}

		// Simulate historical deletion of max-ID custom group
		oldID := oldGrp.Id
		oldUid := oldGrp.GroupUid
		database.GetDB().Where("policy_id = ?", oldID).Delete(&n5model.TrafficPolicyRule{})
		database.GetDB().Delete(&n5model.TrafficPolicy{}, oldID)

		// Recreate completely unrelated (or same-name) custom group; SQLite reuses oldID!
		newName := fmt.Sprintf("UNRELATED-%d", round)
		if round%2 == 0 {
			newName = fmt.Sprintf("OLD-%d", round) // Same name test!
		}
		newGrp, err := gSvc.CreateGroup(&CreateTrafficRuleGroupRequest{Name: newName, GroupType: "custom"})
		if err != nil {
			t.Fatalf("round %d create new group: %v", round, err)
		}
		if newGrp.GroupUid == oldUid {
			t.Fatalf("round %d GroupUid reused: %s", round, newGrp.GroupUid)
		}
		if _, err := gSvc.AddDomainRule(&AddTrafficRuleDomainRequest{GroupId: newGrp.Id, Domain: fmt.Sprintf("domain:new-%d.test", round)}); err != nil {
			t.Fatalf("round %d add domain to new group: %v", round, err)
		}

		assocs, err := gSvc.ListGroupAssociations(newGrp.Id)
		if err != nil {
			t.Fatalf("round %d list associations: %v", round, err)
		}
		if len(assocs) != 0 {
			t.Fatalf("round %d NEW-P0-01 REGRESSION: new group id=%d uid=%s hijacked %d associations from old id=%d uid=%s",
				round, newGrp.Id, newGrp.GroupUid, len(assocs), oldID, oldUid)
		}

		// Saving new group must NOT touch old inbound's rules!
		gDet, _ := gSvc.GetGroup(newGrp.Id)
		enabled := true
		saveRes, err := gSvc.SaveGroupBatch(newGrp.Id, &SaveTrafficRuleGroupRequest{
			Name:              gDet.Name,
			ExpectedUpdatedAt: gDet.UpdatedAt,
			Rules: []SaveTrafficRuleGroupRuleInput{
				{Domain: fmt.Sprintf("domain:new-%d.test", round), Enabled: &enabled},
				{Domain: fmt.Sprintf("domain:hijack-%d.test", round), Enabled: &enabled},
			},
		})
		if err != nil {
			t.Fatalf("round %d SaveGroupBatch: %v", round, err)
		}
		if saveRes.SyncedCount != 0 {
			t.Fatalf("round %d expected 0 syncedCount, got %d", round, saveRes.SyncedCount)
		}
		var hijackCnt int64
		database.GetDB().Model(&n5model.TrafficPolicyRule{}).Where("policy_id != ? AND match_value = ?", newGrp.Id, fmt.Sprintf("hijack-%d.test", round)).Count(&hijackCnt)
		if hijackCnt != 0 {
			t.Fatalf("round %d hijacked %d execution rows", round, hijackCnt)
		}

		// Clean up new group and old rule for next round
		if err := gSvc.DeleteGroup(newGrp.Id); err != nil {
			t.Fatalf("round %d delete new group: %v", round, err)
		}
		listRes, _ := rSvc.ListSimpleRules()
		for _, r := range listRes.Rules {
			if r.GroupId == oldID && r.SyncState == assocStateGroupDeleted {
				_ = rSvc.DeleteSimpleRule(r.RuleId)
			}
		}
	}
}

func TestNEW_P1_01_HistoricalSnapshotPersistedNeverAutoRelinks(t *testing.T) {
	gSvc, rSvc, eSvc := setupR2SimpleTestDB(t)
	if err := gSvc.EnsureBuiltinGroups(); err != nil {
		t.Fatalf("EnsureBuiltinGroups: %v", err)
	}
	ibA := createTestInbound(t, 31101, "IN-LIVE", true)
	ibB := createTestInbound(t, 31102, "IN-SNAP12", true)
	ibC := createTestInbound(t, 31103, "IN-SNAP18", true)
	egA := createTestEgress(t, eSvc, "OUT-A", 18101)
	egB := createTestEgress(t, eSvc, "OUT-B", 18102)

	grp, err := gSvc.CreateGroup(&CreateTrafficRuleGroupRequest{Name: "SNAP-GRP", GroupType: "custom"})
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	enabled := true
	rules15 := make([]SaveTrafficRuleGroupRuleInput, 0, 15)
	for i := 1; i <= 15; i++ {
		rules15 = append(rules15, SaveTrafficRuleGroupRuleInput{Domain: fmt.Sprintf("domain:d%02d.snap.test", i), Enabled: &enabled})
	}
	if _, err := gSvc.SaveGroupBatch(grp.Id, &SaveTrafficRuleGroupRequest{Name: grp.Name, Rules: rules15}); err != nil {
		t.Fatalf("seed 15 rules: %v", err)
	}
	if _, err := rSvc.CreateSimpleRule(&CreateSimpleRuleRequest{InboundId: ibA.Id, TrafficType: simpleTrafficGroup, GroupId: grp.Id, EgressId: egA.Id}); err != nil {
		t.Fatalf("bind A: %v", err)
	}
	if _, err := rSvc.CreateSimpleRule(&CreateSimpleRuleRequest{InboundId: ibB.Id, TrafficType: simpleTrafficGroup, GroupId: grp.Id, EgressId: egB.Id}); err != nil {
		t.Fatalf("bind B: %v", err)
	}
	if _, err := rSvc.CreateSimpleRule(&CreateSimpleRuleRequest{InboundId: ibC.Id, TrafficType: simpleTrafficGroup, GroupId: grp.Id, EgressId: egB.Id}); err != nil {
		t.Fatalf("bind C: %v", err)
	}

	// Convert all 3 into historical DB rows (SyncMode="" and GroupUid="") and diverge B -> 12, C -> 18
	convertHistorical := func(inboundID int, keep int, addExtra int) {
		var b n5model.TrafficPolicyBinding
		if err := database.GetDB().Where("inbound_id = ?", inboundID).First(&b).Error; err != nil {
			t.Fatalf("find binding: %v", err)
		}
		var pol n5model.TrafficPolicy
		database.GetDB().First(&pol, b.PolicyId)
		er, ok := parseSimpleExecutionRemark(pol.Remark)
		if !ok || len(er.Items) == 0 {
			t.Fatalf("parse exec remark failed")
		}
		it := er.Items[0]
		it.SyncMode = ""
		it.GroupUid = ""
		if keep > 0 && keep < len(it.RuleIDs) {
			drop := it.RuleIDs[keep:]
			database.GetDB().Delete(&n5model.TrafficPolicyRule{}, drop)
			it.RuleIDs = it.RuleIDs[:keep]
		}
		for k := 1; k <= addExtra; k++ {
			rec := &n5model.TrafficPolicyRule{
				PolicyId: pol.Id, RuleType: "domain", MatchMode: "suffix",
				MatchValue: fmt.Sprintf("extra%d.snap.test", k), TargetType: "egress", TargetId: egB.Id, SortOrder: 200 + k, Enabled: true,
			}
			database.GetDB().Create(rec)
			it.RuleIDs = append(it.RuleIDs, rec.Id)
		}
		enc, _, _ := buildSimpleExecutionRemark(er)
		database.GetDB().Model(&n5model.TrafficPolicy{}).Where("id = ?", pol.Id).UpdateColumn("remark", enc)
	}
	// Also strip uid= from group to simulate pre-R2 legacy DB upgrade!
	database.GetDB().Model(&n5model.TrafficPolicy{}).Where("id = ?", grp.Id).UpdateColumn("remark", "n5-simple-group|type=custom")
	convertHistorical(ibA.Id, 0, 0)
	convertHistorical(ibB.Id, 12, 0)
	convertHistorical(ibC.Id, 0, 3)

	// Trigger migration via ListSimpleRules
	res0, err := rSvc.ListSimpleRules()
	if err != nil {
		t.Fatalf("ListSimpleRules: %v", err)
	}
	stateByInb := map[int]string{}
	cntByInb := map[int]int{}
	var ruleIDB string
	for _, r := range res0.Rules {
		stateByInb[r.InboundId] = r.SyncState
		cntByInb[r.InboundId] = r.RuleCount
		if r.InboundId == ibB.Id {
			ruleIDB = r.RuleId
		}
	}
	if stateByInb[ibA.Id] != assocStateLive || stateByInb[ibB.Id] != assocStateSnapshotDiverged || stateByInb[ibC.Id] != assocStateSnapshotDiverged {
		t.Fatalf("unexpected initial states: %v", stateByInb)
	}

	// Test 1: Edit group 15 -> 12 -> 13! IN-B MUST stay 12 and snapshot_diverged!
	gDet, _ := gSvc.GetGroup(grp.Id)
	if _, err := gSvc.SaveGroupBatch(grp.Id, &SaveTrafficRuleGroupRequest{Name: gDet.Name, ExpectedUpdatedAt: gDet.UpdatedAt, Rules: rules15[:12]}); err != nil {
		t.Fatalf("save 15->12: %v", err)
	}
	gDet, _ = gSvc.GetGroup(grp.Id)
	rules13 := append(append([]SaveTrafficRuleGroupRuleInput{}, rules15[:12]...), SaveTrafficRuleGroupRuleInput{Domain: "domain:d13-new.snap.test", Enabled: &enabled})
	if _, err := gSvc.SaveGroupBatch(grp.Id, &SaveTrafficRuleGroupRequest{Name: gDet.Name, ExpectedUpdatedAt: gDet.UpdatedAt, Rules: rules13}); err != nil {
		t.Fatalf("save 12->13: %v", err)
	}

	res1, _ := rSvc.ListSimpleRules()
	for _, r := range res1.Rules {
		if r.InboundId == ibA.Id && r.RuleCount != 13 {
			t.Fatalf("IN-A live expected 13, got %d", r.RuleCount)
		}
		if r.InboundId == ibB.Id && (r.RuleCount != 12 || r.SyncState != assocStateSnapshotDiverged) {
			t.Fatalf("NEW-P1-01 REGRESSION: IN-B snapshot relinked! count=%d state=%s", r.RuleCount, r.SyncState)
		}
		if r.InboundId == ibC.Id && (r.RuleCount != 18 || r.SyncState != assocStateSnapshotDiverged) {
			t.Fatalf("IN-C snapshot mutated! count=%d state=%s", r.RuleCount, r.SyncState)
		}
	}

	// Test 2: Preview sync for IN-B (no writes!), then explicitly confirm SyncSimpleRuleToGroup -> live (13), preserving OUT-B!
	prev, err := rSvc.PreviewSyncSimpleRuleToGroup(ruleIDB, grp.Id)
	if err != nil {
		t.Fatalf("PreviewSyncSimpleRuleToGroup: %v", err)
	}
	if prev.CurrentCount != 12 || prev.TargetCount != 13 || prev.EgressId != egB.Id {
		t.Fatalf("unexpected sync preview: %+v", prev)
	}
	syncedRow, err := rSvc.SyncSimpleRuleToGroup(ruleIDB, grp.Id)
	if err != nil {
		t.Fatalf("SyncSimpleRuleToGroup: %v", err)
	}
	if syncedRow.SyncState != assocStateLive || syncedRow.EgressId != egB.Id || syncedRow.RuleCount != 13 {
		t.Fatalf("unexpected synced row: %+v", syncedRow)
	}
}

func TestNEW_P1_02_UnifiedUpdatedAtAndAssociationScopeDigest(t *testing.T) {
	gSvc, rSvc, eSvc := setupR2SimpleTestDB(t)
	if err := gSvc.EnsureBuiltinGroups(); err != nil {
		t.Fatalf("EnsureBuiltinGroups: %v", err)
	}
	groups, _ := gSvc.ListGroups()
	var aiID int
	for _, g := range groups {
		if g.GroupType == simpleTrafficAI {
			aiID = g.Id
		}
	}
	ib1 := createTestInbound(t, 31201, "IN-1", true)
	ib2 := createTestInbound(t, 31202, "IN-2", true)
	eg := createTestEgress(t, eSvc, "OUT-A", 18201)
	if _, err := rSvc.CreateSimpleRule(&CreateSimpleRuleRequest{InboundId: ib1.Id, TrafficType: simpleTrafficAI, EgressId: eg.Id}); err != nil {
		t.Fatalf("bind ib1: %v", err)
	}

	// 1) Old single-rule AddDomainRule must bump UpdatedAt so stale SaveGroupBatch is rejected!
	g0, _ := gSvc.GetGroup(aiID)
	staleTS := g0.UpdatedAt
	if _, err := gSvc.AddDomainRule(&AddTrafficRuleDomainRequest{GroupId: aiID, Domain: "domain:single-api-bump.test"}); err != nil {
		t.Fatalf("AddDomainRule: %v", err)
	}
	enabled := true
	if _, err := gSvc.SaveGroupBatch(aiID, &SaveTrafficRuleGroupRequest{
		Name: g0.Name, ExpectedUpdatedAt: staleTS,
		Rules: []SaveTrafficRuleGroupRuleInput{{Domain: "domain:openai.com", Enabled: &enabled}},
	}); err == nil {
		t.Fatalf("NEW-P1-02 REGRESSION: stale SaveGroupBatch succeeded after AddDomainRule")
	}

	// 2) ApplyTemplateUpdates must bump UpdatedAt and reject stale ExpectedUpdatedAt!
	g1, _ := gSvc.GetGroup(aiID)
	// Remove 1 builtin rule first so template update exists
	var keep []SaveTrafficRuleGroupRuleInput
	for _, r := range g1.Rules {
		if r.MatchValue != "muse.ai" {
			en := r.Enabled
			keep = append(keep, SaveTrafficRuleGroupRuleInput{Domain: r.DisplayValue, Enabled: &en})
		}
	}
	if _, err := gSvc.SaveGroupBatch(aiID, &SaveTrafficRuleGroupRequest{Name: g1.Name, ExpectedUpdatedAt: g1.UpdatedAt, Rules: keep}); err != nil {
		t.Fatalf("drop muse.ai: %v", err)
	}
	g2, _ := gSvc.GetGroup(aiID)
	tsBeforeTmpl := g2.UpdatedAt
	if _, err := gSvc.ApplyTemplateUpdatesWithExpected(aiID, []string{"domain:muse.ai"}, tsBeforeTmpl); err != nil {
		t.Fatalf("ApplyTemplateUpdatesWithExpected: %v", err)
	}
	if _, err := gSvc.SaveGroupBatch(aiID, &SaveTrafficRuleGroupRequest{Name: g2.Name, ExpectedUpdatedAt: tsBeforeTmpl, Rules: keep}); err == nil {
		t.Fatalf("NEW-P1-02 REGRESSION: stale SaveGroupBatch succeeded after ApplyTemplateUpdates")
	}

	// 3) Preview-to-Save association scope digest: preview with 1 inbound, then add 2nd inbound -> SaveGroupBatch MUST reject!
	g3, _ := gSvc.GetGroup(aiID)
	rulesPayload := make([]SaveTrafficRuleGroupRuleInput, 0, len(g3.Rules)+1)
	for _, r := range g3.Rules {
		en := r.Enabled
		rulesPayload = append(rulesPayload, SaveTrafficRuleGroupRuleInput{Domain: r.DisplayValue, Enabled: &en})
	}
	rulesPayload = append(rulesPayload, SaveTrafficRuleGroupRuleInput{Domain: "domain:scope-check.test", Enabled: &enabled})
	prev, err := gSvc.PreviewSaveGroup(aiID, &SaveTrafficRuleGroupRequest{Name: g3.Name, Rules: rulesPayload})
	if err != nil || prev.AssociationDigest == "" {
		t.Fatalf("PreviewSaveGroup failed or empty digest: %v", err)
	}
	if _, err := rSvc.CreateSimpleRule(&CreateSimpleRuleRequest{InboundId: ib2.Id, TrafficType: simpleTrafficAI, EgressId: eg.Id}); err != nil {
		t.Fatalf("bind ib2: %v", err)
	}
	if _, err := gSvc.SaveGroupBatch(aiID, &SaveTrafficRuleGroupRequest{
		Name:                      g3.Name,
		ExpectedUpdatedAt:         g3.UpdatedAt,
		ExpectedAssociationDigest: prev.AssociationDigest,
		Rules:                     rulesPayload,
	}); err == nil {
		t.Fatalf("expected ExpectedAssociationDigest mismatch rejection when 2nd inbound joined before confirmation")
	}

	// 4) 100 rapid same-millisecond monotonic saves: every stale save rejected
	for i := 0; i < 100; i++ {
		cur, _ := gSvc.GetGroup(aiID)
		oldT := cur.UpdatedAt
		r := []SaveTrafficRuleGroupRuleInput{{Domain: fmt.Sprintf("domain:rapid-%d.test", i), Enabled: &enabled}}
		if _, err := gSvc.SaveGroupBatch(aiID, &SaveTrafficRuleGroupRequest{Name: cur.Name, ExpectedUpdatedAt: oldT, Rules: r}); err != nil {
			t.Fatalf("rapid %d valid save failed: %v", i, err)
		}
		if _, err := gSvc.SaveGroupBatch(aiID, &SaveTrafficRuleGroupRequest{Name: cur.Name, ExpectedUpdatedAt: oldT, Rules: r}); err == nil {
			t.Fatalf("rapid %d stale save was not rejected", i)
		}
	}
}

func TestNEW_P2_01_NoUnnecessaryRestartOnUnboundNoopRenameOrDisabledOnly(t *testing.T) {
	gSvc, rSvc, eSvc := setupR2SimpleTestDB(t)
	grp, err := gSvc.CreateGroup(&CreateTrafficRuleGroupRequest{Name: "UNBOUND-GRP", GroupType: "custom"})
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	// Unbound add/update/delete -> NeedRestart MUST be false
	r1, err := gSvc.AddDomainRule(&AddTrafficRuleDomainRequest{GroupId: grp.Id, Domain: "domain:ub1.test"})
	if err != nil || r1.NeedRestart {
		t.Fatalf("unbound AddDomainRule expected NeedRestart=false, got %+v err=%v", r1, err)
	}
	r1u, err := gSvc.UpdateDomainRule(r1.Id, &UpdateTrafficRuleDomainRequest{GroupId: grp.Id, Domain: "domain:ub1-edit.test"})
	if err != nil || r1u.NeedRestart {
		t.Fatalf("unbound UpdateDomainRule expected NeedRestart=false, got %+v err=%v", r1u, err)
	}
	r2, _ := gSvc.AddDomainRule(&AddTrafficRuleDomainRequest{GroupId: grp.Id, Domain: "domain:ub2.test"})
	needDel, err := gSvc.DeleteDomainRuleWithSync(grp.Id, r2.Id)
	if err != nil || needDel {
		t.Fatalf("unbound DeleteDomainRuleWithSync expected false, got %v err=%v", needDel, err)
	}

	// Bind ONLY to a disabled inbound -> NeedRestart MUST still be false!
	ibDis := createTestInbound(t, 31301, "IN-DISABLED", false)
	eg := createTestEgress(t, eSvc, "OUT-A", 18301)
	if _, err := rSvc.CreateSimpleRule(&CreateSimpleRuleRequest{InboundId: ibDis.Id, TrafficType: simpleTrafficGroup, GroupId: grp.Id, EgressId: eg.Id}); err != nil {
		t.Fatalf("bind disabled inbound: %v", err)
	}
	enabled := true
	resDis, err := gSvc.SaveGroupBatch(grp.Id, &SaveTrafficRuleGroupRequest{
		Name: grp.Name,
		Rules: []SaveTrafficRuleGroupRuleInput{
			{Domain: "domain:ub1-edit.test", Enabled: &enabled},
			{Domain: "domain:ub-dis-only.test", Enabled: &enabled},
		},
	})
	if err != nil || resDis.NeedRestart {
		t.Fatalf("disabled-inbound-only SaveGroupBatch expected NeedRestart=false, got %+v err=%v", resDis, err)
	}

	// Bind to an active enabled inbound -> rename-only & no-op MUST be false; real rule edit MUST be true!
	ibEn := createTestInbound(t, 31302, "IN-ACTIVE", true)
	if _, err := rSvc.CreateSimpleRule(&CreateSimpleRuleRequest{InboundId: ibEn.Id, TrafficType: simpleTrafficGroup, GroupId: grp.Id, EgressId: eg.Id}); err != nil {
		t.Fatalf("bind active inbound: %v", err)
	}
	cur, _ := gSvc.GetGroup(grp.Id)
	sameRules := make([]SaveTrafficRuleGroupRuleInput, 0, len(cur.Rules))
	for _, r := range cur.Rules {
		en := r.Enabled
		sameRules = append(sameRules, SaveTrafficRuleGroupRuleInput{Domain: r.DisplayValue, Enabled: &en})
	}
	resNoop, err := gSvc.SaveGroupBatch(grp.Id, &SaveTrafficRuleGroupRequest{Name: cur.Name, Rules: sameRules})
	if err != nil || resNoop.NeedRestart {
		t.Fatalf("no-op SaveGroupBatch expected NeedRestart=false, got %+v err=%v", resNoop, err)
	}
	resRename, err := gSvc.SaveGroupBatch(grp.Id, &SaveTrafficRuleGroupRequest{Name: "RENAMED-GRP", Rules: sameRules})
	if err != nil || resRename.NeedRestart {
		t.Fatalf("rename-only SaveGroupBatch expected NeedRestart=false, got %+v err=%v", resRename, err)
	}
	changedRules := append(sameRules, SaveTrafficRuleGroupRuleInput{Domain: "domain:real-change.test", Enabled: &enabled})
	resReal, err := gSvc.SaveGroupBatch(grp.Id, &SaveTrafficRuleGroupRequest{Name: "RENAMED-GRP", Rules: changedRules})
	if err != nil || !resReal.NeedRestart {
		t.Fatalf("active rule change expected NeedRestart=true, got %+v err=%v", resReal, err)
	}
}
