package simple

import (
	"fmt"
	"sort"
	"strings"
	"github.com/torr9522/n6-ui/database"
	"github.com/torr9522/n6-ui/database/model"
	n5model "github.com/torr9522/n6-ui/database/model/n5"
	"github.com/torr9522/n6-ui/util/common"
	n5templates "github.com/torr9522/n6-ui/web/service/n5/templates"

	"gorm.io/gorm"
)

const (
	syncModeLive     = "live"
	syncModeSnapshot = "snapshot"

	assocStateLive             = "live"
	assocStateSnapshotDiverged = "snapshot_diverged"
	assocStateGroupDeleted     = "group_deleted"
	assocStateLegacySnapshot   = "legacy_snapshot"
)

type TrafficRuleGroupAssociation struct {
	RuleId          string   `json:"ruleId"`
	PolicyId        int      `json:"policyId"`
	InboundId       int      `json:"inboundId"`
	InboundName     string   `json:"inboundName"`
	InboundProtocol string   `json:"inboundProtocol"`
	InboundPort     int      `json:"inboundPort"`
	InboundDisabled bool     `json:"inboundDisabled"`
	EgressId        int      `json:"egressId"`
	EgressName      string   `json:"egressName"`
	EgressInvalid   bool     `json:"egressInvalid"`
	TrafficLabel    string   `json:"trafficLabel"`
	SyncState       string   `json:"syncState"`
	SyncStateLabel  string   `json:"syncStateLabel"`
	RuleDisabled    bool     `json:"ruleDisabled"`
	AddedDiff       []string `json:"addedDiff,omitempty"`
	RemovedDiff     []string `json:"removedDiff,omitempty"`
}

type SaveTrafficRuleGroupRuleInput struct {
	Id      int    `json:"id"`
	Domain  string `json:"domain"`
	Enabled *bool  `json:"enabled"`
}

type SaveTrafficRuleGroupRequest struct {
	Name                      string                          `json:"name"`
	Rules                     []SaveTrafficRuleGroupRuleInput `json:"rules"`
	ExpectedUpdatedAt         int64                           `json:"expectedUpdatedAt"`
	ExpectedAssociationDigest string                          `json:"expectedAssociationDigest,omitempty"`
}

type TrafficRuleGroupDiff struct {
	Added    []string `json:"added"`
	Modified []string `json:"modified"`
	Deleted  []string `json:"deleted"`
	Toggled  []string `json:"toggled"`
}

type TrafficRuleGroupConflictItem struct {
	InboundId   int    `json:"inboundId"`
	InboundName string `json:"inboundName"`
	EgressName  string `json:"egressName"`
	Message     string `json:"message"`
}

type TrafficRuleGroupSavePreview struct {
	GroupId              int                             `json:"groupId"`
	GroupUid             string                          `json:"groupUid,omitempty"`
	GroupName            string                          `json:"groupName"`
	GroupUpdatedAt       int64                           `json:"groupUpdatedAt"`
	AssociationDigest    string                          `json:"associationDigest,omitempty"`
	Diff                 TrafficRuleGroupDiff            `json:"diff"`
	HasChanges           bool                            `json:"hasChanges"`
	AffectedAssociations []*TrafficRuleGroupAssociation  `json:"affectedAssociations"`
	SkippedSnapshots     int                             `json:"skippedSnapshots"`
	HasConflicts         bool                            `json:"hasConflicts"`
	Conflicts            []*TrafficRuleGroupConflictItem `json:"conflicts"`
	FallbackWarning      string                          `json:"fallbackWarning,omitempty"`
}

type TrafficRuleGroupSaveResult struct {
	Group        *TrafficRuleGroup `json:"group"`
	SyncedCount  int               `json:"syncedCount"`
	NeedRestart  bool              `json:"needRestart"`
}

type TemplateUpdateRuleItem struct {
	RuleType     string `json:"ruleType"`
	MatchMode    string `json:"matchMode"`
	MatchValue   string `json:"matchValue"`
	DisplayValue string `json:"displayValue"`
}

type TemplateUpdatesPreview struct {
	GroupId          int                      `json:"groupId"`
	GroupName        string                   `json:"groupName"`
	GroupType        string                   `json:"groupType"`
	Builtin          bool                     `json:"builtin"`
	CurrentCount     int                      `json:"currentCount"`
	TemplateCount    int                      `json:"templateCount"`
	MissingRules     []TemplateUpdateRuleItem `json:"missingRules"`
	HasUpdates       bool                     `json:"hasUpdates"`
	AffectedLive     int                      `json:"affectedLive"`
	SkippedSnapshots int                      `json:"skippedSnapshots"`
}

type ApplyTemplateUpdatesRequest struct {
	Domains           []string `json:"domains"`
	ExpectedUpdatedAt int64    `json:"expectedUpdatedAt,omitempty"`
}

type SimpleRuleSyncRequest struct {
	RuleId        string `json:"ruleId" form:"ruleId"`
	TargetGroupId int    `json:"targetGroupId" form:"targetGroupId"`
}

type SimpleRuleSyncPreview struct {
	RuleId          string   `json:"ruleId"`
	InboundName     string   `json:"inboundName"`
	EgressName      string   `json:"egressName"`
	CurrentState    string   `json:"currentState"`
	TargetGroupId   int      `json:"targetGroupId"`
	TargetGroupName string   `json:"targetGroupName"`
	CurrentDomains  []string `json:"currentDomains"`
	TargetDomains   []string `json:"targetDomains"`
	AddedDomains    []string `json:"addedDomains"`
	RemovedDomains  []string `json:"removedDomains"`
}

type normalizedGroupRule struct {
	RuleType     string
	MatchMode    string
	MatchValue   string
	DisplayValue string
	Enabled      bool
}

func canonicalRuleSignature(ruleType, matchMode, matchValue string) string {
	return strings.ToLower(strings.TrimSpace(ruleType)) + "|" +
		strings.ToLower(strings.TrimSpace(matchMode)) + "|" +
		strings.ToLower(strings.TrimSpace(matchValue))
}

func enabledRuleSignatures(rules []*n5model.TrafficPolicyRule) map[string]string {
	sigs := make(map[string]string)
	for _, r := range rules {
		if r == nil || !r.Enabled {
			continue
		}
		sig := canonicalRuleSignature(r.RuleType, r.MatchMode, r.MatchValue)
		sigs[sig] = formatTrafficRuleDisplayValue(r.MatchMode, r.MatchValue)
	}
	return sigs
}

func diffRuleSignatures(current, target map[string]string) (added []string, removed []string) {
	for sig, disp := range target {
		if _, ok := current[sig]; !ok {
			added = append(added, disp)
		}
	}
	for sig, disp := range current {
		if _, ok := target[sig]; !ok {
			removed = append(removed, disp)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}

func syncStateLabel(state string, inboundDisabled bool, ruleDisabled bool, egressInvalid bool) string {
	if egressInvalid {
		return "出口异常"
	}
	if inboundDisabled {
		return "入站已停用"
	}
	if ruleDisabled {
		return "规则已停用"
	}
	switch state {
	case assocStateLive:
		return "已关联"
	case assocStateSnapshotDiverged:
		return "历史快照未同步"
	case assocStateGroupDeleted:
		return "原规则组已删除"
	case assocStateIdentityUncertain:
		return "历史身份待确认（已独立保护）"
	case assocStateLegacySnapshot:
		return "历史规则"
	default:
		return "历史独立规则"
	}
}

func itemMatchesGroup(item *simpleExecutionItem, groupID int, groupType string, groupUid string) bool {
	if item == nil || item.TrafficType != simpleTrafficGroup {
		return false
	}
	mode := strings.ToLower(strings.TrimSpace(item.SyncMode))
	if mode == syncModeGroupDeleted || mode == syncModeIdentityUncertain {
		return false
	}
	gt := normalizeSimpleGroupType(groupType)
	guid := strings.TrimSpace(groupUid)
	itemUid := strings.TrimSpace(item.GroupUid)

	if isBuiltinSimpleGroupType(gt) {
		if itemUid != "" && guid != "" {
			return itemUid == guid
		}
		if normalizeSimpleGroupType(item.GroupType) == gt {
			return true
		}
		return item.GroupId > 0 && item.GroupId == groupID && itemUid == ""
	}

	// Custom rule group: NEVER rely solely on numeric SQLite ID when permanent groupUid exists!
	if guid != "" {
		return itemUid != "" && itemUid == guid
	}
	if itemUid != "" {
		return false
	}
	return item.GroupId > 0 && item.GroupId == groupID
}

func classifyExecutionItemAgainstGroup(item *simpleExecutionItem, itemRules []*n5model.TrafficPolicyRule, group *n5model.TrafficPolicy, groupRules []*n5model.TrafficPolicyRule) (state string, added []string, removed []string) {
	if item != nil {
		mode := strings.ToLower(strings.TrimSpace(item.SyncMode))
		if mode == syncModeGroupDeleted {
			return assocStateGroupDeleted, nil, nil
		}
		if mode == syncModeIdentityUncertain {
			return assocStateIdentityUncertain, nil, nil
		}
	}
	if group == nil {
		return assocStateGroupDeleted, nil, nil
	}
	itemSigs := enabledRuleSignatures(itemRules)
	groupSigs := enabledRuleSignatures(groupRules)
	added, removed = diffRuleSignatures(itemSigs, groupSigs)
	mode := strings.ToLower(strings.TrimSpace(item.SyncMode))
	if mode == syncModeLive {
		return assocStateLive, added, removed
	}
	if mode == syncModeSnapshot {
		return assocStateSnapshotDiverged, added, removed
	}
	// Unmigrated fallback (read-only unit calls): exact match -> live, any diff -> snapshot.
	if len(added) == 0 && len(removed) == 0 && len(itemSigs) > 0 {
		return assocStateLive, nil, nil
	}
	return assocStateSnapshotDiverged, added, removed
}

type assocContext struct {
	assoc       *TrafficRuleGroupAssociation
	policy      *n5model.TrafficPolicy
	binding     *n5model.TrafficPolicyBinding
	inbound     *model.Inbound
	execRemark  *simpleExecutionRemark
	item        *simpleExecutionItem
	itemRules   []*n5model.TrafficPolicyRule
	ruleMap     map[int]*n5model.TrafficPolicyRule
	egressID    int
}

func (s *TrafficRuleGroupService) loadGroupAssociationsTx(tx *gorm.DB, groupPolicy *n5model.TrafficPolicy, meta *simpleRuleGroupRemark, groupRules []*n5model.TrafficPolicyRule) ([]*assocContext, error) {
	if tx == nil {
		tx = database.GetDB()
	}
	policies := make([]*n5model.TrafficPolicy, 0)
	if err := tx.Model(&n5model.TrafficPolicy{}).Order("id asc").Find(&policies).Error; err != nil {
		return nil, err
	}
	bindings := make([]*n5model.TrafficPolicyBinding, 0)
	if err := tx.Model(&n5model.TrafficPolicyBinding{}).Order("id asc").Find(&bindings).Error; err != nil {
		return nil, err
	}
	inbounds := make([]*model.Inbound, 0)
	if err := tx.Model(&model.Inbound{}).Order("id asc").Find(&inbounds).Error; err != nil {
		return nil, err
	}
	egresses := make([]*n5model.Egress, 0)
	if err := tx.Model(&n5model.Egress{}).Order("id asc").Find(&egresses).Error; err != nil {
		return nil, err
	}

	bindingByPolicy := make(map[int]*n5model.TrafficPolicyBinding, len(bindings))
	for _, b := range bindings {
		bindingByPolicy[b.PolicyId] = b
	}
	inboundByID := make(map[int]*model.Inbound, len(inbounds))
	for _, ib := range inbounds {
		inboundByID[ib.Id] = ib
	}
	egressByID := make(map[int]*n5model.Egress, len(egresses))
	for _, eg := range egresses {
		egressByID[eg.Id] = eg
	}

	result := make([]*assocContext, 0)
	for _, policy := range policies {
		binding := bindingByPolicy[policy.Id]
		if binding == nil {
			continue
		}
		inbound := inboundByID[binding.InboundId]
		if inbound == nil {
			continue
		}

		if execRemark, ok := parseSimpleExecutionRemark(policy.Remark); ok {
			rules := make([]*n5model.TrafficPolicyRule, 0)
			if err := tx.Model(&n5model.TrafficPolicyRule{}).Where("policy_id = ?", policy.Id).Order("sort_order asc, id asc").Find(&rules).Error; err != nil {
				return nil, err
			}
			ruleMap := buildRuleMap(rules)
			for _, item := range execRemark.Items {
				if !itemMatchesGroup(item, groupPolicy.Id, meta.GroupType, meta.GroupUid) {
					continue
				}
				itemRules, err := getExecutionItemRules(item, ruleMap)
				if err != nil {
					itemRules = []*n5model.TrafficPolicyRule{}
				}
				egressID, _ := executionItemEgressID(item, ruleMap)
				eg := egressByID[egressID]
				egName := fmt.Sprintf("出口已失效 (#%d)", egressID)
				egInvalid := true
				if eg != nil {
					egName = eg.Name
					egInvalid = !eg.Enabled
					if !eg.Enabled {
						egName += "（已停用）"
					}
				}
				state, added, removed := classifyExecutionItemAgainstGroup(item, itemRules, groupPolicy, groupRules)
				ruleDisabled := !(policy.Enabled && binding.Enabled)
				label := strings.TrimSpace(item.GroupName)
				if label == "" {
					label = groupPolicy.Name
				}
				assoc := &TrafficRuleGroupAssociation{
					RuleId:          buildSimpleRuleID(policy.Id, simpleExecutionItemKey(item)),
					PolicyId:        policy.Id,
					InboundId:       inbound.Id,
					InboundName:     simpleInboundName(inbound),
					InboundProtocol: string(inbound.Protocol),
					InboundPort:     inbound.Port,
					InboundDisabled: !inbound.Enable,
					EgressId:        egressID,
					EgressName:      egName,
					EgressInvalid:   egInvalid,
					TrafficLabel:    label,
					SyncState:       state,
					SyncStateLabel:  syncStateLabel(state, !inbound.Enable, ruleDisabled, egInvalid),
					RuleDisabled:    ruleDisabled,
					AddedDiff:       added,
					RemovedDiff:     removed,
				}
				result = append(result, &assocContext{
					assoc:      assoc,
					policy:     policy,
					binding:    binding,
					inbound:    inbound,
					execRemark: execRemark,
					item:       item,
					itemRules:  itemRules,
					ruleMap:    ruleMap,
					egressID:   egressID,
				})
			}
			continue
		}

		if legacyMeta, ok := parseSimpleRuleRemark(policy.Remark); ok {
			matched := false
			if isBuiltinSimpleGroupType(meta.GroupType) {
				if normalizeSimpleGroupType(legacyMeta.TrafficType) == meta.GroupType || normalizeSimpleGroupType(legacyMeta.GroupType) == meta.GroupType {
					matched = true
				}
			} else if legacyMeta.GroupId > 0 && legacyMeta.GroupId == groupPolicy.Id {
				// Conservative check for legacy n5-simple| custom group snapshot: require plausible creation order & matching name
				nameMatch := strings.TrimSpace(legacyMeta.GroupName) != "" && strings.EqualFold(strings.TrimSpace(legacyMeta.GroupName), strings.TrimSpace(groupPolicy.Name))
				timePlausible := groupPolicy.CreatedAt <= 0 || policy.UpdatedAt <= 0 || groupPolicy.CreatedAt <= policy.UpdatedAt+5000
				if nameMatch && timePlausible {
					matched = true
				}
			}
			if !matched {
				continue
			}
			rules := make([]*n5model.TrafficPolicyRule, 0)
			if err := tx.Model(&n5model.TrafficPolicyRule{}).Where("policy_id = ?", policy.Id).Order("sort_order asc, id asc").Find(&rules).Error; err != nil {
				return nil, err
			}
			ruleMap := buildRuleMap(rules)
			egressID, _ := executionItemEgressID(buildLegacySelectionItem(legacyMeta, rules), ruleMap)
			eg := egressByID[egressID]
			egName := fmt.Sprintf("出口已失效 (#%d)", egressID)
			egInvalid := true
			if eg != nil {
				egName = eg.Name
				egInvalid = !eg.Enabled
			}
			added, removed := diffRuleSignatures(enabledRuleSignatures(rules), enabledRuleSignatures(groupRules))
			ruleDisabled := !(policy.Enabled && binding.Enabled)
			assoc := &TrafficRuleGroupAssociation{
				RuleId:          buildLegacySimpleRuleID(policy.Id),
				PolicyId:        policy.Id,
				InboundId:       inbound.Id,
				InboundName:     simpleInboundName(inbound),
				InboundProtocol: string(inbound.Protocol),
				InboundPort:     inbound.Port,
				InboundDisabled: !inbound.Enable,
				EgressId:        egressID,
				EgressName:      egName,
				EgressInvalid:   egInvalid,
				TrafficLabel:    groupPolicy.Name,
				SyncState:       assocStateLegacySnapshot,
				SyncStateLabel:  syncStateLabel(assocStateLegacySnapshot, !inbound.Enable, ruleDisabled, egInvalid),
				RuleDisabled:    ruleDisabled,
				AddedDiff:       added,
				RemovedDiff:     removed,
			}
			result = append(result, &assocContext{
				assoc:     assoc,
				policy:    policy,
				binding:   binding,
				inbound:   inbound,
				itemRules: rules,
				ruleMap:   ruleMap,
				egressID:  egressID,
			})
		}
	}
	return result, nil
}

func (s *TrafficRuleGroupService) ListGroupAssociations(groupId int) ([]*TrafficRuleGroupAssociation, error) {
	if s.db == nil {
		_ = s.EnsureGroupIdentitiesAndSnapshots()
	}
	policy, meta, err := s.getGroupPolicy(groupId)
	if err != nil {
		return nil, err
	}
	rules, err := s.getPolicyService().ListRules(groupId)
	if err != nil {
		return nil, err
	}
	contexts, err := s.loadGroupAssociationsTx(s.getDB(), policy, meta, rules)
	if err != nil {
		return nil, err
	}
	items := make([]*TrafficRuleGroupAssociation, 0, len(contexts))
	for _, c := range contexts {
		items = append(items, c.assoc)
	}
	return items, nil
}

func normalizeSaveRulesInput(inputs []SaveTrafficRuleGroupRuleInput) ([]normalizedGroupRule, error) {
	result := make([]normalizedGroupRule, 0, len(inputs))
	seen := make(map[string]bool, len(inputs))
	for _, in := range inputs {
		raw := strings.TrimSpace(in.Domain)
		if raw == "" {
			continue
		}
		matchMode, matchValue, displayValue, err := parseCustomDomainRule(raw)
		if err != nil {
			return nil, err
		}
		sig := canonicalRuleSignature("domain", matchMode, matchValue)
		if seen[sig] {
			continue
		}
		seen[sig] = true
		en := true
		if in.Enabled != nil {
			en = *in.Enabled
		}
		result = append(result, normalizedGroupRule{
			RuleType:     "domain",
			MatchMode:    matchMode,
			MatchValue:   matchValue,
			DisplayValue: displayValue,
			Enabled:      en,
		})
	}
	return result, nil
}

func computeGroupDiff(oldRules []*n5model.TrafficPolicyRule, newRules []normalizedGroupRule) TrafficRuleGroupDiff {
	oldBySig := make(map[string]*n5model.TrafficPolicyRule, len(oldRules))
	for _, r := range oldRules {
		if r == nil {
			continue
		}
		oldBySig[canonicalRuleSignature(r.RuleType, r.MatchMode, r.MatchValue)] = r
	}
	newBySig := make(map[string]normalizedGroupRule, len(newRules))
	for _, r := range newRules {
		newBySig[canonicalRuleSignature(r.RuleType, r.MatchMode, r.MatchValue)] = r
	}
	diff := TrafficRuleGroupDiff{
		Added:    []string{},
		Modified: []string{},
		Deleted:  []string{},
		Toggled:  []string{},
	}
	for sig, nr := range newBySig {
		if or, ok := oldBySig[sig]; !ok {
			diff.Added = append(diff.Added, nr.DisplayValue)
		} else if or.Enabled != nr.Enabled {
			state := "停用"
			if nr.Enabled {
				state = "启用"
			}
			diff.Toggled = append(diff.Toggled, fmt.Sprintf("%s (%s)", nr.DisplayValue, state))
		}
	}
	for sig, or := range oldBySig {
		if _, ok := newBySig[sig]; !ok {
			diff.Deleted = append(diff.Deleted, formatTrafficRuleDisplayValue(or.MatchMode, or.MatchValue))
		}
	}
	sort.Strings(diff.Added)
	sort.Strings(diff.Deleted)
	sort.Strings(diff.Toggled)
	return diff
}

func (s *TrafficRuleGroupService) PreviewSaveGroup(groupId int, req *SaveTrafficRuleGroupRequest) (*TrafficRuleGroupSavePreview, error) {
	if req == nil {
		return nil, common.NewError("save request is nil")
	}
	if s.db == nil {
		_ = s.EnsureGroupIdentitiesAndSnapshots()
	}
	policy, meta, err := s.getGroupPolicy(groupId)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = policy.Name
	}
	oldRules, err := s.getPolicyService().ListRules(groupId)
	if err != nil {
		return nil, err
	}
	normRules, err := normalizeSaveRulesInput(req.Rules)
	if err != nil {
		return nil, err
	}
	contexts, err := s.loadGroupAssociationsTx(s.getDB(), policy, meta, oldRules)
	if err != nil {
		return nil, err
	}
	diff := computeGroupDiff(oldRules, normRules)

	affected := make([]*TrafficRuleGroupAssociation, 0)
	skipped := 0
	conflicts := make([]*TrafficRuleGroupConflictItem, 0)

	// Build candidate conflict entries for proposed enabled rules
	for _, ctx := range contexts {
		if ctx.assoc.SyncState == assocStateLive {
			affected = append(affected, ctx.assoc)
			// Check conflicts against other items in this inbound's execution policy
			if ctx.execRemark != nil && ctx.item != nil {
				pCtx := &simplePolicyContext{
					Policy:     ctx.policy,
					Binding:    ctx.binding,
					Inbound:    ctx.inbound,
					ExecRemark: ctx.execRemark,
					RuleMap:    ctx.ruleMap,
				}
				excludeKey := simpleExecutionItemKey(ctx.item)
				otherCandidates := (&RuleService{}).conflictCandidatesForContext(pCtx, excludeKey)
				newItem := &simpleExecutionItem{
					TrafficType: simpleTrafficGroup,
					GroupId:     groupId,
					GroupName:   name,
					GroupType:   meta.GroupType,
				}
				itemLabel := simpleConflictItemLabel(newItem)
				for _, nr := range normRules {
					if !nr.Enabled {
						continue
					}
					curCand := &simpleRuleConflictCandidate{
						ItemKey:    excludeKey,
						ItemLabel:  itemLabel,
						RuleType:   nr.RuleType,
						MatchMode:  nr.MatchMode,
						MatchValue: nr.MatchValue,
						Priority:   simpleBusinessPriority(newItem, &n5model.TrafficPolicyRule{MatchMode: nr.MatchMode}),
					}
					for _, existing := range otherCandidates {
						if overlap, rel := simpleRuleOverlap(curCand, existing); overlap {
							c := buildSimpleRuleConflict(curCand, existing, rel)
							conflicts = append(conflicts, &TrafficRuleGroupConflictItem{
								InboundId:   ctx.assoc.InboundId,
								InboundName: ctx.assoc.InboundName,
								EgressName:  ctx.assoc.EgressName,
								Message:     c.Message,
							})
							if len(conflicts) >= 10 {
								break
							}
						}
					}
					if len(conflicts) >= 10 {
						break
					}
				}
			}
		} else {
			skipped++
		}
	}

	fallbackWarn := ""
	if len(diff.Deleted) > 0 || len(diff.Toggled) > 0 {
		if len(affected) > 0 {
			fallbackWarn = "被移除或停用的域名将不再由该规则组匹配，相关流量将改走剩余规则、默认出口或直连。"
		}
	}

	hasChanges := name != policy.Name || len(diff.Added) > 0 || len(diff.Deleted) > 0 || len(diff.Toggled) > 0
	return &TrafficRuleGroupSavePreview{
		GroupId:              groupId,
		GroupUid:             meta.GroupUid,
		GroupName:            name,
		GroupUpdatedAt:       policy.UpdatedAt,
		AssociationDigest:    computeAssociationScopeDigest(contexts),
		Diff:                 diff,
		HasChanges:           hasChanges,
		AffectedAssociations: affected,
		SkippedSnapshots:     skipped,
		HasConflicts:         len(conflicts) > 0,
		Conflicts:            conflicts,
		FallbackWarning:      fallbackWarn,
	}, nil
}

func (s *TrafficRuleGroupService) syncLiveAssociationsTx(tx *gorm.DB, groupPolicy *n5model.TrafficPolicy, groupMeta *simpleRuleGroupRemark, newName string, enabledRules []*n5model.TrafficPolicyRule, contexts []*assocContext) (int, int, error) {
	synced := 0
	activeSynced := 0
	for _, ctx := range contexts {
		if ctx.assoc.SyncState != assocStateLive || ctx.execRemark == nil || ctx.item == nil {
			continue
		}
		if ctx.egressID <= 0 {
			continue
		}
		// Delete ONLY this execution item's previous rule IDs; preserve all other items on the same inbound!
		for _, oldRuleID := range ctx.item.RuleIDs {
			if err := tx.Delete(&n5model.TrafficPolicyRule{}, oldRuleID).Error; err != nil {
				return 0, 0, err
			}
		}
		// Find current max sort_order on target policy
		var maxSort int
		tx.Model(&n5model.TrafficPolicyRule{}).Where("policy_id = ?", ctx.policy.Id).Select("coalesce(max(sort_order), 0)").Scan(&maxSort)

		newRuleIDs := make([]int, 0, len(enabledRules))
		for idx, gr := range enabledRules {
			rec := &n5model.TrafficPolicyRule{
				PolicyId:   ctx.policy.Id,
				RuleType:   gr.RuleType,
				MatchMode:  gr.MatchMode,
				MatchValue: gr.MatchValue,
				TargetType: "egress",
				TargetId:   ctx.egressID,
				SortOrder:  maxSort + idx + 1,
				Enabled:    true,
			}
			if err := tx.Create(rec).Error; err != nil {
				return 0, 0, err
			}
			newRuleIDs = append(newRuleIDs, rec.Id)
		}

		ctx.item.GroupId = groupPolicy.Id
		if groupMeta != nil && strings.TrimSpace(groupMeta.GroupUid) != "" {
			ctx.item.GroupUid = groupMeta.GroupUid
		}
		ctx.item.GroupName = newName
		ctx.item.RuleIDs = newRuleIDs
		ctx.item.SyncMode = syncModeLive

		encodedRemark, _, err := buildSimpleExecutionRemark(ctx.execRemark)
		if err != nil {
			return 0, 0, err
		}
		ctx.policy.Remark = encodedRemark
		if err := tx.Save(ctx.policy).Error; err != nil {
			return 0, 0, err
		}
		synced++
		if !ctx.assoc.InboundDisabled && !ctx.assoc.RuleDisabled {
			activeSynced++
		}
	}
	return synced, activeSynced, nil
}

func (s *TrafficRuleGroupService) SaveGroupBatch(groupId int, req *SaveTrafficRuleGroupRequest) (*TrafficRuleGroupSaveResult, error) {
	if req == nil {
		return nil, common.NewError("save request is nil")
	}
	normRules, err := normalizeSaveRulesInput(req.Rules)
	if err != nil {
		return nil, err
	}

	var saveRes *TrafficRuleGroupSaveResult
	err = s.runWriteTx(func(tx *gorm.DB) error {
		txSvc := s.WithDB(tx)
		if err := txSvc.ensureGroupIdentitiesAndSnapshotsTx(tx); err != nil {
			return err
		}
		policy, meta, err := txSvc.getGroupPolicy(groupId)
		if err != nil {
			return err
		}
		if req.ExpectedUpdatedAt > 0 && policy.UpdatedAt != req.ExpectedUpdatedAt {
			return common.NewError("数据已发生变化，请刷新后重试")
		}
		name := strings.TrimSpace(req.Name)
		if name == "" {
			name = policy.Name
		}
		oldRules, err := txSvc.getPolicyService().ListRules(groupId)
		if err != nil {
			return err
		}
		contexts, err := txSvc.loadGroupAssociationsTx(tx, policy, meta, oldRules)
		if err != nil {
			return err
		}
		if strings.TrimSpace(req.ExpectedAssociationDigest) != "" {
			curDigest := computeAssociationScopeDigest(contexts)
			if curDigest != strings.TrimSpace(req.ExpectedAssociationDigest) {
				return common.NewError("关联入站范围已发生变化，请重新预览确认后再保存")
			}
		}
		liveCount := 0
		for _, c := range contexts {
			if c.assoc.SyncState == assocStateLive {
				liveCount++
			}
		}

		enabledCount := 0
		for _, r := range normRules {
			if r.Enabled {
				enabledCount++
			}
		}
		if liveCount > 0 && enabledCount == 0 {
			return common.NewError("该规则组正在被出口规则使用，至少需保留一条启用的规则，请先添加替代规则或解除关联")
		}

		diff := computeGroupDiff(oldRules, normRules)
		nameChanged := name != policy.Name
		rulesChanged := len(diff.Added) > 0 || len(diff.Deleted) > 0 || len(diff.Toggled) > 0 || len(normRules) != len(oldRules)
		if !rulesChanged && len(normRules) == len(oldRules) {
			for idx, nr := range normRules {
				or := oldRules[idx]
				if or == nil || or.MatchMode != nr.MatchMode || or.MatchValue != nr.MatchValue || or.Enabled != nr.Enabled {
					rulesChanged = true
					break
				}
			}
		}
		if !nameChanged && !rulesChanged {
			groupView, err := txSvc.GetGroupWithMeta(groupId, meta)
			if err != nil {
				return err
			}
			saveRes = &TrafficRuleGroupSaveResult{
				Group:       groupView,
				SyncedCount: 0,
				NeedRestart: false,
			}
			return nil
		}

		// Update group name
		policy.Name = name
		if err := tx.Save(policy).Error; err != nil {
			return err
		}
		if err := bumpGroupUpdatedAtTx(tx, policy); err != nil {
			return err
		}

		if !rulesChanged {
			// Name-only change: sync group name metadata without rebuilding rules or restarting Xray
			syncedNameCount := 0
			for _, ctx := range contexts {
				if ctx.assoc.SyncState != assocStateLive || ctx.execRemark == nil || ctx.item == nil {
					continue
				}
				ctx.item.GroupName = name
				ctx.item.GroupUid = meta.GroupUid
				ctx.item.SyncMode = syncModeLive
				encoded, _, err := buildSimpleExecutionRemark(ctx.execRemark)
				if err != nil {
					return err
				}
				ctx.policy.Remark = encoded
				if err := tx.Save(ctx.policy).Error; err != nil {
					return err
				}
				syncedNameCount++
			}
			groupView, err := txSvc.GetGroupWithMeta(groupId, meta)
			if err != nil {
				return err
			}
			saveRes = &TrafficRuleGroupSaveResult{
				Group:       groupView,
				SyncedCount: syncedNameCount,
				NeedRestart: false,
			}
			return nil
		}

		// Replace group rules inside the same transaction
		if err := tx.Where("policy_id = ?", groupId).Delete(&n5model.TrafficPolicyRule{}).Error; err != nil {
			return err
		}
		enabledGroupRules := make([]*n5model.TrafficPolicyRule, 0, enabledCount)
		for idx, nr := range normRules {
			rec := &n5model.TrafficPolicyRule{
				PolicyId:   groupId,
				RuleType:   nr.RuleType,
				MatchMode:  nr.MatchMode,
				MatchValue: nr.MatchValue,
				TargetType: "",
				TargetId:   0,
				SortOrder:  idx + 1,
				Enabled:    nr.Enabled,
			}
			if err := tx.Create(rec).Error; err != nil {
				return err
			}
			if !nr.Enabled {
				if err := tx.Model(rec).Update("enabled", false).Error; err != nil {
					return err
				}
				rec.Enabled = false
			}
			if nr.Enabled {
				enabledGroupRules = append(enabledGroupRules, rec)
			}
		}

		effectiveRulesChanged := len(diff.Added) > 0 || len(diff.Deleted) > 0 || len(diff.Toggled) > 0
		syncedCount, activeSynced, err := txSvc.syncLiveAssociationsTx(tx, policy, meta, name, enabledGroupRules, contexts)
		if err != nil {
			return err
		}

		groupView, err := txSvc.GetGroupWithMeta(groupId, meta)
		if err != nil {
			return err
		}
		saveRes = &TrafficRuleGroupSaveResult{
			Group:       groupView,
			SyncedCount: syncedCount,
			NeedRestart: effectiveRulesChanged && activeSynced > 0,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return saveRes, nil
}

func (s *TrafficRuleGroupService) GetTemplateUpdates(groupId int) (*TemplateUpdatesPreview, error) {
	policy, meta, err := s.getGroupPolicy(groupId)
	if err != nil {
		return nil, err
	}
	rules, err := s.getPolicyService().ListRules(groupId)
	if err != nil {
		return nil, err
	}
	preview := &TemplateUpdatesPreview{
		GroupId:      groupId,
		GroupName:    policy.Name,
		GroupType:    meta.GroupType,
		Builtin:      isBuiltinSimpleGroupType(meta.GroupType),
		CurrentCount: len(rules),
		MissingRules: []TemplateUpdateRuleItem{},
	}
	if !preview.Builtin {
		return preview, nil
	}
	def := n5templates.Find(meta.GroupType)
	if def == nil {
		return preview, nil
	}
	preview.TemplateCount = len(def.Rules)
	existingSigs := make(map[string]bool, len(rules))
	for _, r := range rules {
		if r != nil {
			existingSigs[canonicalRuleSignature(r.RuleType, r.MatchMode, r.MatchValue)] = true
		}
	}
	for _, tr := range def.Rules {
		sig := canonicalRuleSignature(tr.RuleType, tr.MatchMode, tr.MatchValue)
		if !existingSigs[sig] {
			preview.MissingRules = append(preview.MissingRules, TemplateUpdateRuleItem{
				RuleType:     tr.RuleType,
				MatchMode:    tr.MatchMode,
				MatchValue:   tr.MatchValue,
				DisplayValue: formatTrafficRuleDisplayValue(tr.MatchMode, tr.MatchValue),
			})
		}
	}
	preview.HasUpdates = len(preview.MissingRules) > 0
	if contexts, err := s.loadGroupAssociationsTx(s.getDB(), policy, meta, rules); err == nil {
		for _, c := range contexts {
			if c.assoc.SyncState == assocStateLive {
				preview.AffectedLive++
			} else {
				preview.SkippedSnapshots++
			}
		}
	}
	return preview, nil
}

func (s *TrafficRuleGroupService) ApplyTemplateUpdates(groupId int, selectedDomains []string) (*TrafficRuleGroupSaveResult, error) {
	return s.ApplyTemplateUpdatesWithExpected(groupId, selectedDomains, 0)
}

func (s *TrafficRuleGroupService) ApplyTemplateUpdatesWithExpected(groupId int, selectedDomains []string, expectedUpdatedAt int64) (*TrafficRuleGroupSaveResult, error) {
	var saveRes *TrafficRuleGroupSaveResult
	err := s.runWriteTx(func(tx *gorm.DB) error {
		txSvc := s.WithDB(tx)
		if err := txSvc.ensureGroupIdentitiesAndSnapshotsTx(tx); err != nil {
			return err
		}
		policy, meta, err := txSvc.getGroupPolicy(groupId)
		if err != nil {
			return err
		}
		if expectedUpdatedAt > 0 && policy.UpdatedAt != expectedUpdatedAt {
			return common.NewError("数据已发生变化，请刷新后重试")
		}
		if !isBuiltinSimpleGroupType(meta.GroupType) {
			return common.NewError("仅内置规则组支持检查默认规则更新")
		}
		def := n5templates.Find(meta.GroupType)
		if def == nil {
			return common.NewError("traffic template not found")
		}
		oldRules, err := txSvc.getPolicyService().ListRules(groupId)
		if err != nil {
			return err
		}
		contexts, err := txSvc.loadGroupAssociationsTx(tx, policy, meta, oldRules)
		if err != nil {
			return err
		}

		existingSigs := make(map[string]bool, len(oldRules))
		for _, r := range oldRules {
			if r != nil {
				existingSigs[canonicalRuleSignature(r.RuleType, r.MatchMode, r.MatchValue)] = true
			}
		}
		selectedSet := make(map[string]bool)
		for _, d := range selectedDomains {
			d = strings.ToLower(strings.TrimSpace(d))
			if d != "" {
				selectedSet[d] = true
			}
		}

		maxSort := txSvc.nextGroupRuleSortOrder(groupId) - 1
		addedCount := 0
		for _, tr := range def.Rules {
			sig := canonicalRuleSignature(tr.RuleType, tr.MatchMode, tr.MatchValue)
			if existingSigs[sig] {
				continue
			}
			disp := strings.ToLower(formatTrafficRuleDisplayValue(tr.MatchMode, tr.MatchValue))
			val := strings.ToLower(strings.TrimSpace(tr.MatchValue))
			if len(selectedSet) > 0 && !selectedSet[disp] && !selectedSet[val] {
				continue
			}
			maxSort++
			rec := &n5model.TrafficPolicyRule{
				PolicyId:   groupId,
				RuleType:   tr.RuleType,
				MatchMode:  tr.MatchMode,
				MatchValue: tr.MatchValue,
				TargetType: "",
				TargetId:   0,
				SortOrder:  maxSort,
				Enabled:    true,
			}
			if err := tx.Create(rec).Error; err != nil {
				return err
			}
			existingSigs[sig] = true
			addedCount++
		}

		syncedCount := 0
		activeSynced := 0
		if addedCount > 0 {
			if err := bumpGroupUpdatedAtTx(tx, policy); err != nil {
				return err
			}
			allRules, err := txSvc.getPolicyService().ListRules(groupId)
			if err != nil {
				return err
			}
			enabledRules := make([]*n5model.TrafficPolicyRule, 0, len(allRules))
			for _, r := range allRules {
				if r != nil && r.Enabled {
					enabledRules = append(enabledRules, r)
				}
			}
			syncedCount, activeSynced, err = txSvc.syncLiveAssociationsTx(tx, policy, meta, policy.Name, enabledRules, contexts)
			if err != nil {
				return err
			}
		}
		groupView, err := txSvc.GetGroupWithMeta(groupId, meta)
		if err != nil {
			return err
		}
		saveRes = &TrafficRuleGroupSaveResult{
			Group:       groupView,
			SyncedCount: syncedCount,
			NeedRestart: activeSynced > 0,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return saveRes, nil
}

func (s *RuleService) SyncSimpleRuleToGroup(ruleID string, targetGroupID int) (*SimpleRule, error) {
	return s.withSimpleRuleTransaction(func(txService *RuleService) (*SimpleRule, error) {
		ctx, item, legacy, err := txService.loadSimpleRuleSelection(ruleID)
		if err != nil {
			return nil, err
		}
		if legacy || item == nil || item.TrafficType != simpleTrafficGroup {
			return nil, common.NewError("仅支持同步或重新关联规则组类型的出口规则")
		}
		gid := targetGroupID
		if gid <= 0 {
			gid = item.GroupId
		}
		group, err := txService.getGroupService().GetGroup(gid)
		if err != nil || group == nil || group.Id <= 0 {
			return nil, common.NewError("目标规则组不存在")
		}
		if !group.Enabled {
			return nil, common.NewError("目标规则组已停用，请先启用后再关联")
		}
		egressID, ok := executionItemEgressID(item, ctx.RuleMap)
		if !ok || egressID <= 0 {
			return nil, common.NewError("当前出口规则缺少有效出口")
		}
		egress, err := txService.getEgressService().Get(egressID)
		if err != nil {
			return nil, err
		}
		if !egress.Enabled {
			return nil, common.NewError("当前出口已停用，请先启用或更换出口后再同步")
		}
		// Check duplicate key if switching to a different group on the same inbound
		if gid != item.GroupId || (group.GroupUid != "" && item.GroupUid != "" && group.GroupUid != item.GroupUid) {
			testItem := &simpleExecutionItem{TrafficType: simpleTrafficGroup, GroupId: group.Id, GroupUid: group.GroupUid, GroupType: group.GroupType}
			if existing := findExecutionItemByKey(ctx.ExecRemark, simpleExecutionItemKey(testItem)); existing != nil && existing != item {
				return nil, common.NewError("该入站已关联目标规则组")
			}
		}
		// Delete old item rules and materialize fresh rules from target group
		for _, oldID := range item.RuleIDs {
			if err := txService.getPolicyService().DeleteRule(oldID); err != nil {
				return nil, err
			}
		}
		newIDs, err := txService.appendGroupSnapshotRules(ctx.Policy.Id, egress.Id, group)
		if err != nil {
			return nil, err
		}
		item.GroupId = group.Id
		item.GroupUid = group.GroupUid
		item.GroupName = group.Name
		item.GroupType = group.GroupType
		item.RuleIDs = newIDs
		item.SyncMode = syncModeLive
		if err := txService.saveExecutionRemark(ctx.Policy, ctx.ExecRemark); err != nil {
			return nil, err
		}
		ctx.Rules, _ = txService.getPolicyService().ListRules(ctx.Policy.Id)
		ctx.RuleMap = buildRuleMap(ctx.Rules)
		row, _ := buildSimpleRuleFromExecutionItem(ctx.Policy, ctx.Binding, ctx.Inbound, ctx.Policy.Enabled && ctx.Binding.Enabled, item, ctx.RuleMap, map[int]*n5model.Egress{egress.Id: egress})
		if row != nil {
			row.SyncState = assocStateLive
		}
		return row, nil
	})
}


func (s *RuleService) PreviewSyncSimpleRuleToGroup(ruleID string, targetGroupID int) (*SyncSimpleRulePreview, error) {
	if gs, ok := s.getGroupService().(*TrafficRuleGroupService); ok {
		_ = gs.EnsureGroupIdentitiesAndSnapshots()
	}
	ctx, item, legacy, err := s.loadSimpleRuleSelection(ruleID)
	if err != nil {
		return nil, err
	}
	if legacy || item == nil || item.TrafficType != simpleTrafficGroup {
		return nil, common.NewError("仅支持同步或重新关联规则组类型的出口规则")
	}
	gid := targetGroupID
	if gid <= 0 {
		gid = item.GroupId
	}
	group, err := s.getGroupService().GetGroup(gid)
	if err != nil || group == nil || group.Id <= 0 {
		return nil, common.NewError("目标规则组不存在")
	}
	egressID, _ := executionItemEgressID(item, ctx.RuleMap)
	egName := fmt.Sprintf("出口 #%d", egressID)
	if eg, err := s.getEgressService().Get(egressID); err == nil && eg != nil {
		egName = eg.Name
	}
	itemRules, _ := getExecutionItemRules(item, ctx.RuleMap)
	groupPolicy, _ := s.getPolicyService().GetPolicy(group.Id)
	groupRules, _ := s.getPolicyService().ListRules(group.Id)
	itemSigs := enabledRuleSignatures(itemRules)
	groupSigs := enabledRuleSignatures(groupRules)
	added, removed := diffRuleSignatures(itemSigs, groupSigs)
	curState, _, _ := classifyExecutionItemAgainstGroup(item, itemRules, groupPolicy, groupRules)
	return &SyncSimpleRulePreview{
		RuleId:          ruleID,
		InboundId:       ctx.Inbound.Id,
		InboundName:     simpleInboundName(ctx.Inbound),
		EgressId:        egressID,
		EgressName:      egName,
		TargetGroupId:   group.Id,
		TargetGroupUid:  group.GroupUid,
		TargetGroupName: group.Name,
		CurrentState:    curState,
		Added:           added,
		Removed:         removed,
		CurrentCount:    len(itemSigs),
		TargetCount:     len(groupSigs),
	}, nil
}
