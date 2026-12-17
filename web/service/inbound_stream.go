package service

import (
	"encoding/json"
	"fmt"
	"github.com/torr9522/n6-ui/database/model"
	"github.com/torr9522/n6-ui/util/common"
	"strings"
)

// NormalizeStreamNetwork standardizes Xray streamSettings.network values.
func NormalizeStreamNetwork(network string) string {
	return strings.ToLower(strings.TrimSpace(network))
}

// ValidateStreamTransportNetwork validates streamSettings.network against the exact
// transport whitelist supported by the pinned Xray 26.5.3 core.
func ValidateStreamTransportNetwork(network string) error {
	normalized := NormalizeStreamNetwork(network)
	switch normalized {
	case "", "tcp", "raw", "ws", "grpc", "httpupgrade", "xhttp", "splithttp":
		return nil
	case "kcp":
		return common.NewError("当前 Xray 核心不支持 kcp 传输协议，请改用 tcp、ws、grpc、httpupgrade 或 xhttp")
	case "http", "h2":
		return common.NewError("当前 Xray 核心不支持旧版 http/h2 流传输协议，请改用 tcp、ws、grpc、httpupgrade 或 xhttp（HTTP 代理入站协议不受影响）")
	case "quic":
		return common.NewError("当前 Xray 核心不支持 quic 传输协议，请改用 tcp、ws、grpc、httpupgrade 或 xhttp")
	default:
		return common.NewError(fmt.Sprintf("当前 Xray 核心不支持该传输协议: %s（支持的传输: tcp、raw、ws、grpc、httpupgrade、xhttp、splithttp）", normalized))
	}
}

func extractStreamNetwork(rawStream string) (string, bool, error) {
	trimmed := strings.TrimSpace(rawStream)
	if trimmed == "" || trimmed == "null" || trimmed == "{}" {
		return "", false, nil
	}
	var stream map[string]interface{}
	if err := json.Unmarshal([]byte(trimmed), &stream); err != nil {
		return "", false, common.NewError("流传输配置 JSON 格式无效")
	}
	val, exists := stream["network"]
	if !exists || val == nil {
		return "", false, nil
	}
	netStr, ok := val.(string)
	if !ok {
		return "", false, common.NewError("流传输配置 network 字段格式无效")
	}
	return NormalizeStreamNetwork(netStr), true, nil
}

// ValidateStreamSettings validates streamSettings.network for an inbound.
// HTTP proxy inbounds (protocol=http) are unaffected unless they explicitly specify an invalid stream transport.
func (s *InboundService) ValidateStreamSettings(inbound *model.Inbound) error {
	if inbound == nil {
		return nil
	}
	if inbound.Protocol == model.Http {
		return nil
	}
	network, exists, err := extractStreamNetwork(inbound.StreamSettings)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	return ValidateStreamTransportNetwork(network)
}

// NormalizeStreamSettings normalizes streamSettings.network (trim + lowercase) when present.
func (s *InboundService) NormalizeStreamSettings(inbound *model.Inbound) error {
	if inbound == nil || inbound.Protocol == model.Http {
		return nil
	}
	trimmed := strings.TrimSpace(inbound.StreamSettings)
	if trimmed == "" || trimmed == "null" || trimmed == "{}" {
		return nil
	}
	var stream map[string]interface{}
	if err := json.Unmarshal([]byte(trimmed), &stream); err != nil {
		return common.NewError("流传输配置 JSON 格式无效")
	}
	val, exists := stream["network"]
	if !exists || val == nil {
		return nil
	}
	netStr, ok := val.(string)
	if !ok {
		return common.NewError("流传输配置 network 字段格式无效")
	}
	normalized := NormalizeStreamNetwork(netStr)
	if normalized == netStr {
		return nil
	}
	stream["network"] = normalized
	data, err := json.Marshal(stream)
	if err != nil {
		return err
	}
	inbound.StreamSettings = string(data)
	return nil
}

func (s *InboundService) isDisablingUnchangedLegacyStream(oldInbound *model.Inbound, newInbound *model.Inbound) bool {
	if oldInbound == nil || newInbound == nil || newInbound.Enable {
		return false
	}
	if s.ValidateStreamSettings(oldInbound) == nil {
		return false
	}
	oldNet, oldExists, oldErr := extractStreamNetwork(oldInbound.StreamSettings)
	newNet, newExists, newErr := extractStreamNetwork(newInbound.StreamSettings)
	if oldErr != nil || newErr != nil || !oldExists || !newExists {
		return false
	}
	return oldNet == newNet && oldInbound.Protocol == newInbound.Protocol
}
