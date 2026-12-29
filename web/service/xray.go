package service

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/torr9522/n6-ui/database/model"
	"github.com/torr9522/n6-ui/logger"
	n5service "github.com/torr9522/n6-ui/web/service/n5"
	"github.com/torr9522/n6-ui/xray"
	"go.uber.org/atomic"
	"sync"
)

var p *xray.Process
var runningAutoNATMeta autoNATApplyMeta
var lock sync.Mutex
var isNeedXrayRestart atomic.Bool
var applyInProgress atomic.Bool
var result string

var xrayTestConfigFn = xray.TestConfig
var xrayStartProcessFn = func(cfg *xray.Config) (*xray.Process, error) {
	proc := xray.NewProcess(cfg)
	err := proc.Start()
	return proc, err
}

type XrayService struct {
	inboundService InboundService
	settingService SettingService
}

type routingConfig struct {
	DomainStrategy string        `json:"domainStrategy,omitempty"`
	Rules          []routingRule `json:"rules,omitempty"`
}

type routingRule struct {
	Type        string   `json:"type,omitempty"`
	InboundTag  []string `json:"inboundTag,omitempty"`
	IP          []string `json:"ip,omitempty"`
	Protocol    []string `json:"protocol,omitempty"`
	OutboundTag string   `json:"outboundTag,omitempty"`
}

const dokodemoFreedomTag = "dokodemo-freedom"

func (s *XrayService) IsXrayRunning() bool {
	return p != nil && p.IsRunning()
}

func (s *XrayService) GetXrayErr() error {
	if p == nil {
		return nil
	}
	return p.GetErr()
}

func (s *XrayService) GetXrayResult() string {
	if result != "" {
		return result
	}
	if s.IsXrayRunning() {
		return ""
	}
	if p == nil {
		return ""
	}
	result = p.GetResult()
	return result
}

func (s *XrayService) GetXrayVersion() string {
	if p == nil {
		return "Unknown"
	}
	return p.GetVersion()
}

func (s *XrayService) GetXrayConfig() (*xray.Config, error) {
	xrayConfig, _, _, err := s.getXrayConfigWithNATMetaExcluding(nil)
	return xrayConfig, err
}

func (s *XrayService) getXrayConfigWithMeta() (*xray.Config, *n5service.XrayMergeResult, error) {
	cfg, res, _, err := s.getXrayConfigWithNATMetaExcluding(nil)
	return cfg, res, err
}

func (s *XrayService) getXrayConfigWithMetaExcluding(excludedEgressIDs map[int]bool) (*xray.Config, *n5service.XrayMergeResult, error) {
	cfg, res, _, err := s.getXrayConfigWithNATMetaExcluding(excludedEgressIDs)
	return cfg, res, err
}

func (s *XrayService) getXrayConfigWithNATMetaExcluding(excludedEgressIDs map[int]bool) (*xray.Config, *n5service.XrayMergeResult, autoNATApplyMeta, error) {
	var natMeta autoNATApplyMeta
	templateConfig, err := s.settingService.GetXrayConfigTemplate()
	if err != nil {
		return nil, nil, natMeta, err
	}

	xrayConfig := &xray.Config{}
	err = json.Unmarshal([]byte(templateConfig), xrayConfig)
	if err != nil {
		return nil, nil, natMeta, err
	}
	accessIPService := AccessIPService{}
	err = accessIPService.ApplyAccessLogSetting(xrayConfig)
	if err != nil {
		return nil, nil, natMeta, err
	}

	inbounds, err := s.inboundService.GetAllInbounds()
	if err != nil {
		return nil, nil, natMeta, err
	}
	allowPrivateOutboundNeeded := false
	validEnabledInbounds := make([]*model.Inbound, 0, len(inbounds))
	for _, inbound := range inbounds {
		if !inbound.Enable {
			continue
		}
		if streamErr := s.inboundService.ValidateStreamSettings(inbound); streamErr != nil {
			logger.Warningf("skipping inbound id=%d tag=%s port=%d protocol=%s due to unsupported stream transport: %v", inbound.Id, inbound.Tag, inbound.Port, inbound.Protocol, streamErr)
			continue
		}
		validEnabledInbounds = append(validEnabledInbounds, inbound)
		inboundConfig := inbound.GenXrayInboundConfig()
		xrayConfig.InboundConfigs = append(xrayConfig.InboundConfigs, *inboundConfig)
		if inbound.Protocol == model.Dokodemo || inbound.Protocol == model.Tunnel {
			allowPrivateOutboundNeeded = true
		}
	}
	if len(validEnabledInbounds) > 0 && len(xrayConfig.InboundConfigs) >= len(validEnabledInbounds) {
		startIdx := len(xrayConfig.InboundConfigs) - len(validEnabledInbounds)
		natMeta = applyAutoNATUDPRelayToConfigs(context.Background(), defaultAutoNATRelayResolver, validEnabledInbounds, xrayConfig.InboundConfigs[startIdx:])
	}
	if allowPrivateOutboundNeeded {
		err = s.ensureDokodemoTunnelRouting(xrayConfig, validEnabledInbounds)
		if err != nil {
			return nil, nil, natMeta, err
		}
	}

	enabled, err := s.settingService.GetN5XrayExtensionEnable()
	if err != nil {
		return nil, nil, natMeta, err
	}
	if !enabled {
		return xrayConfig, nil, natMeta, nil
	}

	mergeService := n5service.XrayMergeService{}
	mergeResult, err := mergeService.MergeWithMetaExcluding(xrayConfig, excludedEgressIDs)
	if err != nil {
		return nil, nil, natMeta, err
	}
	logger.Infof("N5 merge: outbounds=%d routing=%d bindings=%d", mergeResult.OutboundCount, mergeResult.RoutingRuleCount, mergeResult.BindingCount)
	return mergeResult.Config, mergeResult, natMeta, nil
}

func (s *XrayService) ensureDokodemoTunnelRouting(xrayConfig *xray.Config, inbounds []*model.Inbound) error {
	routing := &routingConfig{}
	raw := string(xrayConfig.RouterConfig)
	if raw != "" && raw != "null" {
		if err := json.Unmarshal(xrayConfig.RouterConfig, routing); err != nil {
			return err
		}
	}

	tags := make([]string, 0)
	for _, inbound := range inbounds {
		if !inbound.Enable {
			continue
		}
		if inbound.Protocol == model.Dokodemo || inbound.Protocol == model.Tunnel {
			tags = append(tags, inbound.Tag)
		}
	}
	if len(tags) == 0 {
		return nil
	}

	if err := ensureTaggedFreedomOutbound(xrayConfig); err != nil {
		return err
	}

	rule := routingRule{
		Type:        "field",
		InboundTag:  tags,
		OutboundTag: dokodemoFreedomTag,
	}

	insertAt := 0
	for insertAt < len(routing.Rules) && isAPIRoutingRule(routing.Rules[insertAt]) {
		insertAt++
	}
	rules := make([]routingRule, 0, len(routing.Rules)+1)
	rules = append(rules, routing.Rules[:insertAt]...)
	rules = append(rules, rule)
	rules = append(rules, routing.Rules[insertAt:]...)
	routing.Rules = rules

	data, err := json.Marshal(routing)
	if err != nil {
		return err
	}
	xrayConfig.RouterConfig = data
	return nil
}


func isAPIRoutingRule(rule routingRule) bool {
	if rule.OutboundTag == "api" {
		return true
	}
	for _, tag := range rule.InboundTag {
		if tag == "api" {
			return true
		}
	}
	return false
}

func ensureTaggedFreedomOutbound(xrayConfig *xray.Config) error {
	outbounds := make([]map[string]interface{}, 0)
	raw := string(xrayConfig.OutboundConfigs)
	if raw != "" && raw != "null" {
		if err := json.Unmarshal(xrayConfig.OutboundConfigs, &outbounds); err != nil {
			return err
		}
	}

	for _, outbound := range outbounds {
		if tag, ok := outbound["tag"].(string); ok && tag == dokodemoFreedomTag {
			return nil
		}
	}

	outbounds = append(outbounds, map[string]interface{}{
		"protocol": "freedom",
		"settings": map[string]interface{}{},
		"tag":      dokodemoFreedomTag,
	})

	data, err := json.Marshal(outbounds)
	if err != nil {
		return err
	}
	xrayConfig.OutboundConfigs = data
	return nil
}

func (s *XrayService) GetXrayTraffic() ([]*xray.Traffic, error) {
	if !s.IsXrayRunning() {
		return nil, errors.New("xray is not running")
	}
	return p.GetTraffic(true)
}

func (s *XrayService) RestartXray(isForce bool) error {
	lock.Lock()
	defer lock.Unlock()
	applyInProgress.Store(true)
	defer applyInProgress.Store(false)
	isNeedXrayRestart.Store(false)
	logger.Debug("restart xray, force:", isForce)

	mergeService := n5service.XrayMergeService{}
	updateMergeHistory := func(mergeResult *n5service.XrayMergeResult, status string, applyErr error) {
		if mergeResult == nil || mergeResult.HistoryID <= 0 {
			return
		}
		if err := mergeService.UpdateHistoryStatus(mergeResult.HistoryID, status, applyErr); err != nil {
			logger.Warningf("update N5 xray config history failed, id=%d status=%s err=%v", mergeResult.HistoryID, status, err)
		}
	}

	xrayConfig, mergeResult, natMeta, err := s.getXrayConfigWithNATMetaExcluding(nil)
	if err != nil {
		if p == nil || !p.IsRunning() {
			runningAutoNATMeta = autoNATApplyMeta{}
			defaultAutoNATRelayResolver.recordAppliedState(natMeta.Eligible, "")
		}
		if natMeta.Eligible {
			defaultAutoNATRelayResolver.recordApplyFailure(natMeta.IP)
		}
		recordApplyFailure("", p != nil && p.IsRunning(), err)
		return err
	}

	quarantinedCount := 0
	err = xrayTestConfigFn(xrayConfig)
	if err != nil && mergeResult != nil {
		if excluded := findInvalidHistoricalEgresses(); len(excluded) > 0 {
			if qCfg, qRes, qNatMeta, qErr := s.getXrayConfigWithNATMetaExcluding(excluded); qErr == nil && qCfg != nil {
				if qTestErr := xrayTestConfigFn(qCfg); qTestErr == nil {
					updateMergeHistory(mergeResult, n5service.XrayHistoryStatusFailed(), err)
					xrayConfig = qCfg
					mergeResult = qRes
					natMeta = qNatMeta
					quarantinedCount = len(excluded)
					err = nil
				}
			}
		}
	}
	if err != nil {
		updateMergeHistory(mergeResult, n5service.XrayHistoryStatusFailed(), err)
		h := ""
		if mergeResult != nil {
			h = mergeResult.ConfigHash
		}
		if p == nil || !p.IsRunning() {
			runningAutoNATMeta = autoNATApplyMeta{}
			defaultAutoNATRelayResolver.recordAppliedState(natMeta.Eligible, "")
		}
		if natMeta.Eligible {
			defaultAutoNATRelayResolver.recordApplyFailure(natMeta.IP)
		}
		recordApplyFailure(h, p != nil && p.IsRunning(), err)
		return err
	}
	updateMergeHistory(mergeResult, n5service.XrayHistoryStatusValidated(), nil)

	mergeHash := ""
	if mergeResult != nil {
		mergeHash = mergeResult.ConfigHash
	}

	var oldConfig *xray.Config
	oldNATMeta := runningAutoNATMeta
	if p != nil && p.IsRunning() {
		if !isForce && p.GetConfig().Equals(xrayConfig) {
			logger.Debug("not need to restart xray")
			runningAutoNATMeta = natMeta
			defaultAutoNATRelayResolver.recordAppliedState(natMeta.Eligible, natMeta.IP)
			updateMergeHistory(mergeResult, n5service.XrayHistoryStatusApplied(), nil)
			recordApplySuccess(mergeHash, quarantinedCount)
			return nil
		}
		oldConfig = p.GetConfig()
		p.Stop()
	}

	newProc, err := xrayStartProcessFn(xrayConfig)
	p = newProc
	result = ""
	if err == nil {
		runningAutoNATMeta = natMeta
		defaultAutoNATRelayResolver.recordAppliedState(natMeta.Eligible, natMeta.IP)
		updateMergeHistory(mergeResult, n5service.XrayHistoryStatusApplied(), nil)
		recordApplySuccess(mergeHash, quarantinedCount)
		return nil
	}
	rolledBack := false
	if oldConfig != nil {
		logger.Warning("new xray start failed, trying rollback:", err)
		rollbackProcess, rollbackErr := xrayStartProcessFn(oldConfig)
		if rollbackErr == nil {
			p = rollbackProcess
			rolledBack = true
			runningAutoNATMeta = oldNATMeta
			defaultAutoNATRelayResolver.recordAppliedState(oldNATMeta.Eligible, oldNATMeta.IP)
		} else {
			logger.Error("rollback xray start failed:", rollbackErr)
			runningAutoNATMeta = autoNATApplyMeta{}
			defaultAutoNATRelayResolver.recordAppliedState(natMeta.Eligible, "")
		}
	} else {
		runningAutoNATMeta = autoNATApplyMeta{}
		defaultAutoNATRelayResolver.recordAppliedState(natMeta.Eligible, "")
	}
	if natMeta.Eligible {
		defaultAutoNATRelayResolver.recordApplyFailure(natMeta.IP)
	}
	updateMergeHistory(mergeResult, n5service.XrayHistoryStatusFailed(), err)
	recordApplyFailure(mergeHash, rolledBack, err)
	return err
}

func (s *XrayService) StopXray() error {
	lock.Lock()
	defer lock.Unlock()
	logger.Debug("stop xray")
	runningAutoNATMeta = autoNATApplyMeta{}
	defaultAutoNATRelayResolver.recordAppliedState(false, "")
	if s.IsXrayRunning() {
		return p.Stop()
	}
	return errors.New("xray is not running")
}

func (s *XrayService) SetToNeedRestart() {
	isNeedXrayRestart.Store(true)
}

func (s *XrayService) IsNeedRestartAndSetFalse() bool {
	return isNeedXrayRestart.CAS(true, false)
}
