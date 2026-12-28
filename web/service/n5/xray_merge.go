package n5

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/torr9522/n6-ui/database"
	n5model "github.com/torr9522/n6-ui/database/model/n5"
	"github.com/torr9522/n6-ui/xray"
	"strings"
)

const (
	xrayHistorySourceN5Merge   = "n5-merge"
	xrayHistoryStatusGenerated = "generated"
	xrayHistoryStatusValidated = "validated"
	xrayHistoryStatusApplied   = "applied"
	xrayHistoryStatusFailed    = "failed"
)

func XrayHistoryStatusValidated() string {
	return xrayHistoryStatusValidated
}

func XrayHistoryStatusApplied() string {
	return xrayHistoryStatusApplied
}

func XrayHistoryStatusFailed() string {
	return xrayHistoryStatusFailed
}

type XrayMergeService struct {
	xrayExt XrayExtService
}

type XrayMergeResult struct {
	Config              *xray.Config
	HistoryID           int
	BaseConfigHash      string
	ExtensionConfigHash string
	ConfigHash          string
	OutboundCount       int
	RoutingRuleCount    int
	BindingCount        int
}

func (s *XrayMergeService) Merge(base *xray.Config) (*xray.Config, error) {
	result, err := s.MergeWithMeta(base)
	if err != nil {
		return nil, err
	}
	return result.Config, nil
}

func (s *XrayMergeService) MergeWithMeta(base *xray.Config) (*XrayMergeResult, error) {
	return s.MergeWithMetaExcluding(base, nil)
}

func (s *XrayMergeService) MergeWithMetaExcluding(base *xray.Config, excludedEgressIDs map[int]bool) (*XrayMergeResult, error) {
	if base == nil {
		base = &xray.Config{}
	}

	merged := cloneXrayConfig(base)
	baseHash, err := hashXrayConfig(base)
	if err != nil {
		return nil, err
	}

	n5Outbounds, err := s.xrayExt.GenerateOutboundFragmentsExcluding(excludedEgressIDs)
	if err != nil {
		return nil, err
	}

	n5Routing, err := s.xrayExt.GenerateRoutingFragmentsExcluding(excludedEgressIDs)
	if err != nil {
		return nil, err
	}
	n5Routing = filterRoutingByActiveInbounds(merged, n5Routing)
	if routingUsesOutboundTag(n5Routing, InvalidTargetBlockOutboundTag) {
		safeTag, needInject := resolveSafeBlackholeOutboundTag(merged, n5Outbounds, InvalidTargetBlockOutboundTag)
		if safeTag != InvalidTargetBlockOutboundTag {
			rewriteRoutingOutboundTag(n5Routing, InvalidTargetBlockOutboundTag, safeTag)
		}
		if needInject {
			n5Outbounds = append(n5Outbounds, map[string]interface{}{
				"tag":      safeTag,
				"protocol": "blackhole",
				"settings": map[string]interface{}{},
			})
		}
	}
	if err := mergeOutboundConfigs(merged, n5Outbounds); err != nil {
		return nil, err
	}
	if err := mergeRoutingConfig(merged, n5Routing); err != nil {
		return nil, err
	}

	extensionHash, err := hashJSONValue(map[string]interface{}{
		"outbounds": n5Outbounds,
		"routing":   n5Routing,
	})
	if err != nil {
		return nil, err
	}
	configHash, configJSON, err := serializeXrayConfig(merged)
	if err != nil {
		return nil, err
	}
	routingRuleCount, err := countRoutingRules(n5Routing)
	if err != nil {
		return nil, err
	}
	bindingCount, err := countEnabledBindings()
	if err != nil {
		return nil, err
	}

	history := &n5model.XrayConfigHistory{
		Source:              xrayHistorySourceN5Merge,
		BaseConfigHash:      baseHash,
		ExtensionConfigHash: extensionHash,
		ConfigHash:          configHash,
		ConfigJSON:          configJSON,
		ApplyStatus:         xrayHistoryStatusGenerated,
	}
	if err := database.WithWriteLock(func() error {
		return database.GetDB().Create(history).Error
	}); err != nil {
		return nil, err
	}

	return &XrayMergeResult{
		Config:              merged,
		HistoryID:           history.Id,
		BaseConfigHash:      baseHash,
		ExtensionConfigHash: extensionHash,
		ConfigHash:          configHash,
		OutboundCount:       len(n5Outbounds),
		RoutingRuleCount:    routingRuleCount,
		BindingCount:        bindingCount,
	}, nil
}

func (s *XrayMergeService) UpdateHistoryStatus(historyID int, status string, applyErr error) error {
	if historyID <= 0 {
		return nil
	}

	updates := map[string]interface{}{
		"apply_status": status,
		"apply_error":  "",
	}
	if applyErr != nil {
		updates["apply_error"] = strings.TrimSpace(applyErr.Error())
	}

	return database.WithWriteLock(func() error {
		return database.GetDB().Model(&n5model.XrayConfigHistory{}).
			Where("id = ?", historyID).
			Updates(updates).Error
	})
}

func cloneXrayConfig(base *xray.Config) *xray.Config {
	clone := &xray.Config{
		LogConfig:       append([]byte(nil), base.LogConfig...),
		RouterConfig:    append([]byte(nil), base.RouterConfig...),
		DNSConfig:       append([]byte(nil), base.DNSConfig...),
		OutboundConfigs: append([]byte(nil), base.OutboundConfigs...),
		Transport:       append([]byte(nil), base.Transport...),
		Policy:          append([]byte(nil), base.Policy...),
		API:             append([]byte(nil), base.API...),
		Stats:           append([]byte(nil), base.Stats...),
		Reverse:         append([]byte(nil), base.Reverse...),
		FakeDNS:         append([]byte(nil), base.FakeDNS...),
	}
	if len(base.InboundConfigs) > 0 {
		clone.InboundConfigs = append([]xray.InboundConfig(nil), base.InboundConfigs...)
	}
	return clone
}

func mergeOutboundConfigs(cfg *xray.Config, appended []map[string]interface{}) error {
	baseOutbounds := make([]map[string]interface{}, 0)
	if len(cfg.OutboundConfigs) > 0 && string(cfg.OutboundConfigs) != "null" {
		if err := json.Unmarshal(cfg.OutboundConfigs, &baseOutbounds); err != nil {
			return err
		}
	}

	for _, outbound := range appended {
		baseOutbounds = append(baseOutbounds, outbound)
	}

	data, err := json.Marshal(baseOutbounds)
	if err != nil {
		return err
	}
	cfg.OutboundConfigs = data
	return nil
}

func mergeRoutingConfig(cfg *xray.Config, extension map[string]interface{}) error {
	baseRouting := make(map[string]interface{})
	if len(cfg.RouterConfig) > 0 && string(cfg.RouterConfig) != "null" {
		if err := json.Unmarshal(cfg.RouterConfig, &baseRouting); err != nil {
			return err
		}
	}

	baseRules, err := normalizeInterfaceSlice(baseRouting["rules"])
	if err != nil {
		return err
	}
	extRules, err := normalizeInterfaceSlice(extension["rules"])
	if err != nil {
		return err
	}
	baseRouting["rules"] = mergeRoutingRulesWithDokodemoPriority(baseRules, extRules)

	baseBalancers, err := normalizeInterfaceSlice(baseRouting["balancers"])
	if err != nil {
		return err
	}
	extBalancers, err := normalizeInterfaceSlice(extension["balancers"])
	if err != nil {
		return err
	}
	if len(baseBalancers) > 0 || len(extBalancers) > 0 {
		baseRouting["balancers"] = append(baseBalancers, extBalancers...)
	}

	data, err := json.Marshal(baseRouting)
	if err != nil {
		return err
	}
	cfg.RouterConfig = data
	return nil
}

func normalizeInterfaceSlice(value interface{}) ([]interface{}, error) {
	if value == nil {
		return []interface{}{}, nil
	}
	items, ok := value.([]interface{})
	if ok {
		return items, nil
	}

	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	items = make([]interface{}, 0)
	if err := json.Unmarshal(data, &items); err != nil {
		return nil, err
	}
	return items, nil
}

func countRoutingRules(routing map[string]interface{}) (int, error) {
	items, err := normalizeInterfaceSlice(routing["rules"])
	if err != nil {
		return 0, err
	}
	return len(items), nil
}

func countEnabledBindings() (int, error) {
	var count int64
	err := database.GetDB().
		Model(&n5model.TrafficPolicyBinding{}).
		Where("enabled = ?", true).
		Count(&count).Error
	return int(count), err
}

func serializeXrayConfig(cfg *xray.Config) (string, string, error) {
	data, err := json.Marshal(cfg)
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), string(data), nil
}

func hashXrayConfig(cfg *xray.Config) (string, error) {
	hash, _, err := serializeXrayConfig(cfg)
	return hash, err
}

func hashJSONValue(value interface{}) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

const dokodemoFreedomOutboundTag = "dokodemo-freedom"

func mergeRoutingRulesWithDokodemoPriority(baseRules []interface{}, extRules []interface{}) []interface{} {
	dokodemoRuleIndex := -1
	dokodemoTags := make([]string, 0)
	dokodemoTagSet := make(map[string]struct{})

	for idx, item := range baseRules {
		ruleMap, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		if tag, _ := ruleMap["outboundTag"].(string); tag == dokodemoFreedomOutboundTag {
			dokodemoRuleIndex = idx
			for _, inboundTag := range extractRuleStringSlice(ruleMap["inboundTag"]) {
				if inboundTag == "" {
					continue
				}
				if _, dup := dokodemoTagSet[inboundTag]; !dup {
					dokodemoTagSet[inboundTag] = struct{}{}
					dokodemoTags = append(dokodemoTags, inboundTag)
				}
			}
			break
		}
	}

	if dokodemoRuleIndex < 0 || len(dokodemoTagSet) == 0 {
		merged := make([]interface{}, 0, len(baseRules)+len(extRules))
		merged = append(merged, baseRules...)
		merged = append(merged, extRules...)
		return merged
	}

	dokodemoExtRules := make([]interface{}, 0)
	otherExtRules := make([]interface{}, 0)
	coveredByDefault := make(map[string]struct{})

	for _, item := range extRules {
		ruleMap, ok := item.(map[string]interface{})
		if !ok {
			otherExtRules = append(otherExtRules, item)
			continue
		}
		inboundTags := extractRuleStringSlice(ruleMap["inboundTag"])
		if len(inboundTags) == 0 {
			otherExtRules = append(otherExtRules, item)
			continue
		}

		matchedDokodemo := make([]string, 0, len(inboundTags))
		matchedOther := make([]string, 0, len(inboundTags))
		for _, tag := range inboundTags {
			if _, isDoko := dokodemoTagSet[tag]; isDoko {
				matchedDokodemo = append(matchedDokodemo, tag)
			} else {
				matchedOther = append(matchedOther, tag)
			}
		}

		if len(matchedDokodemo) == 0 {
			otherExtRules = append(otherExtRules, item)
			continue
		}

		isCatchAll := isCatchAllInboundRule(ruleMap)
		for _, tag := range matchedDokodemo {
			if isCatchAll {
				coveredByDefault[tag] = struct{}{}
			}
		}

		if len(matchedOther) == 0 {
			dokodemoExtRules = append(dokodemoExtRules, item)
		} else {
			dokoClone := cloneRuleMapWithInboundTags(ruleMap, matchedDokodemo)
			otherClone := cloneRuleMapWithInboundTags(ruleMap, matchedOther)
			dokodemoExtRules = append(dokodemoExtRules, dokoClone)
			otherExtRules = append(otherExtRules, otherClone)
		}
	}

	remainingDokodemoTags := make([]string, 0, len(dokodemoTags))
	for _, tag := range dokodemoTags {
		if _, covered := coveredByDefault[tag]; !covered {
			remainingDokodemoTags = append(remainingDokodemoTags, tag)
		}
	}

	merged := make([]interface{}, 0, len(baseRules)+len(extRules))
	merged = append(merged, baseRules[:dokodemoRuleIndex]...)
	merged = append(merged, dokodemoExtRules...)
	if len(remainingDokodemoTags) > 0 {
		dokoBaseRule := baseRules[dokodemoRuleIndex].(map[string]interface{})
		merged = append(merged, cloneRuleMapWithInboundTags(dokoBaseRule, remainingDokodemoTags))
	}
	merged = append(merged, baseRules[dokodemoRuleIndex+1:]...)
	merged = append(merged, otherExtRules...)
	return merged
}

func extractRuleStringSlice(value interface{}) []string {
	switch typed := value.(type) {
	case []string:
		return typed
	case []interface{}:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func isCatchAllInboundRule(ruleMap map[string]interface{}) bool {
	_, hasOutbound := ruleMap["outboundTag"]
	_, hasBalancer := ruleMap["balancerTag"]
	if !hasOutbound && !hasBalancer {
		return false
	}
	for key, val := range ruleMap {
		switch key {
		case "type", "inboundTag", "outboundTag", "balancerTag", "ruleTag":
			continue
		default:
			if val != nil {
				return false
			}
		}
	}
	return true
}

func cloneRuleMapWithInboundTags(src map[string]interface{}, tags []string) map[string]interface{} {
	cloned := make(map[string]interface{}, len(src))
	for k, v := range src {
		cloned[k] = v
	}
	ifaceTags := make([]interface{}, 0, len(tags))
	for _, tag := range tags {
		ifaceTags = append(ifaceTags, tag)
	}
	cloned["inboundTag"] = ifaceTags
	return cloned
}

func filterRoutingByActiveInbounds(cfg *xray.Config, extension map[string]interface{}) map[string]interface{} {
	if cfg == nil || len(cfg.InboundConfigs) == 0 || extension == nil {
		return extension
	}
	activeTags := make(map[string]struct{}, len(cfg.InboundConfigs))
	for _, ib := range cfg.InboundConfigs {
		if tag := strings.TrimSpace(ib.Tag); tag != "" {
			activeTags[tag] = struct{}{}
		}
	}
	if len(activeTags) == 0 {
		return extension
	}
	rules, err := normalizeInterfaceSlice(extension["rules"])
	if err != nil || len(rules) == 0 {
		return extension
	}
	filtered := make([]interface{}, 0, len(rules))
	for _, item := range rules {
		ruleMap, ok := item.(map[string]interface{})
		if !ok {
			filtered = append(filtered, item)
			continue
		}
		rawTags, hasTags := ruleMap["inboundTag"]
		if !hasTags {
			filtered = append(filtered, item)
			continue
		}
		tagSlice, err := normalizeInterfaceSlice(rawTags)
		if err != nil || len(tagSlice) == 0 {
			continue
		}
		kept := make([]string, 0, len(tagSlice))
		for _, t := range tagSlice {
			if ts, ok := t.(string); ok {
				if _, exists := activeTags[ts]; exists {
					kept = append(kept, ts)
				}
			}
		}
		if len(kept) == 0 {
			continue
		}
		ruleMap["inboundTag"] = kept
		filtered = append(filtered, ruleMap)
	}
	extension["rules"] = filtered
	return extension
}

func routingUsesOutboundTag(extension map[string]interface{}, tag string) bool {
	if extension == nil || tag == "" {
		return false
	}
	if rules, err := normalizeInterfaceSlice(extension["rules"]); err == nil {
		for _, item := range rules {
			if rm, ok := item.(map[string]interface{}); ok {
				if ot, _ := rm["outboundTag"].(string); ot == tag {
					return true
				}
			}
		}
	}
	if balancers, err := normalizeInterfaceSlice(extension["balancers"]); err == nil {
		for _, item := range balancers {
			if bm, ok := item.(map[string]interface{}); ok {
				if ft, _ := bm["fallbackTag"].(string); ft == tag {
					return true
				}
			}
		}
	}
	return false
}

func ensureBlackholeOutbound(outbounds []map[string]interface{}, tag string) []map[string]interface{} {
	for _, ob := range outbounds {
		if t, _ := ob["tag"].(string); t == tag {
			return outbounds
		}
	}
	return append(outbounds, map[string]interface{}{
		"tag":      tag,
		"protocol": "blackhole",
		"settings": map[string]interface{}{},
	})
}

// resolveSafeBlackholeOutboundTag guarantees that auto-injected invalid-target
// blackhole rules NEVER collide with any existing base or N5 outbound tag, and
// NEVER mistake a user freedom/proxy outbound with the same tag for a blackhole.
func resolveSafeBlackholeOutboundTag(base *xray.Config, n5Outbounds []map[string]interface{}, preferred string) (string, bool) {
	tagProto := make(map[string]string)
	if base != nil && len(base.OutboundConfigs) > 0 {
		var baseList []map[string]interface{}
		if err := json.Unmarshal(base.OutboundConfigs, &baseList); err == nil {
			for _, ob := range baseList {
				if t, _ := ob["tag"].(string); t != "" {
					p, _ := ob["protocol"].(string)
					tagProto[t] = strings.ToLower(strings.TrimSpace(p))
				}
			}
		}
	}
	for _, ob := range n5Outbounds {
		if t, _ := ob["tag"].(string); t != "" {
			p, _ := ob["protocol"].(string)
			tagProto[t] = strings.ToLower(strings.TrimSpace(p))
		}
	}

	proto, exists := tagProto[preferred]
	if !exists {
		return preferred, true
	}
	if proto == "blackhole" {
		return preferred, false
	}
	// Collision with a non-blackhole outbound (e.g., user template freedom outbound):
	// NEVER reuse it as a blackhole and NEVER rename/overwrite the user outbound!
	for i := 1; i <= 1000; i++ {
		cand := fmt.Sprintf("%s-%d", preferred, i)
		cp, cExists := tagProto[cand]
		if !cExists {
			return cand, true
		}
		if cp == "blackhole" {
			return cand, false
		}
	}
	return preferred + "-safe", true
}

func rewriteRoutingOutboundTag(extension map[string]interface{}, oldTag string, newTag string) {
	if extension == nil || oldTag == "" || newTag == "" || oldTag == newTag {
		return
	}
	if rules, err := normalizeInterfaceSlice(extension["rules"]); err == nil {
		for _, item := range rules {
			if rm, ok := item.(map[string]interface{}); ok {
				if ot, _ := rm["outboundTag"].(string); ot == oldTag {
					rm["outboundTag"] = newTag
				}
			}
		}
		extension["rules"] = rules
	}
	if balancers, err := normalizeInterfaceSlice(extension["balancers"]); err == nil {
		for _, item := range balancers {
			if bm, ok := item.(map[string]interface{}); ok {
				if ft, _ := bm["fallbackTag"].(string); ft == oldTag {
					bm["fallbackTag"] = newTag
				}
			}
		}
		extension["balancers"] = balancers
	}
}
