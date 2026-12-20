//go:build !integration

package main

import "testing"

// Only test binaries may point the client, and with it the GitHub token, at
// another API.
func TestUpstreamOverrideOnlyInIntegrationBuilds(t *testing.T) {
	if overrideUpstream != nil {
		t.Fatal("production build can override the Copilot API URL")
	}
}
