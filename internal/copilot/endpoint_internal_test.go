package copilot

import "testing"

func TestSetAPIBase_OnlyCopilotHosts(t *testing.T) {
	const initial = "https://initial.githubcopilot.com"
	for endpoint, ok := range map[string]bool{
		"https://api.individual.githubcopilot.com":    true,
		"https://API.githubcopilot.com/":              true,
		"http://api.githubcopilot.com":                false,
		"https://evilgithubcopilot.com":               false,
		"https://githubcopilot.com.evil.example":      false,
		"https://api.githubcopilot.com@evil.example/": false,
	} {
		c := NewClient(Options{GitHubToken: "t"})
		c.setAPIBase(initial)
		c.setAPIBase(endpoint)
		if accepted := c.apiBase() != initial; accepted != ok {
			t.Errorf("setAPIBase(%q): accepted = %v, want %v", endpoint, accepted, ok)
		}
	}
}
