package service

import (
	"encoding/json"
	"fmt"
	"github.com/torr9522/n6-ui/database"
	"github.com/torr9522/n6-ui/database/model"
	n5model "github.com/torr9522/n6-ui/database/model/n5"
	"github.com/torr9522/n6-ui/util/common"
	ssservice "github.com/torr9522/n6-ui/web/service/shadowsocks"
	"github.com/torr9522/n6-ui/xray"
	"gorm.io/gorm"
	"net"
	"strings"
	"time"
)

type InboundService struct {
}

type trojanInboundSettings struct {
	Clients   []map[string]interface{} `json:"clients"`
	Fallbacks []map[string]interface{} `json:"fallbacks"`
}

type vlessInboundSettings struct {
	Vlesses    []map[string]interface{} `json:"clients"`
	Decryption string                   `json:"decryption"`
	Fallbacks  []map[string]interface{} `json:"fallbacks"`
}

type socksInboundSettings struct {
	Auth     string                   `json:"auth"`
	Accounts []map[string]interface{} `json:"accounts"`
	Udp      interface{}              `json:"udp"`
	IP       string                   `json:"ip,omitempty"`
}

type shadowsocksInboundSettings struct {
	Method   string          `json:"method"`
	Password string          `json:"password"`
	Network  string          `json:"network"`
	Clients  json.RawMessage `json:"clients,omitempty"`
}

func (s *InboundService) clearDeprecatedFirewallLimits(inbound *model.Inbound) {
	inbound.IPLimit = 0
	inbound.IPTimeout = 0
	inbound.PortRate = ""
	inbound.IPRate = ""
}

func (s *InboundService) normalizeProtocolSettings(inbound *model.Inbound) {
	settings := strings.TrimSpace(inbound.Settings)
	if settings == "" {
		return
	}

	switch inbound.Protocol {
	case model.Shadowsocks:
		var shadowsocks map[string]interface{}
		if err := json.Unmarshal([]byte(settings), &shadowsocks); err != nil {
			return
		}
		if method, ok := shadowsocks["method"].(string); ok {
			shadowsocks["method"] = ssservice.NormalizeMethod(method)
		}
		if network, ok := shadowsocks["network"].(string); ok {
			shadowsocks["network"] = normalizeShadowsocksNetwork(network)
		}
		data, err := json.Marshal(shadowsocks)
		if err != nil {
			return
		}
		inbound.Settings = string(data)
	case model.Trojan:
		var trojan trojanInboundSettings
		if err := json.Unmarshal([]byte(settings), &trojan); err != nil {
			return
		}
		for _, client := range trojan.Clients {
			delete(client, "flow")
		}
		data, err := json.Marshal(trojan)
		if err != nil {
			return
		}
		inbound.Settings = string(data)
	case model.VLESS:
		var vless vlessInboundSettings
		if err := json.Unmarshal([]byte(settings), &vless); err != nil {
			return
		}
		for _, client := range vless.Vlesses {
			if flow, ok := client["flow"].(string); ok {
				if flow == "xtls-rprx-direct" || flow == "xtls-rprx-origin" {
					client["flow"] = ""
				}
			}
		}
		data, err := json.Marshal(vless)
		if err != nil {
			return
		}
		inbound.Settings = string(data)
	case model.Socks, model.Mixed:
		var raw map[string]interface{}
		if err := json.Unmarshal([]byte(settings), &raw); err != nil {
			return
		}
		var socks socksInboundSettings
		if err := json.Unmarshal([]byte(settings), &socks); err != nil {
			return
		}
		socks.Auth = normalizeSocksAuth(socks.Auth, len(socks.Accounts) > 0)
		udp := normalizeSocksUDPValue(socks.Udp)
		ip := strings.TrimSpace(socks.IP)
		raw["auth"] = socks.Auth
		raw["udp"] = udp
		if !udp || ip == "" {
			delete(raw, "ip")
		} else {
			raw["ip"] = ip
		}
		if socks.Auth != "password" {
			delete(raw, "accounts")
		}
		data, err := json.Marshal(raw)
		if err != nil {
			return
		}
		inbound.Settings = string(data)
	default:
		return
	}
}

func (s *InboundService) validateProtocolSettings(inbound *model.Inbound) error {
	if inbound.Protocol == model.Socks || inbound.Protocol == model.Mixed {
		settings := strings.TrimSpace(inbound.Settings)
		if settings == "" {
			return nil
		}
		var socks socksInboundSettings
		if err := json.Unmarshal([]byte(settings), &socks); err != nil {
			return nil
		}
		udp := normalizeSocksUDPValue(socks.Udp)
		relayIP := strings.TrimSpace(socks.IP)
		if udp && relayIP != "" {
			parsedIP := net.ParseIP(relayIP)
			if parsedIP == nil || parsedIP.To4() == nil {
				return common.NewError("UDP Relay IP 必须是合法 IPv4 地址")
			}
		}
		return nil
	}
	if inbound.Protocol != model.Shadowsocks {
		return nil
	}
	settings := &shadowsocksInboundSettings{}
	if err := json.Unmarshal([]byte(inbound.Settings), settings); err != nil {
		return common.NewError("Shadowsocks 配置格式无效")
	}
	if hasShadowsocksClients(settings.Clients) {
		return common.NewError("本版本仅支持 Shadowsocks 2022 单用户模式")
	}
	if err := ssservice.ValidateCredential(settings.Method, settings.Password); err != nil {
		return err
	}
	network := normalizeShadowsocksNetwork(settings.Network)
	if network == "" && ssservice.IsLegacyShadowsocks(settings.Method) {
		return nil
	}
	switch network {
	case "tcp", "udp", "tcp,udp":
		return nil
	default:
		return common.NewError("Shadowsocks 网络必须是 tcp、udp 或 tcp,udp")
	}
}

func hasShadowsocksClients(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null"
}

func normalizeShadowsocksNetwork(network string) string {
	network = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(network), " ", ""))
	if network == "udp,tcp" {
		return "tcp,udp"
	}
	return network
}

func normalizeSocksAuth(auth string, hasAccounts bool) string {
	auth = strings.TrimSpace(strings.ToLower(auth))
	switch auth {
	case "password":
		return "password"
	case "noauth":
		return "noauth"
	default:
		if hasAccounts {
			return "password"
		}
		return "noauth"
	}
}

func normalizeSocksUDPValue(value interface{}) bool {
	switch v := value.(type) {
	case bool:
		return v
	case string:
		switch strings.TrimSpace(strings.ToLower(v)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off", "":
			return false
		}
	case float64:
		return v != 0
	case int:
		return v != 0
	case int64:
		return v != 0
	case nil:
		return true
	}
	return true
}

func (s *InboundService) CleanupLegacyTrojanSettings() error {
	db := database.GetDB()
	inbounds := make([]*model.Inbound, 0)
	err := db.Model(model.Inbound{}).Where("protocol = ?", model.Trojan).Find(&inbounds).Error
	if err != nil {
		return err
	}

	for _, inbound := range inbounds {
		oldSettings := inbound.Settings
		s.normalizeProtocolSettings(inbound)
		if inbound.Settings == oldSettings {
			continue
		}
		if err := db.Model(&model.Inbound{}).Where("id = ?", inbound.Id).Update("settings", inbound.Settings).Error; err != nil {
			return err
		}
	}
	return nil
}

func (s *InboundService) CleanupLegacyVlessSettings() error {
	db := database.GetDB()
	inbounds := make([]*model.Inbound, 0)
	err := db.Model(model.Inbound{}).Where("protocol = ?", model.VLESS).Find(&inbounds).Error
	if err != nil {
		return err
	}

	for _, inbound := range inbounds {
		oldSettings := inbound.Settings
		s.normalizeProtocolSettings(inbound)
		if inbound.Settings == oldSettings {
			continue
		}
		if err := db.Model(&model.Inbound{}).Where("id = ?", inbound.Id).Update("settings", inbound.Settings).Error; err != nil {
			return err
		}
	}
	return nil
}

func (s *InboundService) CleanupLegacySocksSettings() error {
	db := database.GetDB()
	inbounds := make([]*model.Inbound, 0)
	err := db.Model(model.Inbound{}).Where("protocol in ?", []model.Protocol{model.Socks, model.Mixed}).Find(&inbounds).Error
	if err != nil {
		return err
	}

	for _, inbound := range inbounds {
		oldSettings := inbound.Settings
		s.normalizeProtocolSettings(inbound)
		if inbound.Settings == oldSettings {
			continue
		}
		if err := db.Model(&model.Inbound{}).Where("id = ?", inbound.Id).Update("settings", inbound.Settings).Error; err != nil {
			return err
		}
	}
	return nil
}

func (s *InboundService) GetInbounds(userId int) ([]*model.Inbound, error) {
	db := database.GetDB()
	var inbounds []*model.Inbound
	err := db.Model(model.Inbound{}).Where("user_id = ?", userId).Find(&inbounds).Error
	if err != nil && err != gorm.ErrRecordNotFound {
		return nil, err
	}
	return inbounds, nil
}

func (s *InboundService) GetAllInbounds() ([]*model.Inbound, error) {
	db := database.GetDB()
	var inbounds []*model.Inbound
	err := db.Model(model.Inbound{}).Find(&inbounds).Error
	if err != nil && err != gorm.ErrRecordNotFound {
		return nil, err
	}
	return inbounds, nil
}

func (s *InboundService) checkPortExist(port int, ignoreId int) (bool, error) {
	db := database.GetDB()
	db = db.Model(model.Inbound{}).Where("port = ?", port)
	if ignoreId > 0 {
		db = db.Where("id != ?", ignoreId)
	}
	var count int64
	err := db.Count(&count).Error
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

func (s *InboundService) AddInbound(inbound *model.Inbound) error {
	if err := s.validateProtocolSettings(inbound); err != nil {
		return err
	}
	if err := s.ValidateStreamSettings(inbound); err != nil {
		return err
	}
	s.clearDeprecatedFirewallLimits(inbound)
	s.normalizeProtocolSettings(inbound)
	if err := s.NormalizeStreamSettings(inbound); err != nil {
		return err
	}
	return database.WithWriteLock(func() error {
		exist, err := s.checkPortExist(inbound.Port, 0)
		if err != nil {
			return err
		}
		if exist {
			return common.NewError("端口已存在:", inbound.Port)
		}
		db := database.GetDB()
		return db.Save(inbound).Error
	})
}

func (s *InboundService) AddInbounds(inbounds []*model.Inbound) error {
	for _, inbound := range inbounds {
		if err := s.validateProtocolSettings(inbound); err != nil {
			return err
		}
		if err := s.ValidateStreamSettings(inbound); err != nil {
			return err
		}
		s.clearDeprecatedFirewallLimits(inbound)
		s.normalizeProtocolSettings(inbound)
		if err := s.NormalizeStreamSettings(inbound); err != nil {
			return err
		}
		exist, err := s.checkPortExist(inbound.Port, 0)
		if err != nil {
			return err
		}
		if exist {
			return common.NewError("端口已存在:", inbound.Port)
		}
	}

	return database.WithWriteLock(func() error {
		return database.GetDB().Transaction(func(tx *gorm.DB) error {
			for _, inbound := range inbounds {
				if err := tx.Save(inbound).Error; err != nil {
					return err
				}
			}
			return nil
		})
	})
}

func (s *InboundService) DelInbound(id int) error {
	return database.WithWriteLock(func() error {
		db := database.GetDB()
		return db.Transaction(func(tx *gorm.DB) error {
			if err := cleanupN5SimpleExecutionStateForInbound(tx, id); err != nil {
				return err
			}
			return tx.Delete(model.Inbound{}, id).Error
		})
	})
}

func cleanupN5SimpleExecutionStateForInbound(tx *gorm.DB, inboundId int) error {
	bindings := make([]*n5model.TrafficPolicyBinding, 0)
	if err := tx.Model(&n5model.TrafficPolicyBinding{}).
		Where("inbound_id = ?", inboundId).
		Find(&bindings).Error; err != nil {
		return err
	}
	if len(bindings) == 0 {
		return nil
	}

	for _, binding := range bindings {
		policy := &n5model.TrafficPolicy{}
		err := tx.Model(&n5model.TrafficPolicy{}).Where("id = ?", binding.PolicyId).First(policy).Error
		if database.IsNotFound(err) {
			if err := tx.Delete(&n5model.TrafficPolicyBinding{}, binding.Id).Error; err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}

		if !isN5SimpleManagedPolicyRemark(policy.Remark) {
			if err := tx.Delete(&n5model.TrafficPolicyBinding{}, binding.Id).Error; err != nil {
				return err
			}
			continue
		}

		var otherBindingCount int64
		if err := tx.Model(&n5model.TrafficPolicyBinding{}).
			Where("policy_id = ? and inbound_id <> ?", policy.Id, inboundId).
			Count(&otherBindingCount).Error; err != nil {
			return err
		}
		if err := tx.Delete(&n5model.TrafficPolicyBinding{}, binding.Id).Error; err != nil {
			return err
		}
		if otherBindingCount > 0 {
			continue
		}
		if err := tx.Where("policy_id = ?", policy.Id).Delete(&n5model.TrafficPolicyRule{}).Error; err != nil {
			return err
		}
		if err := tx.Delete(&n5model.TrafficPolicy{}, policy.Id).Error; err != nil {
			return err
		}
	}

	return nil
}

func isN5SimpleManagedPolicyRemark(remark string) bool {
	remark = strings.TrimSpace(remark)
	return strings.HasPrefix(remark, "n5-simple-exec|") || strings.HasPrefix(remark, "n5-simple|")
}

func (s *InboundService) GetInbound(id int) (*model.Inbound, error) {
	db := database.GetDB()
	inbound := &model.Inbound{}
	err := db.Model(model.Inbound{}).First(inbound, id).Error
	if err != nil {
		return nil, err
	}
	return inbound, nil
}

func (s *InboundService) UpdateInbound(inbound *model.Inbound) error {
	oldInbound, err := s.GetInbound(inbound.Id)
	if err != nil {
		return err
	}
	if err := s.validateProtocolSettings(inbound); err != nil {
		return err
	}
	if !s.isDisablingUnchangedLegacyStream(oldInbound, inbound) {
		if err := s.ValidateStreamSettings(inbound); err != nil {
			return err
		}
	}
	s.clearDeprecatedFirewallLimits(inbound)
	s.normalizeProtocolSettings(inbound)
	if err := s.NormalizeStreamSettings(inbound); err != nil {
		return err
	}
	exist, err := s.checkPortExist(inbound.Port, inbound.Id)
	if err != nil {
		return err
	}
	if exist {
		return common.NewError("端口已存在:", inbound.Port)
	}
	oldInbound.Up = inbound.Up
	oldInbound.Down = inbound.Down
	oldInbound.Total = inbound.Total
	oldInbound.Remark = inbound.Remark
	oldInbound.Enable = inbound.Enable
	oldInbound.ExpiryTime = inbound.ExpiryTime
	oldInbound.IPLimit = inbound.IPLimit
	oldInbound.IPTimeout = inbound.IPTimeout
	oldInbound.PortRate = inbound.PortRate
	oldInbound.IPRate = inbound.IPRate
	oldInbound.Listen = inbound.Listen
	oldInbound.Port = inbound.Port
	oldInbound.Protocol = inbound.Protocol
	oldInbound.Settings = inbound.Settings
	oldInbound.StreamSettings = inbound.StreamSettings
	oldInbound.Sniffing = inbound.Sniffing
	oldInbound.Tag = fmt.Sprintf("inbound-%v", inbound.Port)

	return database.WithWriteLock(func() error {
		return database.GetDB().Save(oldInbound).Error
	})
}

func (s *InboundService) AddTraffic(traffics []*xray.Traffic) error {
	if len(traffics) == 0 {
		return nil
	}
	return database.WithWriteLock(func() error {
		return database.GetDB().Transaction(func(tx *gorm.DB) error {
			for _, traffic := range traffics {
				if traffic.IsInbound {
					if err := tx.Model(model.Inbound{}).Where("tag = ?", traffic.Tag).
						UpdateColumn("up", gorm.Expr("up + ?", traffic.Up)).
						UpdateColumn("down", gorm.Expr("down + ?", traffic.Down)).
						Error; err != nil {
						return err
					}
				}
			}
			return nil
		})
	})
}

func (s *InboundService) DisableInvalidInbounds() (int64, error) {
	var count int64
	err := database.WithWriteLock(func() error {
		now := time.Now().Unix() * 1000
		result := database.GetDB().Model(model.Inbound{}).
			Where("((total > 0 and up + down >= total) or (expiry_time > 0 and expiry_time <= ?)) and enable = ?", now, true).
			Update("enable", false)
		count = result.RowsAffected
		return result.Error
	})
	return count, err
}
