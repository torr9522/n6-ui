package templates

func AI() *Definition {
	return &Definition{
		Name:        "ai",
		DisplayName: "AI 分流",
		Description: "为常见 AI 服务生成默认域名分流规则。",
		Rules: []Rule{
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "openai.com"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "chatgpt.com"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "oaistatic.com"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "oaiusercontent.com"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "anthropic.com"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "claude.ai"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "claude.com"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "perplexity.ai"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "githubcopilot.com"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "copilot.microsoft.com"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "gemini.google.com"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "grok.com"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "muse.ai"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "meta.ai"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "manus.im"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "aistudio.google.com"},
			{RuleType: "domain", MatchMode: "exact", MatchValue: "generativelanguage.googleapis.com"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "notebooklm.google.com"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "notebook.google.com"},
			{RuleType: "domain", MatchMode: "exact", MatchValue: "api.x.ai"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "antigravity.google"},
			{RuleType: "domain", MatchMode: "exact", MatchValue: "cloudcode-pa.googleapis.com"},
			{RuleType: "domain", MatchMode: "exact", MatchValue: "daily-cloudcode-pa.googleapis.com"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "cursor.com"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "mistral.ai"},
			{RuleType: "domain", MatchMode: "suffix", MatchValue: "character.ai"},
		},
	}
}
