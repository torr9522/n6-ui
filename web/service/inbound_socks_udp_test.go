package service

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/torr9522/n6-ui/database"
	"github.com/torr9522/n6-ui/database/model"
)

func socksUDPTestInbound(protocol model.Protocol, port int, listen, settings string) *model.Inbound {
	return &model.Inbound{
		UserId:         1,
		Remark:         "socks-udp-test",
		Enable:         true,
		Listen:         listen,
		Port:           port,
		Protocol:       protocol,
		Settings:       settings,
		StreamSettings: `{}`,
		Tag:            "socks-udp-test-" + string(protocol) + "-" + strings.ReplaceAll(settings, " ", ""),
		Sniffing:       `{}`,
	}
}

func decodeSocksUDPTestSettings(t *testing.T, settings string) map[string]interface{} {
	t.Helper()
	decoded := map[string]interface{}{}
	if err := json.Unmarshal([]byte(settings), &decoded); err != nil {
		t.Fatalf("decode settings failed: %v", err)
	}
	return decoded
}

func validateAndNormalizeSocks(s *InboundService, inbound *model.Inbound) error {
	if err := s.validateProtocolSettings(inbound); err != nil {
		return err
	}
	s.normalizeProtocolSettings(inbound)
	return nil
}

func TestNormalizeSocksAndMixedUDPRelayIP(t *testing.T) {
	service := &InboundService{}
	protocols := []model.Protocol{model.Socks, model.Mixed}

	for _, protocol := range protocols {
		t.Run(string(protocol)+" empty IP", func(t *testing.T) {
			inbound := socksUDPTestInbound(protocol, 23001, "", `{"auth":"noauth","udp":true,"ip":""}`)
			if err := validateAndNormalizeSocks(service, inbound); err != nil {
				t.Fatalf("normalize failed: %v", err)
			}
			settings := decodeSocksUDPTestSettings(t, inbound.Settings)
			if _, exists := settings["ip"]; exists {
				t.Fatalf("empty Relay IP was not omitted: %s", inbound.Settings)
			}
			if settings["udp"] != true {
				t.Fatalf("UDP default changed: %v", settings["udp"])
			}
			if inbound.Listen != "" {
				t.Fatalf("listen changed: %q", inbound.Listen)
			}
		})

		for _, ip := range []string{"198.51.100.10", "10.37.110.2", "100.64.0.1"} {
			t.Run(string(protocol)+" retains "+ip, func(t *testing.T) {
				inbound := socksUDPTestInbound(protocol, 23002, "10.37.110.3",
					`{"auth":"noauth","udp":true,"ip":"  `+ip+`  "}`)
				if err := validateAndNormalizeSocks(service, inbound); err != nil {
					t.Fatalf("normalize failed: %v", err)
				}
				settings := decodeSocksUDPTestSettings(t, inbound.Settings)
				if settings["ip"] != ip {
					t.Fatalf("Relay IP mismatch: got %v want %s", settings["ip"], ip)
				}
				if inbound.Listen != "10.37.110.3" {
					t.Fatalf("Relay IP normalization changed listen: %q", inbound.Listen)
				}
			})
		}

		t.Run(string(protocol)+" UDP disabled", func(t *testing.T) {
			inbound := socksUDPTestInbound(protocol, 23003, "", `{"auth":"noauth","udp":false,"ip":"not-an-ip"}`)
			if err := validateAndNormalizeSocks(service, inbound); err != nil {
				t.Fatalf("normalize failed: %v", err)
			}
			settings := decodeSocksUDPTestSettings(t, inbound.Settings)
			if _, exists := settings["ip"]; exists {
				t.Fatalf("disabled UDP retained Relay IP: %s", inbound.Settings)
			}
		})

		t.Run(string(protocol)+" missing UDP defaults true", func(t *testing.T) {
			inbound := socksUDPTestInbound(protocol, 23004, "", `{"auth":"noauth"}`)
			if err := validateAndNormalizeSocks(service, inbound); err != nil {
				t.Fatalf("normalize failed: %v", err)
			}
			settings := decodeSocksUDPTestSettings(t, inbound.Settings)
			if settings["udp"] != true {
				t.Fatalf("missing UDP did not default true: %v", settings["udp"])
			}
			if _, exists := settings["ip"]; exists {
				t.Fatalf("missing Relay IP was not omitted: %s", inbound.Settings)
			}
		})
	}
}

func TestNormalizeSocksUDPRelayRejectsNonIPv4(t *testing.T) {
	service := &InboundService{}
	for _, ip := range []string{"999.1.1.1", "example.com", "2001:db8::1"} {
		inbound := socksUDPTestInbound(model.Socks, 23101, "", `{"auth":"noauth","udp":true,"ip":"`+ip+`"}`)
		if err := validateAndNormalizeSocks(service, inbound); err == nil ||
			!strings.Contains(err.Error(), "UDP Relay IP") {
			t.Fatalf("expected clear IPv4 error for %q, got %v", ip, err)
		}
	}
}

func TestSocksUDPRelayPersistencePaths(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "socks-udp-relay.db")
	if err := database.InitDB(dbPath); err != nil {
		t.Fatalf("init db failed: %v", err)
	}
	service := &InboundService{}

	single := socksUDPTestInbound(model.Socks, 23201, "", `{"auth":"noauth","udp":true}`)
	single.Tag = "socks-udp-single"
	if err := service.AddInbound(single); err != nil {
		t.Fatalf("single add failed: %v", err)
	}
	if _, exists := decodeSocksUDPTestSettings(t, single.Settings)["ip"]; exists {
		t.Fatalf("single add persisted empty Relay IP: %s", single.Settings)
	}

	batchSocks := socksUDPTestInbound(model.Socks, 23202, "", `{"auth":"noauth","udp":true,"ip":"10.37.110.2"}`)
	batchSocks.Tag = "socks-udp-batch-socks"
	batchMixed := socksUDPTestInbound(model.Mixed, 23203, "", `{"auth":"noauth","udp":true}`)
	batchMixed.Tag = "socks-udp-batch-mixed"
	if err := service.AddInbounds([]*model.Inbound{batchSocks, batchMixed}); err != nil {
		t.Fatalf("batch add failed: %v", err)
	}
	if got := decodeSocksUDPTestSettings(t, batchSocks.Settings)["ip"]; got != "10.37.110.2" {
		t.Fatalf("batch custom Relay IP mismatch: %v", got)
	}
	if _, exists := decodeSocksUDPTestSettings(t, batchMixed.Settings)["ip"]; exists {
		t.Fatalf("batch add persisted empty Relay IP: %s", batchMixed.Settings)
	}

	single.Listen = "10.37.110.3"
	single.Settings = `{"auth":"noauth","udp":true,"ip":"10.37.110.2"}`
	if err := service.UpdateInbound(single); err != nil {
		t.Fatalf("update failed: %v", err)
	}
	stored, err := service.GetInbound(single.Id)
	if err != nil {
		t.Fatalf("get updated inbound failed: %v", err)
	}
	if stored.Listen != "10.37.110.3" {
		t.Fatalf("update changed listen: %q", stored.Listen)
	}
	if got := decodeSocksUDPTestSettings(t, stored.Settings)["ip"]; got != "10.37.110.2" {
		t.Fatalf("updated Relay IP mismatch: %v", got)
	}
	stored.Settings = `{"auth":"noauth","udp":true,"ip":"invalid"}`
	if err := service.UpdateInbound(stored); err == nil {
		t.Fatal("update accepted invalid Relay IP")
	}
	stored, err = service.GetInbound(single.Id)
	if err != nil {
		t.Fatalf("get inbound after rejected update failed: %v", err)
	}
	if got := decodeSocksUDPTestSettings(t, stored.Settings)["ip"]; got != "10.37.110.2" {
		t.Fatalf("rejected update changed stored Relay IP: %v", got)
	}

	invalid := socksUDPTestInbound(model.Mixed, 23204, "", `{"auth":"noauth","udp":true,"ip":"invalid"}`)
	invalid.Tag = "socks-udp-invalid"
	if err := service.AddInbound(invalid); err == nil {
		t.Fatal("single add accepted invalid Relay IP")
	}
	invalidBatch := socksUDPTestInbound(model.Socks, 23205, "", `{"auth":"noauth","udp":true,"ip":"300.1.1.1"}`)
	invalidBatch.Tag = "socks-udp-invalid-batch"
	if err := service.AddInbounds([]*model.Inbound{invalidBatch}); err == nil {
		t.Fatal("batch add accepted invalid Relay IP")
	}
	var invalidBatchCount int64
	if err := database.GetDB().Model(&model.Inbound{}).Where("port = ?", invalidBatch.Port).Count(&invalidBatchCount).Error; err != nil {
		t.Fatalf("count invalid batch inbound failed: %v", err)
	}
	if invalidBatchCount != 0 {
		t.Fatalf("invalid batch persisted %d rows", invalidBatchCount)
	}

	if err := database.InitDB(dbPath); err != nil {
		t.Fatalf("re-init db failed: %v", err)
	}
	stored, err = service.GetInbound(single.Id)
	if err != nil {
		t.Fatalf("get inbound after restart cleanup failed: %v", err)
	}
	if got := decodeSocksUDPTestSettings(t, stored.Settings)["ip"]; got != "10.37.110.2" {
		t.Fatalf("restart cleanup changed custom Relay IP: %v", got)
	}
	stored, err = service.GetInbound(batchMixed.Id)
	if err != nil {
		t.Fatalf("get mixed inbound after restart cleanup failed: %v", err)
	}
	if _, exists := decodeSocksUDPTestSettings(t, stored.Settings)["ip"]; exists {
		t.Fatalf("restart cleanup injected Relay IP: %s", stored.Settings)
	}
}

func TestNormalizeSocksUDPDoesNotChangeOtherProtocols(t *testing.T) {
	inbound := socksUDPTestInbound(model.Shadowsocks, 23301, "", `{"method":"aes-128-gcm","password":"test"}`)
	original := inbound.Settings
	if err := validateAndNormalizeSocks(&InboundService{}, inbound); err != nil {
		t.Fatalf("normalize other protocol failed: %v", err)
	}
	if inbound.Settings != original {
		t.Fatalf("other protocol settings changed: got %s want %s", inbound.Settings, original)
	}
}
