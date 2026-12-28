package n5

import (
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"strings"
	"github.com/torr9522/n6-ui/database"
	legacyModel "github.com/torr9522/n6-ui/database/model"
	n5model "github.com/torr9522/n6-ui/database/model/n5"
	"github.com/torr9522/n6-ui/util/common"
	ssservice "github.com/torr9522/n6-ui/web/service/shadowsocks"

	"gorm.io/gorm"
)

const (
	n5TagIDWidth = 10

	targetTypeEgress = "egress"
	targetTypePool   = "pool"

	labelTypeRegion  = "region"
	labelTypeUsage   = "usage"
	labelTypeQuality = "quality"

	ruleTypeDomain = "domain"
	ruleTypeIP     = "ip"

	domainModeExact   = "exact"
	domainModeSuffix  = "suffix"
	domainModeKeyword = "keyword"
	domainModeRegexp  = "regexp"

	ipModeIP   = "ip"
	ipModeCIDR = "cidr"
)

func formatN5Tag(prefix string, id int) string {
	return fmt.Sprintf("%s-%0*d", prefix, n5TagIDWidth, id)
}

var allowedOutboundProtocols = map[string]bool{
	"blackhole":   true,
	"dns":         true,
	"freedom":     true,
	"http":        true,
	"shadowsocks": true,
	"socks":       true,
	"trojan":      true,
	"vless":       true,
	"vmess":       true,
	"wireguard":   true,
}

func normalizeName(name string) string {
	return strings.TrimSpace(name)
}

func normalizeProtocol(protocol string) string {
	return strings.TrimSpace(strings.ToLower(protocol))
}

func normalizeTargetType(targetType string) string {
	return strings.TrimSpace(strings.ToLower(targetType))
}

func normalizeRuleType(ruleType string) string {
	return strings.TrimSpace(strings.ToLower(ruleType))
}

func normalizeMatchMode(matchMode string) string {
	return strings.TrimSpace(strings.ToLower(matchMode))
}

func normalizeLabelType(labelType string) string {
	return strings.TrimSpace(strings.ToLower(labelType))
}

func allowedPoolStrategy(strategy string) bool {
	switch normalizeProtocol(strategy) {
	case "", "random", "roundrobin", "leastping", "leastload":
		return true
	default:
		return false
	}
}

func validateLabelType(labelType string) error {
	switch normalizeLabelType(labelType) {
	case labelTypeRegion, labelTypeUsage, labelTypeQuality:
		return nil
	default:
		return common.NewError("invalid label type")
	}
}

func validateTarget(targetType string, targetId int) error {
	return validateTargetTx(database.GetDB(), targetType, targetId)
}

func validateTargetTx(db *gorm.DB, targetType string, targetId int) error {
	targetType = normalizeTargetType(targetType)
	if targetType == "" {
		return common.NewError("target type is required")
	}
	if targetId <= 0 {
		return common.NewError("target id is required")
	}
	if db == nil {
		db = database.GetDB()
	}

	switch targetType {
	case targetTypeEgress:
		record := &n5model.Egress{}
		if err := db.Model(&n5model.Egress{}).Where("id = ?", targetId).First(record).Error; err != nil {
			if database.IsNotFound(err) {
				return common.NewError("egress not found")
			}
			return err
		}
		if !record.Enabled {
			return common.NewError("目标出口已停用，请先启用后再绑定")
		}
	case targetTypePool:
		record := &n5model.EgressPool{}
		if err := db.Model(&n5model.EgressPool{}).Where("id = ?", targetId).First(record).Error; err != nil {
			if database.IsNotFound(err) {
				return common.NewError("egress pool not found")
			}
			return err
		}
		if !record.Enabled {
			return common.NewError("目标出口池已停用，请先启用后再绑定")
		}
	default:
		return common.NewError("unknown target type")
	}

	return nil
}

func validateDomainRule(mode, value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return common.NewError("match value is required")
	}

	switch normalizeMatchMode(mode) {
	case domainModeExact, domainModeSuffix, domainModeKeyword:
		return nil
	case domainModeRegexp:
		if _, err := regexp.Compile(value); err != nil {
			return common.NewErrorf("invalid regexp: %v", err)
		}
		return nil
	default:
		return common.NewError("invalid domain match mode")
	}
}

func validateIPRule(mode, value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return common.NewError("match value is required")
	}

	switch normalizeMatchMode(mode) {
	case ipModeIP:
		if ip := net.ParseIP(value); ip == nil {
			return common.NewError("invalid ip address")
		}
		return nil
	case ipModeCIDR:
		if _, _, err := net.ParseCIDR(value); err != nil {
			return common.NewErrorf("invalid cidr: %v", err)
		}
		if !strings.Contains(value, "/") {
			return common.NewError("cidr match value must contain /")
		}
		return nil
	default:
		return common.NewError("invalid ip match mode")
	}
}

func toDomainMatcher(mode, value string) string {
	value = strings.TrimSpace(value)
	switch normalizeMatchMode(mode) {
	case domainModeExact:
		return "full:" + value
	case domainModeSuffix:
		return "domain:" + value
	case domainModeKeyword:
		return "keyword:" + value
	case domainModeRegexp:
		return "regexp:" + value
	default:
		return value
	}
}

func parseJSONObject(raw string) (map[string]interface{}, error) {
	obj := make(map[string]interface{})
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return nil, err
	}
	return obj, nil
}

func ValidateEgressOutbound(protocol string, outboundJSON string) error {
	obj, err := parseJSONObject(outboundJSON)
	if err != nil {
		return err
	}
	proto := normalizeProtocol(protocol)
	if proto == "" {
		if rawProto, ok := obj["protocol"].(string); ok {
			proto = normalizeProtocol(rawProto)
		}
	}
	return validateOutboundShape(proto, obj)
}

func validateOutboundPortValue(raw interface{}) error {
	switch v := raw.(type) {
	case float64:
		if v != float64(int(v)) || v < 1 || v > 65535 {
			return common.NewError("outbound port must be between 1 and 65535")
		}
		return nil
	case int:
		if v < 1 || v > 65535 {
			return common.NewError("outbound port must be between 1 and 65535")
		}
		return nil
	case int64:
		if v < 1 || v > 65535 {
			return common.NewError("outbound port must be between 1 and 65535")
		}
		return nil
	default:
		return common.NewError("outbound port must be a valid integer between 1 and 65535")
	}
}

func validateOutboundAddressValue(raw interface{}) error {
	addr, ok := raw.(string)
	if !ok || strings.TrimSpace(addr) == "" {
		return common.NewError("outbound server address is required")
	}
	if strings.ContainsAny(addr, " \t\r\n") {
		return common.NewError("outbound server address contains invalid whitespace")
	}
	return nil
}

func validateOutboundStreamSettings(obj map[string]interface{}) error {
	rawStream, exists := obj["streamSettings"]
	if !exists || rawStream == nil {
		return nil
	}
	stream, ok := rawStream.(map[string]interface{})
	if !ok {
		return common.NewError("outbound streamSettings must be an object")
	}
	if rawNet, ok := stream["network"].(string); ok {
		netType := strings.ToLower(strings.TrimSpace(rawNet))
		switch netType {
		case "kcp", "mkcp", "http", "h2", "quic":
			return common.NewErrorf("unsupported outbound transport network: %s", netType)
		}
	}
	return nil
}

func validateOutboundShape(protocol string, obj map[string]interface{}) error {
	if !allowedOutboundProtocols[protocol] {
		return common.NewError("unsupported outbound protocol")
	}
	settings, exists := obj["settings"]
	if !exists || settings == nil {
		return common.NewError("outbound settings is required")
	}
	settingsMap, ok := settings.(map[string]interface{})
	if !ok {
		return common.NewError("outbound settings must be an object")
	}
	if err := validateOutboundStreamSettings(obj); err != nil {
		return err
	}
	if protocol == "shadowsocks" {
		return validateShadowsocksOutboundSettings(settingsMap)
	}

	switch protocol {
	case "freedom", "blackhole":
		return nil
	case "socks", "http", "shadowsocks", "trojan":
		rawServers, ok := settingsMap["servers"].([]interface{})
		if !ok || len(rawServers) == 0 {
			return common.NewErrorf("%s outbound settings.servers is required", protocol)
		}
		for _, item := range rawServers {
			srv, ok := item.(map[string]interface{})
			if !ok {
				return common.NewErrorf("%s outbound server entry must be an object", protocol)
			}
			if err := validateOutboundAddressValue(srv["address"]); err != nil {
				return err
			}
			if err := validateOutboundPortValue(srv["port"]); err != nil {
				return err
			}
			if protocol == "shadowsocks" {
				method, _ := srv["method"].(string)
				if strings.TrimSpace(method) == "" {
					return common.NewError("shadowsocks outbound method is required")
				}
				pass, _ := srv["password"].(string)
				if strings.TrimSpace(pass) == "" {
					return common.NewError("shadowsocks outbound password is required")
				}
			}
			if protocol == "trojan" {
				pass, _ := srv["password"].(string)
				if strings.TrimSpace(pass) == "" {
					return common.NewError("trojan outbound password is required")
				}
			}
		}
	case "vmess", "vless":
		rawVnext, ok := settingsMap["vnext"].([]interface{})
		if !ok || len(rawVnext) == 0 {
			return common.NewErrorf("%s outbound settings.vnext is required", protocol)
		}
		for _, item := range rawVnext {
			srv, ok := item.(map[string]interface{})
			if !ok {
				return common.NewErrorf("%s outbound vnext entry must be an object", protocol)
			}
			if err := validateOutboundAddressValue(srv["address"]); err != nil {
				return err
			}
			if err := validateOutboundPortValue(srv["port"]); err != nil {
				return err
			}
			users, ok := srv["users"].([]interface{})
			if !ok || len(users) == 0 {
				return common.NewErrorf("%s outbound users is required", protocol)
			}
			for _, u := range users {
				um, ok := u.(map[string]interface{})
				if !ok {
					return common.NewErrorf("%s outbound user must be an object", protocol)
				}
				id, _ := um["id"].(string)
				if strings.TrimSpace(id) == "" {
					return common.NewErrorf("%s outbound user id is required", protocol)
				}
			}
		}
	}
	return nil
}

func validateShadowsocksOutboundSettings(settings map[string]interface{}) error {
	servers, ok := settings["servers"].([]interface{})
	if !ok || len(servers) != 1 {
		return common.NewError("Shadowsocks 出口必须且只能包含一个 server")
	}
	server, ok := servers[0].(map[string]interface{})
	if !ok {
		return common.NewError("Shadowsocks server 配置格式无效")
	}
	address, _ := server["address"].(string)
	if strings.TrimSpace(address) == "" {
		return common.NewError("Shadowsocks 出口地址不能为空")
	}
	port, ok := server["port"].(float64)
	if !ok || port < 1 || port > 65535 || port != float64(int(port)) {
		return common.NewError("Shadowsocks 出口端口必须是 1-65535 的整数")
	}
	method, _ := server["method"].(string)
	password, _ := server["password"].(string)
	return ssservice.ValidateCredential(method, password)
}

func resolveTargetTag(targetType string, targetId int, egresses map[int]*n5model.Egress, pools map[int]*n5model.EgressPool) (string, bool, error) {
	switch normalizeTargetType(targetType) {
	case targetTypeEgress:
		egress, ok := egresses[targetId]
		if !ok {
			return "", false, common.NewError("target egress not found")
		}
		return egress.Tag, false, nil
	case targetTypePool:
		pool, ok := pools[targetId]
		if !ok {
			return "", true, common.NewError("target pool not found")
		}
		return pool.Tag, true, nil
	default:
		return "", false, common.NewError("unknown target type")
	}
}

func getInboundByID(inboundId int) (*legacyModel.Inbound, error) {
	return getInboundByIDTx(database.GetDB(), inboundId)
}

func getInboundByIDTx(db *gorm.DB, inboundId int) (*legacyModel.Inbound, error) {
	if db == nil {
		db = database.GetDB()
	}
	inbound := &legacyModel.Inbound{}
	if err := db.Model(&legacyModel.Inbound{}).Where("id = ?", inboundId).First(inbound).Error; err != nil {
		return nil, err
	}
	return inbound, nil
}
