package simple

import (
	"fmt"
	"strings"
	"github.com/torr9522/n6-ui/database"
	n5model "github.com/torr9522/n6-ui/database/model/n5"
	"github.com/torr9522/n6-ui/util/common"
	n5service "github.com/torr9522/n6-ui/web/service/n5"
	n5templates "github.com/torr9522/n6-ui/web/service/n5/templates"

	"gorm.io/gorm"
)

const (
	simpleRuleGroupRemarkPrefix = "n5-simple-group|"
	simpleTrafficCustom         = "custom"
)

type TrafficRuleGroup struct {
	Id            int                     `json:"id"`
	GroupUid      string                  `json:"groupUid"`
	Name          string                  `json:"name"`
	GroupType     string                  `json:"groupType"`
	GroupLabel    string                  `json:"groupLabel"`
	KindLabel     string                  `json:"kindLabel"`
	Builtin       bool                    `json:"builtin"`
	Status        string                  `json:"status"`
	Enabled       bool                    `json:"enabled"`
	RuleCount             int                     `json:"ruleCount"`
	SnapshotCount         int                     `json:"snapshotCount"`
	AssociationCount      int                     `json:"associationCount"`
	LiveAssociationCount  int                     `json:"liveAssociationCount"`
	DivergedSnapshotCount int                     `json:"divergedSnapshotCount"`
	HasTemplateUpdates    bool                    `json:"hasTemplateUpdates"`
	DeleteHint            string                  `json:"deleteHint"`
	Rules         []*TrafficRuleGroupRule `json:"rules,omitempty"`
	CreatedAt     int64                   `json:"createdAt"`
	UpdatedAt     int64                   `json:"updatedAt"`
}

type TrafficRuleGroupRule struct {
	Id           int    `json:"id"`
	RuleType     string `json:"ruleType"`
	MatchMode    string `json:"matchMode"`
	MatchValue   string `json:"matchValue"`
	DisplayValue string `json:"displayValue"`
	Enabled      bool   `json:"enabled"`
	SortOrder    int    `json:"sortOrder"`
	NeedRestart  bool   `json:"needRestart,omitempty"`
}

type TrafficRuleGroupOption struct {
	Id        int    `json:"id"`
	GroupUid  string `json:"groupUid"`
	Name      string `json:"name"`
	GroupType string `json:"groupType"`
	RuleCount int    `json:"ruleCount"`
	Enabled   bool   `json:"enabled"`
}

type CreateTrafficRuleGroupRequest struct {
	Name      string `json:"name" form:"name"`
	GroupType string `json:"groupType" form:"groupType"`
}

type UpdateTrafficRuleGroupRequest struct {
	Name string `json:"name" form:"name"`
}

type AddTrafficRuleDomainRequest struct {
	GroupId int    `json:"groupId" form:"groupId"`
	Domain  string `json:"domain" form:"domain"`
}

type UpdateTrafficRuleDomainRequest struct {
	GroupId int    `json:"groupId" form:"groupId"`
	Domain  string `json:"domain" form:"domain"`
}

type TrafficRuleGroupService struct {
	policyService trafficPolicyManager
	db            *gorm.DB
}

func (s *TrafficRuleGroupService) WithDB(tx *gorm.DB) *TrafficRuleGroupService {
	if tx == nil {
		return s
	}
	cp := *s
	cp.db = tx
	if ps, ok := s.getPolicyService().(*n5service.TrafficPolicyService); ok {
		cp.policyService = ps.WithDB(tx)
	}
	return &cp
}

func (s *TrafficRuleGroupService) getDB() *gorm.DB {
	if s != nil && s.db != nil {
		return s.db
	}
	return database.GetDB()
}

func (s *TrafficRuleGroupService) runWriteTx(fn func(tx *gorm.DB) error) error {
	if s != nil && s.db != nil {
		return fn(s.db)
	}
	return database.WithWriteLock(func() error {
		return database.GetDB().Transaction(fn)
	})
}

var builtinSimpleGroupTypes = []string{
	simpleTrafficAI,
	simpleTrafficGame,
	simpleTrafficStreaming,
}

func NewTrafficRuleGroupService() *TrafficRuleGroupService {
	return &TrafficRuleGroupService{
		policyService: &n5service.TrafficPolicyService{},
	}
}

func (s *TrafficRuleGroupService) getPolicyService() trafficPolicyManager {
	if s.policyService != nil {
		return s.policyService
	}
	return &n5service.TrafficPolicyService{}
}

func (s *TrafficRuleGroupService) ListGroups() ([]*TrafficRuleGroup, error) {
	if s.db == nil {
		if err := s.EnsureBuiltinGroups(); err != nil {
			return nil, err
		}
		if err := s.EnsureGroupIdentitiesAndSnapshots(); err != nil {
			return nil, err
		}
	}
	policies, err := s.getPolicyService().List()
	if err != nil {
		return nil, err
	}
	items := make([]*TrafficRuleGroup, 0)
	for _, policy := range policies {
		meta, ok := parseSimpleRuleGroupRemark(policy.Remark)
		if !ok {
			continue
		}
		rules, err := s.getPolicyService().ListRules(policy.Id)
		if err != nil {
			return nil, err
		}
		items = append(items, s.buildTrafficRuleGroupView(policy, rules, meta, false))
	}
	return items, nil
}

func (s *TrafficRuleGroupService) ListGroupOptions() ([]*TrafficRuleGroupOption, error) {
	if s.db == nil {
		if err := s.EnsureBuiltinGroups(); err != nil {
			return nil, err
		}
	}
	groups, err := s.ListGroups()
	if err != nil {
		return nil, err
	}
	items := make([]*TrafficRuleGroupOption, 0, len(groups))
	for _, group := range groups {
		if !group.Enabled {
			continue
		}
		items = append(items, &TrafficRuleGroupOption{
			Id:        group.Id,
			GroupUid:  group.GroupUid,
			Name:      group.Name,
			GroupType: group.GroupType,
			RuleCount: group.RuleCount,
			Enabled:   group.Enabled,
		})
	}
	return items, nil
}

func (s *TrafficRuleGroupService) GetGroup(id int) (*TrafficRuleGroup, error) {
	if s.db == nil {
		_ = s.EnsureGroupIdentitiesAndSnapshots()
	}
	policy, meta, err := s.getGroupPolicy(id)
	if err != nil {
		return nil, err
	}
	rules, err := s.getPolicyService().ListRules(policy.Id)
	if err != nil {
		return nil, err
	}
	return s.buildTrafficRuleGroupView(policy, rules, meta, true), nil
}

func (s *TrafficRuleGroupService) CreateGroup(req *CreateTrafficRuleGroupRequest) (*TrafficRuleGroup, error) {
	if s.db == nil {
		if err := s.EnsureBuiltinGroups(); err != nil {
			return nil, err
		}
		if err := s.EnsureGroupIdentitiesAndSnapshots(); err != nil {
			return nil, err
		}
	}
	if req == nil {
		return nil, common.NewError("traffic rule group request is nil")
	}
	groupType := normalizeSimpleGroupType(req.GroupType)
	if !isSupportedSimpleGroupType(groupType) {
		return nil, common.NewError("unsupported traffic rule group type")
	}
	if err := s.ensureBuiltinGroupAvailable(groupType); err != nil {
		return nil, err
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = defaultSimpleGroupName(groupType)
	}
	if name == "" {
		return nil, common.NewError("group name is required")
	}

	policy, err := s.getPolicyService().Create(&n5model.TrafficPolicy{
		Name:    name,
		Remark:  buildSimpleRuleGroupRemark(groupType),
		Enabled: true,
	})
	if err != nil {
		return nil, err
	}

	if err := s.seedGroupRules(policy.Id, groupType); err != nil {
		_ = s.getPolicyService().DeletePolicy(policy.Id)
		return nil, err
	}
	return s.GetGroup(policy.Id)
}

func (s *TrafficRuleGroupService) UpdateGroup(id int, req *UpdateTrafficRuleGroupRequest) (*TrafficRuleGroup, error) {
	if req == nil {
		return nil, common.NewError("traffic rule group request is nil")
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return nil, common.NewError("group name is required")
	}
	var updated *TrafficRuleGroup
	err := s.runWriteTx(func(tx *gorm.DB) error {
		txSvc := s.WithDB(tx)
		policy, meta, err := txSvc.getGroupPolicy(id)
		if err != nil {
			return err
		}
		oldRules, err := txSvc.getPolicyService().ListRules(id)
		if err != nil {
			return err
		}
		contexts, err := txSvc.loadGroupAssociationsTx(tx, policy, meta, oldRules)
		if err != nil {
			return err
		}
		if err := txSvc.ensureGroupIdentitiesAndSnapshotsTx(tx); err != nil {
			return err
		}
		policy, meta, err = txSvc.getGroupPolicy(id)
		if err != nil {
			return err
		}
		policy.Name = name
		if err := tx.Save(policy).Error; err != nil {
			return err
		}
		if err := bumpGroupUpdatedAtTx(tx, policy); err != nil {
			return err
		}
		// Sync new group name into all live associated execution policies without altering egresses or rules
		for _, ctx := range contexts {
			if ctx.assoc.SyncState != assocStateLive || ctx.execRemark == nil || ctx.item == nil {
				continue
			}
			ctx.item.GroupName = name
			ctx.item.SyncMode = syncModeLive
			encoded, _, err := buildSimpleExecutionRemark(ctx.execRemark)
			if err != nil {
				return err
			}
			ctx.policy.Remark = encoded
			if err := tx.Save(ctx.policy).Error; err != nil {
				return err
			}
		}
		updated, err = txSvc.GetGroupWithMeta(policy.Id, meta)
		return err
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func formatGroupRefNames(contexts []*assocContext) string {
	names := make([]string, 0)
	for _, c := range contexts {
		if c.assoc.SyncState == assocStateLive {
			names = append(names, fmt.Sprintf("%s → %s", c.assoc.InboundName, c.assoc.EgressName))
		}
	}
	if len(names) == 0 {
		return ""
	}
	if len(names) <= 5 {
		return strings.Join(names, "、")
	}
	return fmt.Sprintf("%s 等共 %d 条", strings.Join(names[:5], "、"), len(names))
}

func (s *TrafficRuleGroupService) DeleteGroup(id int) error {
	return s.runWriteTx(func(tx *gorm.DB) error {
		txSvc := s.WithDB(tx)
		policy, meta, err := txSvc.getGroupPolicy(id)
		if err != nil {
			return err
		}
		if isBuiltinSimpleGroupType(meta.GroupType) {
			return common.NewError("内置规则组不可删除")
		}
		rules, err := txSvc.getPolicyService().ListRules(id)
		if err != nil {
			return err
		}
		contexts, err := txSvc.loadGroupAssociationsTx(tx, policy, meta, rules)
		if err != nil {
			return err
		}
		if refText := formatGroupRefNames(contexts); refText != "" {
			return common.NewErrorf("该规则组正在被以下出口规则使用，请先解除关联后再删除（%s）", refText)
		}
		return txSvc.getPolicyService().DeletePolicy(id)
	})
}

func (s *TrafficRuleGroupService) EnsureBuiltinGroups() error {
	return s.runWriteTx(func(tx *gorm.DB) error {
		txSvc := s.WithDB(tx)
		for _, groupType := range builtinSimpleGroupTypes {
			exists, err := txSvc.builtinGroupExists(groupType)
			if err != nil {
				return err
			}
			if exists {
				continue
			}
			policy, err := txSvc.getPolicyService().Create(&n5model.TrafficPolicy{
				Name:    defaultSimpleGroupName(groupType),
				Remark:  buildSimpleRuleGroupRemark(groupType),
				Enabled: true,
			})
			if err != nil {
				return err
			}
			if err := txSvc.seedGroupRules(policy.Id, groupType); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *TrafficRuleGroupService) builtinGroupExists(groupType string) (bool, error) {
	policies, err := s.getPolicyService().List()
	if err != nil {
		return false, err
	}
	for _, policy := range policies {
		meta, ok := parseSimpleRuleGroupRemark(policy.Remark)
		if !ok {
			continue
		}
		if meta.GroupType == groupType {
			return true, nil
		}
	}
	return false, nil
}

func (s *TrafficRuleGroupService) AddDomainRule(req *AddTrafficRuleDomainRequest) (*TrafficRuleGroupRule, error) {
	if req == nil {
		return nil, common.NewError("traffic rule request is nil")
	}
	matchMode, matchValue, _, err := parseCustomDomainRule(req.Domain)
	if err != nil {
		return nil, err
	}
	var created *TrafficRuleGroupRule
	err = s.runWriteTx(func(tx *gorm.DB) error {
		txSvc := s.WithDB(tx)
		if err := txSvc.ensureGroupIdentitiesAndSnapshotsTx(tx); err != nil {
			return err
		}
		policy, meta, err := txSvc.getGroupPolicy(req.GroupId)
		if err != nil {
			return err
		}
		oldRules, err := txSvc.getPolicyService().ListRules(req.GroupId)
		if err != nil {
			return err
		}
		contexts, err := txSvc.loadGroupAssociationsTx(tx, policy, meta, oldRules)
		if err != nil {
			return err
		}
		sig := canonicalRuleSignature("domain", matchMode, matchValue)
		for _, r := range oldRules {
			if r != nil && canonicalRuleSignature(r.RuleType, r.MatchMode, r.MatchValue) == sig {
				return common.NewError("该域名规则已存在")
			}
		}
		record := &n5model.TrafficPolicyRule{
			PolicyId:   req.GroupId,
			RuleType:   "domain",
			MatchMode:  matchMode,
			MatchValue: matchValue,
			TargetType: "",
			TargetId:   0,
			SortOrder:  txSvc.nextGroupRuleSortOrder(req.GroupId),
			Enabled:    true,
		}
		if err := tx.Create(record).Error; err != nil {
			return err
		}
		enabledRules := make([]*n5model.TrafficPolicyRule, 0, len(oldRules)+1)
		for _, r := range oldRules {
			if r != nil && r.Enabled {
				enabledRules = append(enabledRules, r)
			}
		}
		enabledRules = append(enabledRules, record)
		if err := bumpGroupUpdatedAtTx(tx, policy); err != nil {
			return err
		}
		_, activeSynced, err := txSvc.syncLiveAssociationsTx(tx, policy, meta, policy.Name, enabledRules, contexts)
		if err != nil {
			return err
		}
		created = toTrafficRuleGroupRule(record)
		created.NeedRestart = activeSynced > 0
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

func (s *TrafficRuleGroupService) DeleteDomainRule(groupId int, ruleId int) error {
	_, err := s.DeleteDomainRuleWithSync(groupId, ruleId)
	return err
}

func (s *TrafficRuleGroupService) DeleteDomainRuleWithSync(groupId int, ruleId int) (bool, error) {
	if ruleId <= 0 {
		return false, common.NewError("invalid traffic rule id")
	}
	needRestart := false
	err := s.runWriteTx(func(tx *gorm.DB) error {
		txSvc := s.WithDB(tx)
		if err := txSvc.ensureGroupIdentitiesAndSnapshotsTx(tx); err != nil {
			return err
		}
		policy, meta, err := txSvc.getGroupPolicy(groupId)
		if err != nil {
			return err
		}
		oldRules, err := txSvc.getPolicyService().ListRules(groupId)
		if err != nil {
			return err
		}
		found := false
		deletedWasEnabled := false
		remainingEnabled := make([]*n5model.TrafficPolicyRule, 0, len(oldRules))
		for _, r := range oldRules {
			if r == nil {
				continue
			}
			if r.Id == ruleId {
				found = true
				deletedWasEnabled = r.Enabled
				continue
			}
			if r.Enabled {
				remainingEnabled = append(remainingEnabled, r)
			}
		}
		if !found {
			return gorm.ErrRecordNotFound
		}
		contexts, err := txSvc.loadGroupAssociationsTx(tx, policy, meta, oldRules)
		if err != nil {
			return err
		}
		liveCount := 0
		for _, c := range contexts {
			if c.assoc.SyncState == assocStateLive {
				liveCount++
			}
		}
		if liveCount > 0 && len(remainingEnabled) == 0 {
			return common.NewError("该规则组正在被出口规则使用，不能删除最后一条启用规则，请先添加替代规则或解除关联")
		}
		if err := tx.Delete(&n5model.TrafficPolicyRule{}, ruleId).Error; err != nil {
			return err
		}
		if err := bumpGroupUpdatedAtTx(tx, policy); err != nil {
			return err
		}
		_, activeSynced, err := txSvc.syncLiveAssociationsTx(tx, policy, meta, policy.Name, remainingEnabled, contexts)
		if err != nil {
			return err
		}
		needRestart = deletedWasEnabled && activeSynced > 0
		return nil
	})
	return needRestart, err
}

func (s *TrafficRuleGroupService) UpdateDomainRule(ruleId int, req *UpdateTrafficRuleDomainRequest) (*TrafficRuleGroupRule, error) {
	if req == nil {
		return nil, common.NewError("traffic rule request is nil")
	}
	if ruleId <= 0 || req.GroupId <= 0 {
		return nil, common.NewError("invalid traffic rule id")
	}
	matchMode, matchValue, _, err := parseCustomDomainRule(req.Domain)
	if err != nil {
		return nil, err
	}
	var updated *TrafficRuleGroupRule
	err = s.runWriteTx(func(tx *gorm.DB) error {
		txSvc := s.WithDB(tx)
		if err := txSvc.ensureGroupIdentitiesAndSnapshotsTx(tx); err != nil {
			return err
		}
		policy, meta, err := txSvc.getGroupPolicy(req.GroupId)
		if err != nil {
			return err
		}
		oldRules, err := txSvc.getPolicyService().ListRules(req.GroupId)
		if err != nil {
			return err
		}
		contexts, err := txSvc.loadGroupAssociationsTx(tx, policy, meta, oldRules)
		if err != nil {
			return err
		}
		record := &n5model.TrafficPolicyRule{}
		if err := tx.Where("id = ? and policy_id = ?", ruleId, req.GroupId).First(record).Error; err != nil {
			return err
		}
		record.RuleType = "domain"
		record.MatchMode = matchMode
		record.MatchValue = matchValue
		if err := tx.Save(record).Error; err != nil {
			return err
		}
		enabledRules := make([]*n5model.TrafficPolicyRule, 0, len(oldRules))
		for _, r := range oldRules {
			if r == nil {
				continue
			}
			if r.Id == record.Id {
				if record.Enabled {
					enabledRules = append(enabledRules, record)
				}
			} else if r.Enabled {
				enabledRules = append(enabledRules, r)
			}
		}
		if err := bumpGroupUpdatedAtTx(tx, policy); err != nil {
			return err
		}
		_, activeSynced, err := txSvc.syncLiveAssociationsTx(tx, policy, meta, policy.Name, enabledRules, contexts)
		if err != nil {
			return err
		}
		updated = toTrafficRuleGroupRule(record)
		updated.NeedRestart = record.Enabled && activeSynced > 0
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func (s *TrafficRuleGroupService) EnableGroup(id int) (*TrafficRuleGroup, error) {
	var out *TrafficRuleGroup
	err := s.runWriteTx(func(tx *gorm.DB) error {
		txSvc := s.WithDB(tx)
		policy, meta, err := txSvc.getGroupPolicy(id)
		if err != nil {
			return err
		}
		if _, err := txSvc.getPolicyService().EnablePolicy(id); err != nil {
			return err
		}
		if err := bumpGroupUpdatedAtTx(tx, policy); err != nil {
			return err
		}
		out, err = txSvc.GetGroupWithMeta(id, meta)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *TrafficRuleGroupService) DisableGroup(id int) (*TrafficRuleGroup, error) {
	var out *TrafficRuleGroup
	err := s.runWriteTx(func(tx *gorm.DB) error {
		txSvc := s.WithDB(tx)
		policy, meta, err := txSvc.getGroupPolicy(id)
		if err != nil {
			return err
		}
		rules, err := txSvc.getPolicyService().ListRules(id)
		if err != nil {
			return err
		}
		contexts, err := txSvc.loadGroupAssociationsTx(tx, policy, meta, rules)
		if err != nil {
			return err
		}
		if refText := formatGroupRefNames(contexts); refText != "" {
			return common.NewErrorf("该规则组正在被以下出口规则使用，请先解除关联后再停用（%s）", refText)
		}
		if _, err := txSvc.getPolicyService().DisablePolicy(id); err != nil {
			return err
		}
		if err := bumpGroupUpdatedAtTx(tx, policy); err != nil {
			return err
		}
		out, err = txSvc.GetGroupWithMeta(id, meta)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *TrafficRuleGroupService) GetGroupWithMeta(id int, meta *simpleRuleGroupRemark) (*TrafficRuleGroup, error) {
	policy, err := s.getPolicyService().GetPolicy(id)
	if err != nil {
		return nil, err
	}
	rules, err := s.getPolicyService().ListRules(id)
	if err != nil {
		return nil, err
	}
	return s.buildTrafficRuleGroupView(policy, rules, meta, true), nil
}

func (s *TrafficRuleGroupService) getGroupPolicy(id int) (*n5model.TrafficPolicy, *simpleRuleGroupRemark, error) {
	if id <= 0 {
		return nil, nil, common.NewError("invalid traffic rule group id")
	}
	policy, err := s.getPolicyService().GetPolicy(id)
	if err != nil {
		return nil, nil, err
	}
	meta, ok := parseSimpleRuleGroupRemark(policy.Remark)
	if !ok {
		return nil, nil, common.NewError("traffic rule group not found")
	}
	return policy, meta, nil
}

func (s *TrafficRuleGroupService) ensureBuiltinGroupAvailable(groupType string) error {
	if groupType == simpleTrafficCustom {
		return nil
	}
	groups, err := s.ListGroups()
	if err != nil {
		return err
	}
	for _, group := range groups {
		if group.GroupType == groupType {
			return common.NewError("builtin traffic rule group already exists")
		}
	}
	return nil
}

func (s *TrafficRuleGroupService) seedGroupRules(policyId int, groupType string) error {
	if groupType == simpleTrafficCustom {
		return nil
	}
	definition := n5templates.Find(groupType)
	if definition == nil {
		return common.NewError("traffic template not found")
	}
	for index, item := range definition.Rules {
		record := &n5model.TrafficPolicyRule{
			PolicyId:   policyId,
			RuleType:   item.RuleType,
			MatchMode:  item.MatchMode,
			MatchValue: item.MatchValue,
			TargetType: "",
			TargetId:   0,
			SortOrder:  index + 1,
			Enabled:    true,
		}
		if err := s.getDB().Create(record).Error; err != nil {
			return err
		}
	}
	return nil
}

func (s *TrafficRuleGroupService) nextGroupRuleSortOrder(policyId int) int {
	record := &n5model.TrafficPolicyRule{}
	if err := s.getDB().
		Where("policy_id = ?", policyId).
		Order("sort_order desc, id desc").
		First(record).Error; err != nil {
		return 1
	}
	return record.SortOrder + 1
}

type simpleRuleGroupRemark struct {
	GroupType string
	GroupUid  string
}

func buildSimpleRuleGroupRemark(groupType string) string {
	gt := normalizeSimpleGroupType(groupType)
	return buildSimpleRuleGroupRemarkWithUid(gt, ensureGroupUidValue(gt, ""))
}

func buildSimpleRuleGroupRemarkWithUid(groupType string, groupUid string) string {
	gt := normalizeSimpleGroupType(groupType)
	uid := ensureGroupUidValue(gt, groupUid)
	return simpleRuleGroupRemarkPrefix + "type=" + gt + "|uid=" + uid
}

func parseSimpleRuleGroupRemark(remark string) (*simpleRuleGroupRemark, bool) {
	remark = strings.TrimSpace(remark)
	if !strings.HasPrefix(remark, simpleRuleGroupRemarkPrefix) {
		return nil, false
	}
	meta := &simpleRuleGroupRemark{}
	parts := strings.Split(remark, "|")
	for _, part := range parts {
		if strings.HasPrefix(part, simpleRuleGroupRemarkPrefix) {
			part = strings.TrimPrefix(part, simpleRuleGroupRemarkPrefix)
		}
		if strings.HasPrefix(part, "type=") {
			meta.GroupType = normalizeSimpleGroupType(strings.TrimPrefix(part, "type="))
		} else if strings.HasPrefix(part, "uid=") {
			meta.GroupUid = strings.TrimSpace(strings.TrimPrefix(part, "uid="))
		}
	}
	if !isSupportedSimpleGroupType(meta.GroupType) {
		return nil, false
	}
	return meta, true
}

func (s *TrafficRuleGroupService) buildTrafficRuleGroupView(policy *n5model.TrafficPolicy, rules []*n5model.TrafficPolicyRule, meta *simpleRuleGroupRemark, includeRules bool) *TrafficRuleGroup {
	item := buildTrafficRuleGroup(policy, rules, meta, includeRules)
	contexts, err := s.loadGroupAssociationsTx(s.getDB(), policy, meta, rules)
	if err == nil {
		liveCount := 0
		divCount := 0
		for _, c := range contexts {
			if c.assoc.SyncState == assocStateLive {
				liveCount++
			} else {
				divCount++
			}
		}
		item.AssociationCount = len(contexts)
		item.LiveAssociationCount = liveCount
		item.DivergedSnapshotCount = divCount
		item.SnapshotCount = len(contexts)
		if liveCount > 0 {
			item.DeleteHint = fmt.Sprintf("该规则组正关联 %d 条出口规则，请先解除关联后再删除", liveCount)
		} else if divCount > 0 {
			item.DeleteHint = fmt.Sprintf("该规则组仍有 %d 条历史独立快照，删除不会影响历史快照运行", divCount)
		} else {
			item.DeleteHint = ""
		}
	}
	if item.Builtin {
		if def := n5templates.Find(meta.GroupType); def != nil {
			existingSigs := make(map[string]bool, len(rules))
			for _, r := range rules {
				if r != nil {
					existingSigs[canonicalRuleSignature(r.RuleType, r.MatchMode, r.MatchValue)] = true
				}
			}
			for _, tr := range def.Rules {
				if !existingSigs[canonicalRuleSignature(tr.RuleType, tr.MatchMode, tr.MatchValue)] {
					item.HasTemplateUpdates = true
					break
				}
			}
		}
	}
	return item
}

func buildTrafficRuleGroup(policy *n5model.TrafficPolicy, rules []*n5model.TrafficPolicyRule, meta *simpleRuleGroupRemark, includeRules bool) *TrafficRuleGroup {
	snapshotCount := countSimpleRuleSnapshots(policy.Id)
	item := &TrafficRuleGroup{
		Id:            policy.Id,
		GroupUid:      meta.GroupUid,
		Name:          policy.Name,
		GroupType:     meta.GroupType,
		GroupLabel:    defaultSimpleGroupName(meta.GroupType),
		KindLabel:     simpleGroupKindLabel(meta.GroupType),
		Builtin:       isBuiltinSimpleGroupType(meta.GroupType),
		Enabled:       policy.Enabled,
		RuleCount:     len(rules),
		SnapshotCount: snapshotCount,
		CreatedAt:     policy.CreatedAt,
		UpdatedAt:     policy.UpdatedAt,
	}
	if policy.Enabled {
		item.Status = "enabled"
	} else {
		item.Status = "disabled"
	}
	if snapshotCount > 0 {
		item.DeleteHint = "该规则组已经生成过执行规则，删除不会影响已有运行规则"
	}
	if includeRules {
		item.Rules = make([]*TrafficRuleGroupRule, 0, len(rules))
		for _, rule := range rules {
			item.Rules = append(item.Rules, toTrafficRuleGroupRule(rule))
		}
	}
	return item
}

func toTrafficRuleGroupRule(rule *n5model.TrafficPolicyRule) *TrafficRuleGroupRule {
	if rule == nil {
		return nil
	}
	return &TrafficRuleGroupRule{
		Id:           rule.Id,
		RuleType:     rule.RuleType,
		MatchMode:    rule.MatchMode,
		MatchValue:   rule.MatchValue,
		DisplayValue: formatTrafficRuleDisplayValue(rule.MatchMode, rule.MatchValue),
		Enabled:      rule.Enabled,
		SortOrder:    rule.SortOrder,
	}
}

func formatTrafficRuleDisplayValue(matchMode string, matchValue string) string {
	matchMode = strings.TrimSpace(strings.ToLower(matchMode))
	matchValue = strings.TrimSpace(matchValue)
	switch matchMode {
	case "exact":
		return "full:" + matchValue
	case "suffix":
		return "domain:" + matchValue
	case "keyword":
		return "keyword:" + matchValue
	case "regexp":
		return "regexp:" + matchValue
	default:
		return matchValue
	}
}

func normalizeSimpleGroupType(groupType string) string {
	return strings.TrimSpace(strings.ToLower(groupType))
}

func isSupportedSimpleGroupType(groupType string) bool {
	switch normalizeSimpleGroupType(groupType) {
	case simpleTrafficAI, simpleTrafficGame, simpleTrafficStreaming, simpleTrafficCustom:
		return true
	default:
		return false
	}
}

func defaultSimpleGroupName(groupType string) string {
	switch normalizeSimpleGroupType(groupType) {
	case simpleTrafficAI:
		return "AI分流"
	case simpleTrafficGame:
		return "游戏分流"
	case simpleTrafficStreaming:
		return "流媒体分流"
	case simpleTrafficCustom:
		return "自定义分流"
	default:
		return ""
	}
}

func simpleGroupKindLabel(groupType string) string {
	if isBuiltinSimpleGroupType(groupType) {
		return "内置"
	}
	return "自定义"
}

func isBuiltinSimpleGroupType(groupType string) bool {
	switch normalizeSimpleGroupType(groupType) {
	case simpleTrafficAI, simpleTrafficGame, simpleTrafficStreaming:
		return true
	default:
		return false
	}
}

func countSimpleRuleSnapshots(groupId int) int {
	if groupId <= 0 {
		return 0
	}
	policies := make([]*n5model.TrafficPolicy, 0)
	if err := database.GetDB().Model(&n5model.TrafficPolicy{}).Order("id asc").Find(&policies).Error; err != nil {
		return 0
	}
	count := 0
	for _, policy := range policies {
		if execRemark, ok := parseSimpleExecutionRemark(policy.Remark); ok {
			for _, item := range execRemark.Items {
				if item == nil {
					continue
				}
				if item.TrafficType != simpleTrafficGroup {
					continue
				}
				if item.GroupId == groupId {
					count++
					break
				}
				if item.GroupId <= 0 && normalizeSimpleGroupType(item.GroupType) == builtinSimpleGroupTypeByID(groupId) {
					count++
					break
				}
			}
			continue
		}
		meta, ok := parseSimpleRuleRemark(policy.Remark)
		if !ok {
			continue
		}
		if meta.TrafficType == simpleTrafficGroup && meta.GroupId == groupId {
			count++
		}
	}
	return count
}

func builtinSimpleGroupTypeByID(groupId int) string {
	if groupId <= 0 {
		return ""
	}
	pol := &n5model.TrafficPolicy{}
	if err := database.GetDB().Model(&n5model.TrafficPolicy{}).Where("id = ?", groupId).First(pol).Error; err != nil {
		return ""
	}
	meta, ok := parseSimpleRuleGroupRemark(pol.Remark)
	if !ok || !isBuiltinSimpleGroupType(meta.GroupType) {
		return ""
	}
	return meta.GroupType
}
