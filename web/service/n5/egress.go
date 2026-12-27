package n5

import (
	"encoding/json"
	"fmt"
	"gorm.io/gorm"
	"os"
	"strings"
	"time"
	"github.com/torr9522/n6-ui/database"
	legacyModel "github.com/torr9522/n6-ui/database/model"
	n5model "github.com/torr9522/n6-ui/database/model/n5"
	"github.com/torr9522/n6-ui/util/common"
	"github.com/torr9522/n6-ui/util/json_util"
	"github.com/torr9522/n6-ui/xray"
)

type EgressService struct {
	db *gorm.DB
}

func (s *EgressService) WithDB(tx *gorm.DB) *EgressService {
	return &EgressService{db: tx}
}

func (s *EgressService) getDB() *gorm.DB {
	if s != nil && s.db != nil {
		return s.db
	}
	return database.GetDB()
}

func (s *EgressService) runWriteTx(fn func(tx *gorm.DB) error) error {
	if s != nil && s.db != nil {
		return fn(s.db)
	}
	return database.WithWriteLock(func() error {
		return database.GetDB().Transaction(fn)
	})
}

func (s *EgressService) GenerateStableTag(id int) string {
	return formatN5Tag("n5-egress", id)
}

func (s *EgressService) ValidateConfig(protocol string, outboundJSON string, tag string) (string, string, error) {
	obj, err := parseJSONObject(outboundJSON)
	if err != nil {
		return "", "", common.NewErrorf("invalid outbound json: %v", err)
	}

	jsonProtocol := ""
	if value, ok := obj["protocol"].(string); ok {
		jsonProtocol = normalizeProtocol(value)
	}
	protocol = normalizeProtocol(protocol)
	if protocol == "" {
		protocol = jsonProtocol
	}
	if protocol == "" {
		return "", "", common.NewError("protocol is required")
	}
	if jsonProtocol != "" && jsonProtocol != protocol {
		return "", "", common.NewError("protocol does not match outbound json")
	}
	if strings.TrimSpace(tag) == "" {
		return "", "", common.NewError("tag is required")
	}
	if err := validateOutboundShape(protocol, obj); err != nil {
		return "", "", err
	}

	obj["protocol"] = protocol
	obj["tag"] = strings.TrimSpace(tag)

	data, err := json.Marshal(obj)
	if err != nil {
		return "", "", err
	}

	testConfig := &xray.Config{
		InboundConfigs:  []xray.InboundConfig{},
		OutboundConfigs: json_util.RawMessage("[" + string(data) + "]"),
	}
	if _, err := os.Stat(xray.GetBinaryPath()); err == nil {
		if err := xray.TestConfig(testConfig); err != nil {
			return "", "", err
		}
	}

	return protocol, string(data), nil
}

func (s *EgressService) Create(egress *n5model.Egress) (*n5model.Egress, error) {
	if egress == nil {
		return nil, common.NewError("egress is nil")
	}

	now := time.Now().UnixNano()
	record := &n5model.Egress{
		Name:         normalizeName(egress.Name),
		Remark:       strings.TrimSpace(egress.Remark),
		Protocol:     normalizeProtocol(egress.Protocol),
		Enabled:      egress.Enabled,
		OutboundJSON: egress.OutboundJSON,
		Tag:          fmt.Sprintf("n5-egress-pending-%d", now),
	}
	if record.Name == "" {
		return nil, common.NewError("egress name is required")
	}
	if strings.TrimSpace(record.OutboundJSON) == "" {
		return nil, common.NewError("outbound json is required")
	}

	err := s.runWriteTx(func(tx *gorm.DB) error {
		wantEnabled := record.Enabled
		if err := tx.Create(record).Error; err != nil {
			return err
		}
		if !wantEnabled {
			if err := tx.Model(record).Update("enabled", false).Error; err != nil {
				return err
			}
			record.Enabled = false
		}

		tag := s.GenerateStableTag(record.Id)
		protocol, normalizedJSON, err := s.ValidateConfig(record.Protocol, record.OutboundJSON, tag)
		if err != nil {
			return err
		}

		record.Tag = tag
		record.Protocol = protocol
		record.OutboundJSON = normalizedJSON
		return tx.Save(record).Error
	})
	if err != nil {
		return nil, err
	}

	return record, nil
}

func (s *EgressService) Update(egress *n5model.Egress) (*n5model.Egress, error) {
	if egress == nil || egress.Id <= 0 {
		return nil, common.NewError("invalid egress")
	}

	name := normalizeName(egress.Name)
	if name == "" {
		return nil, common.NewError("egress name is required")
	}
	outboundJSON := egress.OutboundJSON
	if strings.TrimSpace(outboundJSON) == "" {
		return nil, common.NewError("outbound json is required")
	}

	var updated *n5model.Egress
	err := s.runWriteTx(func(tx *gorm.DB) error {
		record := &n5model.Egress{}
		if err := tx.Model(&n5model.Egress{}).Where("id = ?", egress.Id).First(record).Error; err != nil {
			return err
		}

		if record.Enabled && !egress.Enabled {
			if err := s.ensureNotReferenced(tx, record.Id, "停用"); err != nil {
				return err
			}
		}

		protocol, normalizedJSON, err := s.ValidateConfig(egress.Protocol, outboundJSON, record.Tag)
		if err != nil {
			return err
		}

		record.Name = name
		record.Remark = strings.TrimSpace(egress.Remark)
		record.Protocol = protocol
		record.Enabled = egress.Enabled
		record.OutboundJSON = normalizedJSON
		if err := tx.Save(record).Error; err != nil {
			return err
		}
		updated = record
		return nil
	})
	if err != nil {
		return nil, err
	}

	return updated, nil
}

func (s *EgressService) Delete(id int) error {
	if id <= 0 {
		return common.NewError("invalid egress id")
	}
	return s.runWriteTx(func(tx *gorm.DB) error {
		if err := s.ensureNotReferenced(tx, id, "删除"); err != nil {
			return err
		}
		return tx.Delete(&n5model.Egress{}, id).Error
	})
}

func formatReferenceDetails(refs []string, limit int) string {
	if len(refs) == 0 {
		return ""
	}
	if limit <= 0 || len(refs) <= limit {
		return strings.Join(refs, "、")
	}
	return fmt.Sprintf("%s 等共 %d 处", strings.Join(refs[:limit], "、"), len(refs))
}

func describePolicyOwner(tx *gorm.DB, policy *n5model.TrafficPolicy) string {
	if policy == nil {
		return "未知策略"
	}
	bindings := make([]*n5model.TrafficPolicyBinding, 0)
	_ = tx.Model(&n5model.TrafficPolicyBinding{}).Where("policy_id = ?", policy.Id).Order("id asc").Find(&bindings).Error
	if len(bindings) > 0 {
		names := make([]string, 0, len(bindings))
		for _, b := range bindings {
			ib := &legacyModel.Inbound{}
			if err := tx.Model(&legacyModel.Inbound{}).Where("id = ?", b.InboundId).First(ib).Error; err == nil {
				label := strings.TrimSpace(ib.Remark)
				if label == "" {
					label = fmt.Sprintf("入站 #%d (%d)", ib.Id, ib.Port)
				}
				if !ib.Enable {
					label += "(已停用)"
				}
				names = append(names, label)
			}
		}
		if len(names) > 0 {
			return strings.Join(names, "/")
		}
	}
	if strings.TrimSpace(policy.Name) != "" {
		return strings.TrimSpace(policy.Name)
	}
	return fmt.Sprintf("策略 #%d", policy.Id)
}

func (s *EgressService) ensureNotReferenced(db *gorm.DB, id int, action string) error {
	if strings.TrimSpace(action) == "" {
		action = "删除"
	}

	defaultPolicies := make([]*n5model.TrafficPolicy, 0)
	if err := db.Model(&n5model.TrafficPolicy{}).
		Where("default_target_type = ? and default_target_id = ?", targetTypeEgress, id).
		Order("id asc").
		Find(&defaultPolicies).Error; err != nil {
		return err
	}
	if len(defaultPolicies) > 0 {
		refs := make([]string, 0, len(defaultPolicies))
		for _, pol := range defaultPolicies {
			refs = append(refs, fmt.Sprintf("%s — 默认出口", describePolicyOwner(db, pol)))
		}
		return common.NewErrorf("该出口正在被出口规则默认出口使用，请先删除或修改相关规则（%s），无法%s", formatReferenceDetails(refs, 5), action)
	}

	rules := make([]*n5model.TrafficPolicyRule, 0)
	if err := db.Model(&n5model.TrafficPolicyRule{}).
		Where("target_type = ? and target_id = ?", targetTypeEgress, id).
		Order("policy_id asc, id asc").
		Find(&rules).Error; err != nil {
		return err
	}
	if len(rules) > 0 {
		seenPolicy := make(map[int]bool)
		refs := make([]string, 0)
		for _, rule := range rules {
			if seenPolicy[rule.PolicyId] {
				continue
			}
			seenPolicy[rule.PolicyId] = true
			pol := &n5model.TrafficPolicy{}
			if err := db.Model(&n5model.TrafficPolicy{}).Where("id = ?", rule.PolicyId).First(pol).Error; err == nil {
				refs = append(refs, fmt.Sprintf("%s — 分流规则", describePolicyOwner(db, pol)))
			} else {
				refs = append(refs, fmt.Sprintf("策略 #%d — 分流规则", rule.PolicyId))
			}
		}
		return common.NewErrorf("该出口正在被出口规则使用，请先删除或修改相关规则（%s），无法%s", formatReferenceDetails(refs, 5), action)
	}

	members := make([]*n5model.EgressPoolMember, 0)
	if err := db.Model(&n5model.EgressPoolMember{}).
		Where("egress_id = ?", id).
		Order("pool_id asc, id asc").
		Find(&members).Error; err != nil {
		return err
	}
	if len(members) > 0 {
		refs := make([]string, 0, len(members))
		for _, m := range members {
			pool := &n5model.EgressPool{}
			if err := db.Model(&n5model.EgressPool{}).Where("id = ?", m.PoolId).First(pool).Error; err == nil && strings.TrimSpace(pool.Name) != "" {
				refs = append(refs, pool.Name)
			} else {
				refs = append(refs, fmt.Sprintf("出口池 #%d", m.PoolId))
			}
		}
		return common.NewErrorf("该出口仍属于出口池，请先从出口池移除（%s），无法%s", formatReferenceDetails(refs, 5), action)
	}

	fallbackPools := make([]*n5model.EgressPool, 0)
	if err := db.Model(&n5model.EgressPool{}).
		Where("fallback_type = ? and fallback_target_id = ?", targetTypeEgress, id).
		Order("id asc").
		Find(&fallbackPools).Error; err != nil {
		return err
	}
	if len(fallbackPools) > 0 {
		refs := make([]string, 0, len(fallbackPools))
		for _, pool := range fallbackPools {
			name := strings.TrimSpace(pool.Name)
			if name == "" {
				name = fmt.Sprintf("出口池 #%d", pool.Id)
			}
			refs = append(refs, name)
		}
		return common.NewErrorf("该出口正在被出口池 fallback 使用，请先修改出口池 fallback（%s），无法%s", formatReferenceDetails(refs, 5), action)
	}

	return nil
}

func (s *EgressService) Get(id int) (*n5model.Egress, error) {
	if id <= 0 {
		return nil, common.NewError("invalid egress id")
	}
	record := &n5model.Egress{}
	if err := s.getDB().Model(&n5model.Egress{}).Where("id = ?", id).First(record).Error; err != nil {
		return nil, err
	}
	return record, nil
}

func (s *EgressService) List() ([]*n5model.Egress, error) {
	records := make([]*n5model.Egress, 0)
	err := s.getDB().Model(&n5model.Egress{}).Order("id asc").Find(&records).Error
	return records, err
}
