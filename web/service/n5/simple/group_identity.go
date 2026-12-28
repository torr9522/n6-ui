package simple

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"
	"github.com/torr9522/n6-ui/database"
	n5model "github.com/torr9522/n6-ui/database/model/n5"

	"gorm.io/gorm"
)

const (
	syncModeGroupDeleted      = "group_deleted"
	syncModeIdentityUncertain = "identity_uncertain"

	assocStateIdentityUncertain = "identity_uncertain"
)

func builtinGroupUid(groupType string) string {
	gt := normalizeSimpleGroupType(groupType)
	if isBuiltinSimpleGroupType(gt) {
		return "builtin:" + gt
	}
	return ""
}

func newCustomGroupUid() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("grp-%x", time.Now().UnixNano())
	}
	return "grp-" + hex.EncodeToString(buf)
}

func ensureGroupUidValue(groupType string, existing string) string {
	trimmed := strings.TrimSpace(existing)
	if trimmed != "" {
		return trimmed
	}
	if uid := builtinGroupUid(groupType); uid != "" {
		return uid
	}
	return newCustomGroupUid()
}

// bumpGroupUpdatedAtTx monotonically advances n5_traffic_policies.updated_at inside
// the active write transaction so stale tabs/requests are always rejected even within
// the same millisecond.
func bumpGroupUpdatedAtTx(tx *gorm.DB, policy *n5model.TrafficPolicy) error {
	if tx == nil || policy == nil || policy.Id <= 0 {
		return nil
	}
	next := time.Now().UnixMilli()
	if next <= policy.UpdatedAt {
		next = policy.UpdatedAt + 1
	}
	if err := tx.Model(&n5model.TrafficPolicy{}).Where("id = ?", policy.Id).UpdateColumn("updated_at", next).Error; err != nil {
		return err
	}
	policy.UpdatedAt = next
	return nil
}

// computeAssociationScopeDigest hashes the exact set of live associations so a user
// who previewed N inbounds cannot silently apply to N+1 inbounds if another tab added
// an association before confirmation.
func computeAssociationScopeDigest(contexts []*assocContext) string {
	parts := make([]string, 0, len(contexts))
	for _, ctx := range contexts {
		if ctx == nil || ctx.assoc == nil {
			continue
		}
		if ctx.assoc.SyncState != assocStateLive {
			continue
		}
		parts = append(parts, fmt.Sprintf("%d:%d:%s:%d:%s",
			ctx.assoc.InboundId,
			ctx.assoc.PolicyId,
			ctx.assoc.RuleId,
			ctx.assoc.EgressId,
			ctx.assoc.SyncState,
		))
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:16])
}

// EnsureGroupIdentitiesAndSnapshots idempotently assigns permanent groupUids to
// historical rule groups and persists explicit syncMode & groupUid on historical
// execution items so neither SQLite ID reuse nor transient content coincidence can
// hijack or silently relink historical snapshots.
func (s *TrafficRuleGroupService) EnsureGroupIdentitiesAndSnapshots() error {
	if s != nil && s.db != nil {
		return s.ensureGroupIdentitiesAndSnapshotsTx(s.db)
	}
	if database.GetDB() == nil {
		return nil
	}
	// Fast read-only check to avoid acquiring write lock when everything is already migrated.
	if migrated, err := s.isGroupIdentityMigrationDone(database.GetDB()); err == nil && migrated {
		return nil
	}
	return s.runWriteTx(func(tx *gorm.DB) error {
		return s.WithDB(tx).ensureGroupIdentitiesAndSnapshotsTx(tx)
	})
}

func (s *TrafficRuleGroupService) isGroupIdentityMigrationDone(db *gorm.DB) (bool, error) {
	if db == nil {
		return true, nil
	}
	policies := make([]*n5model.TrafficPolicy, 0)
	if err := db.Model(&n5model.TrafficPolicy{}).Select("id, remark").Find(&policies).Error; err != nil {
		return false, err
	}
	for _, p := range policies {
		if p == nil {
			continue
		}
		if meta, ok := parseSimpleRuleGroupRemark(p.Remark); ok {
			if strings.TrimSpace(meta.GroupUid) == "" {
				return false, nil
			}
			continue
		}
		if execRemark, ok := parseSimpleExecutionRemark(p.Remark); ok {
			for _, item := range execRemark.Items {
				if item == nil || item.TrafficType != simpleTrafficGroup {
					continue
				}
				mode := strings.ToLower(strings.TrimSpace(item.SyncMode))
				if mode == "" {
					return false, nil
				}
				if strings.TrimSpace(item.GroupUid) == "" && mode != syncModeGroupDeleted && mode != syncModeIdentityUncertain {
					return false, nil
				}
			}
		}
	}
	return true, nil
}

func (s *TrafficRuleGroupService) ensureGroupIdentitiesAndSnapshotsTx(tx *gorm.DB) error {
	if tx == nil {
		tx = database.GetDB()
	}
	if tx == nil {
		return nil
	}
	policies := make([]*n5model.TrafficPolicy, 0)
	if err := tx.Model(&n5model.TrafficPolicy{}).Order("id asc").Find(&policies).Error; err != nil {
		return err
	}

	groupByID := make(map[int]*n5model.TrafficPolicy)
	groupMetaByID := make(map[int]*simpleRuleGroupRemark)
	groupByUid := make(map[string]*n5model.TrafficPolicy)
	builtinByType := make(map[string]*n5model.TrafficPolicy)
	justMigratedGroupIDs := make(map[int]bool)

	// Step 1: Ensure every n5-simple-group| policy has an immutable GroupUid.
	for _, p := range policies {
		if p == nil {
			continue
		}
		meta, ok := parseSimpleRuleGroupRemark(p.Remark)
		if !ok {
			continue
		}
		if strings.TrimSpace(meta.GroupUid) == "" {
			meta.GroupUid = ensureGroupUidValue(meta.GroupType, "")
			p.Remark = buildSimpleRuleGroupRemarkWithUid(meta.GroupType, meta.GroupUid)
			if err := tx.Model(&n5model.TrafficPolicy{}).Where("id = ?", p.Id).UpdateColumn("remark", p.Remark).Error; err != nil {
				return err
			}
			justMigratedGroupIDs[p.Id] = true
		}
		groupByID[p.Id] = p
		groupMetaByID[p.Id] = meta
		groupByUid[meta.GroupUid] = p
		if isBuiltinSimpleGroupType(meta.GroupType) {
			builtinByType[meta.GroupType] = p
		}
	}

	// Lazy cache for group enabled rules
	groupRulesCache := make(map[int][]*n5model.TrafficPolicyRule)
	getGroupRules := func(gid int) []*n5model.TrafficPolicyRule {
		if r, ok := groupRulesCache[gid]; ok {
			return r
		}
		r := make([]*n5model.TrafficPolicyRule, 0)
		_ = tx.Model(&n5model.TrafficPolicyRule{}).Where("policy_id = ?", gid).Order("sort_order asc, id asc").Find(&r).Error
		groupRulesCache[gid] = r
		return r
	}

	// Step 2: Persist explicit GroupUid and SyncMode on historical n5-simple-exec| items.
	for _, p := range policies {
		if p == nil {
			continue
		}
		execRemark, ok := parseSimpleExecutionRemark(p.Remark)
		if !ok {
			continue
		}
		needsSave := false
		var execRuleMap map[int]*n5model.TrafficPolicyRule
		loadExecRuleMap := func() map[int]*n5model.TrafficPolicyRule {
			if execRuleMap != nil {
				return execRuleMap
			}
			rules := make([]*n5model.TrafficPolicyRule, 0)
			_ = tx.Model(&n5model.TrafficPolicyRule{}).Where("policy_id = ?", p.Id).Order("sort_order asc, id asc").Find(&rules).Error
			execRuleMap = buildRuleMap(rules)
			return execRuleMap
		}

		for _, item := range execRemark.Items {
			if item == nil || item.TrafficType != simpleTrafficGroup {
				continue
			}
			mode := strings.ToLower(strings.TrimSpace(item.SyncMode))
			uid := strings.TrimSpace(item.GroupUid)
			if mode != "" && (uid != "" || mode == syncModeGroupDeleted || mode == syncModeIdentityUncertain) {
				// Already fully migrated; check if a tracked UID group was deleted externally in DB
				if uid != "" && groupByUid[uid] == nil && mode != syncModeGroupDeleted {
					item.SyncMode = syncModeGroupDeleted
					needsSave = true
				}
				continue
			}

			// Builtin group item
			if isBuiltinSimpleGroupType(item.GroupType) {
				bType := normalizeSimpleGroupType(item.GroupType)
				bg := builtinByType[bType]
				if bg == nil {
					item.SyncMode = syncModeGroupDeleted
					item.GroupUid = ""
					needsSave = true
					continue
				}
				bMeta := groupMetaByID[bg.Id]
				item.GroupId = bg.Id
				item.GroupUid = bMeta.GroupUid
				if mode == "" {
					itemRules, _ := getExecutionItemRules(item, loadExecRuleMap())
					added, removed := diffRuleSignatures(enabledRuleSignatures(itemRules), enabledRuleSignatures(getGroupRules(bg.Id)))
					if len(added) == 0 && len(removed) == 0 && len(enabledRuleSignatures(itemRules)) > 0 {
						item.SyncMode = syncModeLive
					} else {
						item.SyncMode = syncModeSnapshot
					}
				}
				needsSave = true
				continue
			}

			// Custom group item
			if uid != "" {
				gp := groupByUid[uid]
				if gp == nil {
					item.SyncMode = syncModeGroupDeleted
					needsSave = true
					continue
				}
				if mode == "" {
					itemRules, _ := getExecutionItemRules(item, loadExecRuleMap())
					added, removed := diffRuleSignatures(enabledRuleSignatures(itemRules), enabledRuleSignatures(getGroupRules(gp.Id)))
					if len(added) == 0 && len(removed) == 0 && len(enabledRuleSignatures(itemRules)) > 0 {
						item.SyncMode = syncModeLive
					} else {
						item.SyncMode = syncModeSnapshot
					}
					needsSave = true
				}
				continue
			}

			// Legacy custom item (GroupUid == ""): NEVER trust reused ID of an already-UID-stamped new group!
			gp := groupByID[item.GroupId]
			if gp == nil {
				item.SyncMode = syncModeGroupDeleted
				item.GroupUid = ""
				needsSave = true
				continue
			}
			gMeta := groupMetaByID[gp.Id]
			if gMeta == nil || isBuiltinSimpleGroupType(gMeta.GroupType) {
				// Numeric ID collided with a builtin group -> deleted custom group!
				item.SyncMode = syncModeGroupDeleted
				item.GroupUid = ""
				needsSave = true
				continue
			}
			if !justMigratedGroupIDs[gp.Id] {
				// Group already had a fresh UID created AFTER migration, while this item had no UID -> ID reuse!
				item.SyncMode = syncModeGroupDeleted
				item.GroupUid = ""
				needsSave = true
				continue
			}

			// Both the group and execution item existed pre-R2. Verify identity conservatively.
			itemRules, _ := getExecutionItemRules(item, loadExecRuleMap())
			itemSigs := enabledRuleSignatures(itemRules)
			groupSigs := enabledRuleSignatures(getGroupRules(gp.Id))
			added, removed := diffRuleSignatures(itemSigs, groupSigs)
			exactMatch := len(added) == 0 && len(removed) == 0 && len(itemSigs) > 0
			nameMatch := strings.TrimSpace(item.GroupName) != "" && strings.EqualFold(strings.TrimSpace(item.GroupName), strings.TrimSpace(gp.Name))
			timePlausible := gp.CreatedAt <= 0 || p.UpdatedAt <= 0 || gp.CreatedAt <= p.UpdatedAt+5000

			if mode == syncModeLive {
				// R1 candidate explicitly recorded live mode
				if timePlausible && (exactMatch || nameMatch) {
					item.GroupUid = gMeta.GroupUid
				} else {
					item.SyncMode = syncModeIdentityUncertain
					item.GroupUid = ""
				}
				needsSave = true
				continue
			}
			if mode == syncModeSnapshot {
				if timePlausible && nameMatch {
					item.GroupUid = gMeta.GroupUid
				} else {
					item.SyncMode = syncModeIdentityUncertain
					item.GroupUid = ""
				}
				needsSave = true
				continue
			}

			// Legacy DB (SyncMode == ""): strict identity check
			if timePlausible && exactMatch && (nameMatch || strings.TrimSpace(item.GroupName) == "") {
				item.GroupUid = gMeta.GroupUid
				item.SyncMode = syncModeLive
			} else if timePlausible && nameMatch {
				item.GroupUid = gMeta.GroupUid
				item.SyncMode = syncModeSnapshot
			} else {
				// Neither exact+credible nor matching name: conservatively freeze as identity_uncertain
				item.SyncMode = syncModeIdentityUncertain
				item.GroupUid = ""
			}
			needsSave = true
		}

		if needsSave {
			encoded, _, err := buildSimpleExecutionRemark(execRemark)
			if err != nil {
				return err
			}
			if err := tx.Model(&n5model.TrafficPolicy{}).Where("id = ?", p.Id).UpdateColumn("remark", encoded).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

type SyncSimpleRulePreview struct {
	RuleId          string   `json:"ruleId"`
	InboundId       int      `json:"inboundId"`
	InboundName     string   `json:"inboundName"`
	EgressId        int      `json:"egressId"`
	EgressName      string   `json:"egressName"`
	TargetGroupId   int      `json:"targetGroupId"`
	TargetGroupUid  string   `json:"targetGroupUid"`
	TargetGroupName string   `json:"targetGroupName"`
	CurrentState    string   `json:"currentState"`
	Added           []string `json:"added"`
	Removed         []string `json:"removed"`
	CurrentCount    int      `json:"currentCount"`
	TargetCount     int      `json:"targetCount"`
}
