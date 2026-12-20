//go:build integration

package main

import (
	"os"

	"github.com/olohmann/copilot-model-bridge/internal/copilot"
)

// Test binaries only: production builds can't send the GitHub token anywhere
// but GitHub and Copilot.
func init() {
	overrideUpstream = func(o *copilot.Options) {
		o.APIURL = os.Getenv("COPILOT_TEST_API_URL")
		o.GitHubAPIURL = os.Getenv("COPILOT_TEST_GITHUB_API_URL")
	}
}
