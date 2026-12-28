package n5

import (
	"encoding/base64"
	"encoding/json"
	"sort"
	"strings"
	"github.com/torr9522/n6-ui/database"
	legacyModel "github.com/torr9522/n6-ui/database/model"
	n5model "github.com/torr9522/n6-ui/database/model/n5"
	"github.com/torr9522/n6-ui/logger"

)

const InvalidTargetBlockOutboundTag = "n5-invalid-target-block"

type XrayExtService struct {
}

func (s *XrayExtService) GenerateOutboundFragments() ([]map[string]interface{}, error) {
	return s.GenerateOutboundFragmentsExcluding(nil)
}

func (s *XrayExtService) GenerateOutboundFragmentsExcluding(excludedEgressIDs map[int]bool) ([]map[string]interface{}, error) {
	db := database.GetDB()
	egresses := make([]*n5model.Egress, 0)
	if err := db.Model(&n5model.Egress{}).Where("enabled = ?", true).Order("id asc").Find(&egresses).Error; err != nil {
		return nil, err
	}

	fragments := make([]map[string]interface{}, 0, len(egresses))
	for _, egress := range egresses {
		if excludedEgressIDs != nil && excludedEgressIDs[egress.Id] {
			logger.Warningf("skip quarantined invalid egress: egress_id=%d tag=%s", egress.Id, egress.Tag)
			continue
		}
		obj, err := parseJSONObject(egress.OutboundJSON)
		if err != nil {
			logger.Warningf("skip corrupted egress outbound json: egress_id=%d tag=%s err=%v", egress.Id, egress.Tag, err)
			continue
		}
		if err := validateOutboundShape(egress.Protocol, obj); err != nil {
			logger.Warningf("skip invalid egress outbound shape: egress_id=%d tag=%s err=%v", egress.Id, egress.Tag, err)
			continue
		}
		fragments = append(fragments, obj)
	}
	return fragments, nil
}

func (s *XrayExtService) GenerateRoutingFragments() (map[string]interface{}, error) {
	return s.GenerateRoutingFragmentsExcluding(nil)
}

func (s *XrayExtService) GenerateRoutingFragmentsExcluding(excludedEgressIDs map[int]bool) (map[string]interface{}, error) {
	db := database.GetDB()

	egresses := make([]*n5model.Egress, 0)
	if err := db.Model(&n5model.Egress{}).Where("enabled = ?", true).Find(&egresses).Error; err != nil {
		return nil, err
	}
	egressMap := make(map[int]*n5model.Egress, len(egresses))
	for _, item := range egresses {
		if excludedEgressIDs != nil && excludedEgressIDs[item.Id] {
			continue
		}
		obj, err := parseJSONObject(item.OutboundJSON)
		if err != nil {
			continue
		}
		if err := validateOutboundShape(item.Protocol, obj); err != nil {
			continue
		}
		egressMap[item.Id] = item
	}

	pools := make([]*n5model.EgressPool, 0)
	if err := db.Model(&n5model.EgressPool{}).Where("enabled = ?", true).Find(&pools).Error; err != nil {
		return nil, err
	}
	poolMap := make(map[int]*n5model.EgressPool, len(pools))
	for _, item := range pools {
		poolMap[item.Id] = item
	}

	members := make([]*n5model.EgressPoolMember, 0)
	if err := db.Model(&n5model.EgressPoolMember{}).Where("enabled = ?", true).Order("sort_order asc, id asc").Find(&members).Error; err != nil {
		return nil, err
	}
	memberMap := make(map[int][]*n5model.EgressPoolMember)
	for _, member := range members {
		memberMap[member.PoolId] = append(memberMap[member.PoolId], member)
	}

	balancers := make([]interface{}, 0)
	activePoolMap := make(map[int]*n5model.EgressPool, len(pools))
	poolFallbackOutboundTag := make(map[int]string)
	for _, pool := range pools {
		selectors := make([]string, 0)
		for _, member := range memberMap[pool.Id] {
			egress, ok := egressMap[member.EgressId]
			if !ok {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(egress.LastStatus), egressTestStatusFailed) {
				continue
			}
			selectors = append(selectors, egress.Tag)
		}
		if len(selectors) == 0 {
			if pool.FallbackType == targetTypeEgress && pool.FallbackTargetId > 0 {
				if fbEg, ok := egressMap[pool.FallbackTargetId]; ok && fbEg != nil {
					logger.Warningf("egress pool has no active healthy members, falling back to configured egress: pool_id=%d fallback_tag=%s", pool.Id, fbEg.Tag)
					poolFallbackOutboundTag[pool.Id] = fbEg.Tag
					continue
				}
			}
			logger.Warningf("egress pool has no active healthy members, isolating references to blackhole: pool_id=%d tag=%s", pool.Id, pool.Tag)
			continue
		}
		activePoolMap[pool.Id] = pool
		balancer := map[string]interface{}{
			"tag":      pool.Tag,
			"selector": selectors,
		}
		if pool.Strategy != "" {
			balancer["strategy"] = map[string]interface{}{
				"type": pool.Strategy,
			}
		}
		if pool.FallbackType != "" && pool.FallbackTargetId > 0 {
			tag, _, err := resolveTargetTag(pool.FallbackType, pool.FallbackTargetId, egressMap, poolMap)
			if err != nil {
				logger.Warningf("egress pool fallback target invalid, isolating fallback to blackhole: pool_id=%d fallback_type=%s fallback_target_id=%d err=%v", pool.Id, pool.FallbackType, pool.FallbackTargetId, err)
				balancer["fallbackTag"] = InvalidTargetBlockOutboundTag
			} else {
				balancer["fallbackTag"] = tag
			}
		}
		balancers = append(balancers, balancer)
	}

	policies := make([]*n5model.TrafficPolicy, 0)
	if err := db.Model(&n5model.TrafficPolicy{}).Where("enabled = ?", true).Find(&policies).Error; err != nil {
		return nil, err
	}
	policyMap := make(map[int]*n5model.TrafficPolicy, len(policies))
	for _, policy := range policies {
		policyMap[policy.Id] = policy
	}

	rules := make([]*n5model.TrafficPolicyRule, 0)
	if err := db.Model(&n5model.TrafficPolicyRule{}).Where("enabled = ?", true).Order("policy_id asc, sort_order asc, id asc").Find(&rules).Error; err != nil {
		return nil, err
	}
	ruleMap := make(map[int][]*n5model.TrafficPolicyRule)
	for _, rule := range rules {
		ruleMap[rule.PolicyId] = append(ruleMap[rule.PolicyId], rule)
	}

	bindings := make([]*n5model.TrafficPolicyBinding, 0)
	if err := db.Model(&n5model.TrafficPolicyBinding{}).Where("enabled = ?", true).Order("id asc").Find(&bindings).Error; err != nil {
		return nil, err
	}

	// Batch-load referenced inbounds once to avoid N+1 SQLite queries during routing generation.
	inboundMap := make(map[int]*legacyModel.Inbound)
	if len(bindings) > 0 {
		inboundList := make([]*legacyModel.Inbound, 0)
		if err := db.Model(&legacyModel.Inbound{}).Find(&inboundList).Error; err != nil {
			return nil, err
		}
		for _, item := range inboundList {
			if item != nil {
				inboundMap[item.Id] = item
			}
		}
	}

	routingRules := make([]interface{}, 0)
	for _, binding := range bindings {
		policy, ok := policyMap[binding.PolicyId]
		if !ok {
			continue
		}
		inbound, exists := inboundMap[binding.InboundId]
		if !exists || inbound == nil {
			// Restored databases can contain historical bindings whose inbound no longer exists.
			logger.Warningf("skip dangling traffic policy binding: binding_id=%d inbound_id=%d policy_id=%d", binding.Id, binding.InboundId, binding.PolicyId)
			continue
		}
		if !inbound.Enable || inbound.Tag == "" {
			continue
		}

		// Coalesce immediately consecutive rules with identical (inboundTag, ruleType, targetField, targetTag).
		// Strictly preserves first-match-wins priority and never mixes domain & ip (which Xray evaluates as AND).
		var (
			lastRule        map[string]interface{}
			lastRuleType    string
			lastTargetField string
			lastTargetTag   string
		)
		for _, rule := range sortedRoutingRulesForPolicy(policy, ruleMap[policy.Id]) {
			var matchField, matchVal string
			switch rule.RuleType {
			case ruleTypeDomain:
				matchField = "domain"
				matchVal = toDomainMatcher(rule.MatchMode, rule.MatchValue)
			case ruleTypeIP:
				matchField = "ip"
				matchVal = rule.MatchValue
			default:
				continue
			}

			targetField := "outboundTag"
			targetTag := ""
			tag, isBalancer, err := resolveTargetTagWithFallback(rule.TargetType, rule.TargetId, egressMap, activePoolMap, poolFallbackOutboundTag)
			if err != nil {
				logger.Warningf("isolate invalid rule target to blackhole: inbound_id=%d inbound_tag=%s policy_id=%d rule_id=%d target_type=%s target_id=%d err=%v",
					inbound.Id, inbound.Tag, policy.Id, rule.Id, rule.TargetType, rule.TargetId, err)
				targetTag = InvalidTargetBlockOutboundTag
			} else if isBalancer {
				targetField = "balancerTag"
				targetTag = tag
			} else {
				targetTag = tag
			}

			if lastRule != nil && lastRuleType == rule.RuleType && lastTargetField == targetField && lastTargetTag == targetTag {
				existing := lastRule[matchField].([]string)
				lastRule[matchField] = append(existing, matchVal)
				continue
			}

			routingRule := map[string]interface{}{
				"type":       "field",
				"inboundTag": []string{inbound.Tag},
				matchField:   []string{matchVal},
				targetField:  targetTag,
			}
			routingRules = append(routingRules, routingRule)
			lastRule = routingRule
			lastRuleType = rule.RuleType
			lastTargetField = targetField
			lastTargetTag = targetTag
		}

		if policy.DefaultTargetType != "" && policy.DefaultTargetId > 0 {
			defaultRule := map[string]interface{}{
				"type":       "field",
				"inboundTag": []string{inbound.Tag},
			}
			tag, isBalancer, err := resolveTargetTagWithFallback(policy.DefaultTargetType, policy.DefaultTargetId, egressMap, activePoolMap, poolFallbackOutboundTag)
			if err != nil {
				logger.Warningf("isolate invalid default target to blackhole: inbound_id=%d inbound_tag=%s policy_id=%d target_type=%s target_id=%d err=%v",
					inbound.Id, inbound.Tag, policy.Id, policy.DefaultTargetType, policy.DefaultTargetId, err)
				defaultRule["outboundTag"] = InvalidTargetBlockOutboundTag
			} else if isBalancer {
				defaultRule["balancerTag"] = tag
			} else {
				defaultRule["outboundTag"] = tag
			}
			routingRules = append(routingRules, defaultRule)
		}
	}

	fragment := map[string]interface{}{
		"rules":     routingRules,
		"balancers": balancers,
	}

	data, err := json.Marshal(fragment)
	if err != nil {
		return nil, err
	}

	normalized := make(map[string]interface{})
	if err := json.Unmarshal(data, &normalized); err != nil {
		return nil, err
	}
	return normalized, nil
}

const (
	simpleExecRemarkPrefixForRouting = "n5-simple-exec|"

	simpleRoutingTrafficGroup        = "group"
	simpleRoutingTrafficCustomDomain = "custom-domain"
	simpleRoutingGroupAI             = "ai"
	simpleRoutingGroupGame           = "game"
	simpleRoutingGroupStreaming      = "streaming"
	simpleRoutingGroupCustom         = "custom"
)

type simpleRoutingExecutionRemark struct {
	Version int                           `json:"version"`
	Items   []*simpleRoutingExecutionItem `json:"items"`
}

type simpleRoutingExecutionItem struct {
	TrafficType  string `json:"trafficType"`
	GroupId      int    `json:"groupId,omitempty"`
	GroupName    string `json:"groupName,omitempty"`
	GroupType    string `json:"groupType,omitempty"`
	CustomDomain string `json:"customDomain,omitempty"`
	RuleIDs      []int  `json:"ruleIds,omitempty"`
}

type simpleRoutingRuleRank struct {
	Priority int
	ItemPos  int
	RulePos  int
}

func sortedRoutingRulesForPolicy(policy *n5model.TrafficPolicy, rules []*n5model.TrafficPolicyRule) []*n5model.TrafficPolicyRule {
	if policy == nil || len(rules) <= 1 {
		return rules
	}
	remark, ok := parseSimpleRoutingExecutionRemark(policy.Remark)
	if !ok {
		return rules
	}
	rankByRuleID := make(map[int]simpleRoutingRuleRank)
	for itemPos, item := range remark.Items {
		if item == nil {
			continue
		}
		for rulePos, ruleID := range item.RuleIDs {
			rankByRuleID[ruleID] = simpleRoutingRuleRank{
				Priority: simpleRoutingItemPriority(item, ruleID, rules),
				ItemPos:  itemPos,
				RulePos:  rulePos,
			}
		}
	}
	if len(rankByRuleID) == 0 {
		return rules
	}
	sorted := append([]*n5model.TrafficPolicyRule(nil), rules...)
	originalPos := make(map[int]int, len(sorted))
	for idx, rule := range sorted {
		if rule != nil {
			originalPos[rule.Id] = idx
		}
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		left := sorted[i]
		right := sorted[j]
		if left == nil || right == nil {
			return false
		}
		leftRank, leftOK := rankByRuleID[left.Id]
		rightRank, rightOK := rankByRuleID[right.Id]
		if leftOK != rightOK {
			return leftOK
		}
		if leftOK && rightOK {
			if leftRank.Priority != rightRank.Priority {
				return leftRank.Priority < rightRank.Priority
			}
			if leftRank.ItemPos != rightRank.ItemPos {
				return leftRank.ItemPos < rightRank.ItemPos
			}
			if leftRank.RulePos != rightRank.RulePos {
				return leftRank.RulePos < rightRank.RulePos
			}
		}
		return originalPos[left.Id] < originalPos[right.Id]
	})
	return sorted
}

func parseSimpleRoutingExecutionRemark(remark string) (*simpleRoutingExecutionRemark, bool) {
	remark = strings.TrimSpace(remark)
	if !strings.HasPrefix(remark, simpleExecRemarkPrefixForRouting) {
		return nil, false
	}
	payload := strings.TrimPrefix(remark, simpleExecRemarkPrefixForRouting)
	if len(payload) == 0 {
		return nil, false
	}
	data, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return nil, false
	}
	parsed := &simpleRoutingExecutionRemark{}
	if err := json.Unmarshal(data, parsed); err != nil {
		return nil, false
	}
	if parsed.Version != 1 || parsed.Items == nil {
		return nil, false
	}
	return parsed, true
}

func simpleRoutingItemPriority(item *simpleRoutingExecutionItem, ruleID int, rules []*n5model.TrafficPolicyRule) int {
	if item == nil {
		return 100
	}
	if strings.EqualFold(strings.TrimSpace(item.TrafficType), simpleRoutingTrafficCustomDomain) {
		for _, rule := range rules {
			if rule == nil || rule.Id != ruleID {
				continue
			}
			switch normalizeMatchMode(rule.MatchMode) {
			case domainModeExact:
				return 10
			case domainModeSuffix:
				return 20
			case domainModeKeyword:
				return 30
			case domainModeRegexp:
				return 40
			default:
				return 49
			}
		}
		return 49
	}
	if strings.EqualFold(strings.TrimSpace(item.TrafficType), simpleRoutingTrafficGroup) {
		switch normalizeMatchMode(item.GroupType) {
		case simpleRoutingGroupCustom, "":
			return 50
		case simpleRoutingGroupAI:
			return 60
		case simpleRoutingGroupGame:
			return 70
		case simpleRoutingGroupStreaming:
			return 80
		default:
			return 50
		}
	}
	switch normalizeMatchMode(item.TrafficType) {
	case simpleRoutingGroupAI:
		return 60
	case simpleRoutingGroupGame:
		return 70
	case simpleRoutingGroupStreaming:
		return 80
	default:
		return 100
	}
}

func resolveTargetTagWithFallback(targetType string, targetId int, egressMap map[int]*n5model.Egress, activePoolMap map[int]*n5model.EgressPool, poolFallbackOutboundTag map[int]string) (string, bool, error) {
	if normalizeProtocol(targetType) == targetTypePool {
		if fbTag, ok := poolFallbackOutboundTag[targetId]; ok && fbTag != "" {
			return fbTag, false, nil
		}
	}
	return resolveTargetTag(targetType, targetId, egressMap, activePoolMap)
}
