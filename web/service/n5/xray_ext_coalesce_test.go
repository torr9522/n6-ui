package n5

import (
	"reflect"
	"testing"
	"github.com/torr9522/n6-ui/database"
	legacyModel "github.com/torr9522/n6-ui/database/model"
	n5model "github.com/torr9522/n6-ui/database/model/n5"
)

func TestGenerateRoutingFragmentsCoalescesConsecutiveSameTargetAndPreservesOrder(t *testing.T) {
	setupR2N5TestDB(t)
	db := database.GetDB()

	egA := &n5model.Egress{Name: "eg-a", Tag: "n5-eg-a", Protocol: "socks", Enabled: true, OutboundJSON: `{"tag":"n5-eg-a","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":18101}]}}`}
	egB := &n5model.Egress{Name: "eg-b", Tag: "n5-eg-b", Protocol: "socks", Enabled: true, OutboundJSON: `{"tag":"n5-eg-b","protocol":"socks","settings":{"servers":[{"address":"127.0.0.1","port":18102}]}}`}
	if err := db.Create(egA).Error; err != nil {
		t.Fatalf("create egA: %v", err)
	}
	if err := db.Create(egB).Error; err != nil {
		t.Fatalf("create egB: %v", err)
	}

	inb := &legacyModel.Inbound{UserId: 1, Enable: true, Port: 27001, Protocol: legacyModel.Socks, Tag: "inbound-27001", Settings: "{}", StreamSettings: "{}", Sniffing: "{}"}
	if err := db.Create(inb).Error; err != nil {
		t.Fatalf("create inbound: %v", err)
	}

	pol := &n5model.TrafficPolicy{Name: "p-coalesce", Enabled: true, DefaultTargetType: targetTypeEgress, DefaultTargetId: egB.Id}
	if err := db.Create(pol).Error; err != nil {
		t.Fatalf("create policy: %v", err)
	}
	// Strict priority sequence:
	// 1-2: domain -> egA (MUST coalesce into 1 rule with 2 domains)
	// 3:   ip     -> egA (MUST NOT merge with domain rule!)
	// 4:   ip     -> egA (MUST coalesce with #3 into 1 ip rule with 2 CIDRs)
	// 5:   domain -> egB (different target -> breaks run!)
	// 6:   domain -> egA (MUST NOT merge back into #1-2, must stay after #5!)
	rules := []*n5model.TrafficPolicyRule{
		{PolicyId: pol.Id, RuleType: ruleTypeDomain, MatchMode: "suffix", MatchValue: "openai.com", TargetType: targetTypeEgress, TargetId: egA.Id, SortOrder: 1, Enabled: true},
		{PolicyId: pol.Id, RuleType: ruleTypeDomain, MatchMode: "suffix", MatchValue: "muse.ai", TargetType: targetTypeEgress, TargetId: egA.Id, SortOrder: 2, Enabled: true},
		{PolicyId: pol.Id, RuleType: ruleTypeIP, MatchMode: "cidr", MatchValue: "93.184.216.0/24", TargetType: targetTypeEgress, TargetId: egA.Id, SortOrder: 3, Enabled: true},
		{PolicyId: pol.Id, RuleType: ruleTypeIP, MatchMode: "cidr", MatchValue: "198.51.100.0/24", TargetType: targetTypeEgress, TargetId: egA.Id, SortOrder: 4, Enabled: true},
		{PolicyId: pol.Id, RuleType: ruleTypeDomain, MatchMode: "exact", MatchValue: "override.example.test", TargetType: targetTypeEgress, TargetId: egB.Id, SortOrder: 5, Enabled: true},
		{PolicyId: pol.Id, RuleType: ruleTypeDomain, MatchMode: "suffix", MatchValue: "later.example.test", TargetType: targetTypeEgress, TargetId: egA.Id, SortOrder: 6, Enabled: true},
	}
	for _, r := range rules {
		if err := db.Create(r).Error; err != nil {
			t.Fatalf("create rule: %v", err)
		}
	}
	if err := db.Create(&n5model.TrafficPolicyBinding{InboundId: inb.Id, PolicyId: pol.Id, Enabled: true}).Error; err != nil {
		t.Fatalf("create binding: %v", err)
	}

	frag, err := (&XrayExtService{}).GenerateRoutingFragments()
	if err != nil {
		t.Fatalf("GenerateRoutingFragments: %v", err)
	}
	got := frag["rules"].([]interface{})
	// Expect 4 coalesced rules + 1 default catch-all = 5 rules total!
	if len(got) != 5 {
		t.Fatalf("expected 5 coalesced routing rules, got %d: %#v", len(got), got)
	}
	r0 := got[0].(map[string]interface{})
	if r0["outboundTag"] != "n5-eg-a" || !reflect.DeepEqual(r0["domain"], []interface{}{"domain:openai.com", "domain:muse.ai"}) {
		t.Fatalf("rule 0 mismatch: %#v", r0)
	}
	if _, hasIP := r0["ip"]; hasIP {
		t.Fatalf("rule 0 must not mix ip and domain: %#v", r0)
	}
	r1 := got[1].(map[string]interface{})
	if r1["outboundTag"] != "n5-eg-a" || !reflect.DeepEqual(r1["ip"], []interface{}{"93.184.216.0/24", "198.51.100.0/24"}) {
		t.Fatalf("rule 1 mismatch: %#v", r1)
	}
	r2 := got[2].(map[string]interface{})
	if r2["outboundTag"] != "n5-eg-b" || !reflect.DeepEqual(r2["domain"], []interface{}{"full:override.example.test"}) {
		t.Fatalf("rule 2 mismatch: %#v", r2)
	}
	r3 := got[3].(map[string]interface{})
	if r3["outboundTag"] != "n5-eg-a" || !reflect.DeepEqual(r3["domain"], []interface{}{"domain:later.example.test"}) {
		t.Fatalf("rule 3 mismatch (must stay after egB override): %#v", r3)
	}
	r4 := got[4].(map[string]interface{})
	if r4["outboundTag"] != "n5-eg-b" {
		t.Fatalf("rule 4 default mismatch: %#v", r4)
	}
}
