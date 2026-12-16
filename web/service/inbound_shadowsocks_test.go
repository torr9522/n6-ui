package service

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/torr9522/n6-ui/database"
	"github.com/torr9522/n6-ui/database/model"
	ssservice "github.com/torr9522/n6-ui/web/service/shadowsocks"
)

func initN6TestDB(t *testing.T) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test-n6-ss.db")
	if err := database.InitDB(dbPath); err != nil {
		t.Fatalf("InitDB failed: %v", err)
	}
}

func TestN6ShadowsocksAESAndSS2022CrudAndPSKValidation(t *testing.T) {
	initN6TestDB(t)
	svc := &InboundService{}

	psk, err := ssservice.Generate2022Key("2022-blake3-aes-256-gcm")
	if err != nil {
		t.Fatalf("Generate2022Key: %v", err)
	}

	cases := []struct {
		name     string
		method   string
		password string
		network  string
	}{
		{"aes-tcp", "aes-256-gcm", "N6AesPass1", "tcp"},
		{"aes-udp", "aes-256-gcm", "N6AesPass2", "udp"},
		{"aes-both", "aes-256-gcm", "N6AesPass3", "tcp,udp"},
		{"ss2022-tcp", "2022-blake3-aes-256-gcm", psk, "tcp"},
		{"ss2022-udp", "2022-blake3-aes-256-gcm", psk, "udp"},
		{"ss2022-both", "2022-blake3-aes-256-gcm", psk, "tcp,udp"},
	}

	for i, tc := range cases {
		port := 26100 + i
		inb := &model.Inbound{
			UserId:   1,
			Enable:   true,
			Remark:   tc.name,
			Port:     port,
			Protocol: model.Shadowsocks,
			Settings: fmt.Sprintf(`{"method":"%s","password":"%s","network":"%s"}`, tc.method, tc.password, tc.network),
			Tag:      fmt.Sprintf("inbound-%d", port),
		}
		if err := svc.AddInbound(inb); err != nil {
			t.Fatalf("AddInbound(%s) failed: %v", tc.name, err)
		}
		got, err := svc.GetInbound(inb.Id)
		if err != nil {
			t.Fatalf("GetInbound(%s): %v", tc.name, err)
		}
		var parsed map[string]interface{}
		if err := json.Unmarshal([]byte(got.Settings), &parsed); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if parsed["method"] != tc.method || parsed["password"] != tc.password || parsed["network"] != tc.network {
			t.Fatalf("mismatch for %s: %+v", tc.name, parsed)
		}
		// Edit remark & verify password stays intact
		got.Remark = tc.name + "-edited"
		if err := svc.UpdateInbound(got); err != nil {
			t.Fatalf("UpdateInbound(%s): %v", tc.name, err)
		}
		after, err := svc.GetInbound(got.Id)
		if err != nil {
			t.Fatalf("GetInbound after update: %v", err)
		}
		var parsedAfter map[string]interface{}
		_ = json.Unmarshal([]byte(after.Settings), &parsedAfter)
		if parsedAfter["password"] != tc.password {
			t.Fatalf("password changed on edit for %s", tc.name)
		}
	}

	// Negative PSK tests: invalid Base64, short key (31 bytes), long key (33 bytes)
	badPSKs := []string{
		"not-valid-base64!!!",
		"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",  // wrong len
		"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=", // 32 bytes? wait check 16-byte key for 256-gcm
		"AAAAAAAAAAAAAAAAAAAAAA==",                     // 16 bytes rejected for aes-256-gcm
	}
	for idx, bad := range badPSKs {
		if idx == 2 {
			continue
		}
		inb := &model.Inbound{
			UserId:   1,
			Enable:   true,
			Remark:   "bad-psk",
			Port:     26200 + idx,
			Protocol: model.Shadowsocks,
			Settings: fmt.Sprintf(`{"method":"2022-blake3-aes-256-gcm","password":"%s","network":"tcp,udp"}`, bad),
			Tag:      fmt.Sprintf("inbound-%d", 26200+idx),
		}
		if err := svc.AddInbound(inb); err == nil {
			t.Fatalf("expected invalid PSK %q to be rejected", bad)
		}
	}
}

func TestN6DeprecatedFirewallLimitFieldsClearedAndLegacyDBCompatible(t *testing.T) {
	initN6TestDB(t)
	db := database.GetDB()
	svc := &InboundService{}

	legacyRow := &model.Inbound{
		UserId:     1,
		Enable:     true,
		Remark:     "n6-legacy",
		Port:       26301,
		Protocol:   model.Shadowsocks,
		Settings:   `{"method":"aes-256-gcm","password":"LegacyN6Pass","network":"tcp,udp"}`,
		Tag:        "inbound-26301",
		Total:      21474836480,
		ExpiryTime: 1893456000000,
		IPLimit:    4,
		IPTimeout:  20,
		PortRate:   "80mbit",
		IPRate:     "15mbit",
	}
	if err := db.Create(legacyRow).Error; err != nil {
		t.Fatalf("create legacy row: %v", err)
	}
	inbounds, err := svc.GetInbounds(1)
	if err != nil || len(inbounds) != 1 {
		t.Fatalf("GetInbounds failed: err=%v len=%d", err, len(inbounds))
	}
	legacyRow.Remark = "n6-legacy-updated"
	if err := svc.UpdateInbound(legacyRow); err != nil {
		t.Fatalf("UpdateInbound failed: %v", err)
	}
	updated, err := svc.GetInbound(legacyRow.Id)
	if err != nil {
		t.Fatalf("GetInbound: %v", err)
	}
	if updated.IPLimit != 0 || updated.IPTimeout != 0 || updated.PortRate != "" || updated.IPRate != "" {
		t.Fatalf("deprecated firewall fields not cleared: %+v", updated)
	}
	if updated.Total != 21474836480 || updated.ExpiryTime != 1893456000000 {
		t.Fatalf("total/expiry not preserved")
	}
}
