package service

import (
	"encoding/json"
	"github.com/torr9522/n6-ui/database"
	"github.com/torr9522/n6-ui/database/model"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateStreamTransportWhitelist(t *testing.T) {
	allowed := []string{"", "tcp", "TCP", "  tcp  ", "raw", "ws", "WS", "grpc", "httpupgrade", "HTTPUpgrade", "xhttp", "XHTTP", "splithttp"}
	for _, net := range allowed {
		if err := ValidateStreamTransportNetwork(net); err != nil {
			t.Fatalf("expected transport %q to be allowed, got error: %v", net, err)
		}
	}

	rejected := []string{"kcp", "KCP", " kcp ", "http", "HTTP", " http ", "h2", "H2", "quic", "QUIC", " quic ", "domainsocket", "unknown"}
	for _, net := range rejected {
		if err := ValidateStreamTransportNetwork(net); err == nil {
			t.Fatalf("expected transport %q to be rejected, got nil", net)
		}
	}
}

func TestInboundTransportValidationAllWriteEntrypoints(t *testing.T) {
	initServiceTestDB(t)
	inbSvc := &InboundService{}

	// HTTP proxy inbound must NOT be misclassified or rejected!
	httpProxy := &model.Inbound{
		UserId: 1, Remark: "http-proxy", Enable: true, Port: 36001, Protocol: model.Http,
		Settings: `{"accounts":[]}`, StreamSettings: `{}`, Tag: "inbound-36001", Sniffing: `{}`,
	}
	if err := inbSvc.AddInbound(httpProxy); err != nil {
		t.Fatalf("HTTP proxy inbound must be allowed, got: %v", err)
	}

	// Allowed transports via AddInbound (including case/whitespace normalization + httpupgrade + xhttp)
	for i, tr := range []string{"tcp", "  WS  ", "grpc", "HTTPUpgrade", "xhttp"} {
		inb := &model.Inbound{
			UserId: 1, Remark: "ok-" + tr, Enable: true, Port: 36010 + i, Protocol: model.VLESS,
			Settings: `{"clients":[{"id":"11111111-1111-1111-1111-111111111111"}],"decryption":"none"}`,
			StreamSettings: `{"network":"` + tr + `","security":"none"}`,
			Tag: "inbound-ok-" + itoaSimple(i), Sniffing: `{}`,
		}
		if err := inbSvc.AddInbound(inb); err != nil {
			t.Fatalf("AddInbound failed for valid transport %q: %v", tr, err)
		}
		got, err := inbSvc.GetInbound(inb.Id)
		if err != nil { t.Fatalf("GetInbound failed: %v", err) }
		var st map[string]interface{}
		if err := json.Unmarshal([]byte(got.StreamSettings), &st); err != nil { t.Fatalf("unmarshal stream: %v", err) }
		if st["network"] != strings.ToLower(strings.TrimSpace(tr)) {
			t.Fatalf("expected normalized network %q, got %#v", strings.ToLower(strings.TrimSpace(tr)), st["network"])
		}
	}

	// Rejected transports must NOT be written to DB via AddInbound, AddInbounds, or UpdateInbound
	beforeAll, _ := inbSvc.GetAllInbounds()
	beforeCount := len(beforeAll)

	for i, badTr := range []string{"kcp", "http", "h2", "quic", " KCP ", " HTTP ", " QUIC "} {
		bad := &model.Inbound{
			UserId: 1, Remark: "bad-" + badTr, Enable: true, Port: 36100 + i, Protocol: model.VMess,
			Settings: `{"clients":[{"id":"11111111-1111-1111-1111-111111111111","alterId":0}]}`,
			StreamSettings: `{"network":"` + badTr + `","security":"none"}`,
			Tag: "inbound-bad-" + itoaSimple(i), Sniffing: `{}`,
		}
		if err := inbSvc.AddInbound(bad); err == nil {
			t.Fatalf("AddInbound should reject %q", badTr)
		}
		if err := inbSvc.AddInbounds([]*model.Inbound{bad}); err == nil {
			t.Fatalf("AddInbounds should reject %q", badTr)
		}
	}

	// UpdateInbound editing a valid node to an invalid transport must fail and keep DB intact
	validNode := beforeAll[1]
	origStream := validNode.StreamSettings
	badUpdate := *validNode
	badUpdate.StreamSettings = `{"network":"quic","security":"none"}`
	if err := inbSvc.UpdateInbound(&badUpdate); err == nil {
		t.Fatalf("UpdateInbound should reject switching to quic")
	}
	afterValid, _ := inbSvc.GetInbound(validNode.Id)
	if afterValid.StreamSettings != origStream {
		t.Fatalf("rejected UpdateInbound mutated DB streamSettings")
	}

	afterAll, _ := inbSvc.GetAllInbounds()
	if len(afterAll) != beforeCount {
		t.Fatalf("invalid writes leaked into DB: before=%d after=%d", beforeCount, len(afterAll))
	}
}

func TestDirtyHistoricalDatabaseProtection(t *testing.T) {
	initServiceTestDB(t)
	inbSvc := &InboundService{}
	xraySvc := &XrayService{}

	// Directly insert historical dirty rows bypassing validation (simulating legacy DB / backup restore)
	insertDirty := func(port int, proto model.Protocol, net string) *model.Inbound {
		row := &model.Inbound{
			UserId: 1, Remark: "legacy-" + net, Enable: true, Port: port, Protocol: proto,
			Settings: `{"clients":[{"id":"11111111-1111-1111-1111-111111111111"}],"decryption":"none"}`,
			StreamSettings: `{"network":"` + net + `","security":"none","kcpSettings":{"header":{"type":"none"},"seed":""}}`,
			Tag: "inbound-" + itoaSimple(port), Sniffing: `{}`,
		}
		if err := database.GetDB().Create(row).Error; err != nil {
			t.Fatalf("seed dirty row failed: %v", err)
		}
		return row
	}

	// Case 1: Only 1 dirty node -> skipped cleanly, NOT deleted from DB!
	dirtyKCP := insertDirty(37001, model.VLESS, "kcp")
	cfg, err := xraySvc.GetXrayConfig()
	if err != nil { t.Fatalf("GetXrayConfig with 1 dirty node failed: %v", err) }
	for _, inb := range cfg.InboundConfigs {
		if inb.Port == 37001 {
			t.Fatalf("dirty kcp inbound 37001 must be skipped from config.json")
		}
	}
	if _, err := inbSvc.GetInbound(dirtyKCP.Id); err != nil {
		t.Fatalf("dirty historical row must NOT be silently deleted from DB: %v", err)
	}

	// Case 2 & 3: Multiple dirty nodes (kcp + http + quic) + valid node -> valid node loads cleanly!
	dirtyHTTP := insertDirty(37002, model.VLESS, "http")
	dirtyQUIC := insertDirty(37003, model.VLESS, "quic")
	validNode := &model.Inbound{
		UserId: 1, Remark: "valid-vless", Enable: true, Port: 37010, Protocol: model.VLESS,
		Settings: `{"clients":[{"id":"22222222-2222-2222-2222-222222222222"}],"decryption":"none"}`,
		StreamSettings: `{"network":"tcp","security":"none"}`,
		Tag: "inbound-37010", Sniffing: `{}`,
	}
	if err := inbSvc.AddInbound(validNode); err != nil { t.Fatalf("add valid node while dirty DB exists: %v", err) }

	cfg, err = xraySvc.GetXrayConfig()
	if err != nil { t.Fatalf("GetXrayConfig failed with mixed dirty+valid DB: %v", err) }
	foundValid := false
	for _, inb := range cfg.InboundConfigs {
		if inb.Port == 37001 || inb.Port == 37002 || inb.Port == 37003 {
			t.Fatalf("dirty inbound port %d leaked into config.json", inb.Port)
		}
		if inb.Port == 37010 {
			foundValid = true
		}
	}
	if !foundValid { t.Fatalf("valid inbound 37010 was blocked by dirty rows!") }

	// Optional real xray run -test on the generated config from dirty DB!
	if xrayBin := os.Getenv("XUI_TEST_XRAY_BIN"); xrayBin != "" {
		cfg.LogConfig = []byte(`{"loglevel":"warning"}`)
		data, _ := json.MarshalIndent(cfg, "", "  ")
		cfgFile := filepath.Join(t.TempDir(), "dirty-db-config.json")
		_ = os.WriteFile(cfgFile, data, 0600)
		cmd := exec.Command(xrayBin, "run", "-test", "-c", cfgFile)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("xray run -test failed on dirty DB generated config: %v\n%s", err, string(out))
		}
	}

	// Case 4: Disabling dirty node via UpdateInbound is allowed (so user can turn it off)
	disableCopy := *dirtyHTTP
	disableCopy.Enable = false
	if err := inbSvc.UpdateInbound(&disableCopy); err != nil {
		t.Fatalf("disabling historical dirty node should succeed, got: %v", err)
	}
	// Re-enabling without fixing transport must be rejected!
	reenableCopy := disableCopy
	reenableCopy.Enable = true
	if err := inbSvc.UpdateInbound(&reenableCopy); err == nil {
		t.Fatalf("re-enabling dirty node without fixing transport must be rejected")
	}

	// Case 5: Deleting dirty node works cleanly
	if err := inbSvc.DelInbound(dirtyQUIC.Id); err != nil {
		t.Fatalf("deleting dirty node failed: %v", err)
	}

	// Case 6: Repairing dirty node to valid transport (ws) succeeds and enters config.json!
	repairCopy := *dirtyKCP
	repairCopy.StreamSettings = `{"network":"ws","security":"none","wsSettings":{"path":"/fixed"}}`
	if err := inbSvc.UpdateInbound(&repairCopy); err != nil {
		t.Fatalf("repairing dirty node to ws failed: %v", err)
	}
	cfg, err = xraySvc.GetXrayConfig()
	if err != nil { t.Fatalf("GetXrayConfig after repair failed: %v", err) }
	foundRepaired := false
	for _, inb := range cfg.InboundConfigs {
		if inb.Port == 37001 { foundRepaired = true }
	}
	if !foundRepaired { t.Fatalf("repaired node 37001 should now be present in config.json") }
}
