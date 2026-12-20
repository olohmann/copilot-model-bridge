package copilot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// signedOutRetry is how long a failed token lookup is reused, so requests
// made while signed out don't each spawn `gh`.
const signedOutRetry = 30 * time.Second

// ghTimeout bounds one `gh auth token` run.
const ghTimeout = 15 * time.Second

// ErrNotSignedIn reports that no GitHub token is available.
var ErrNotSignedIn = errors.New("not signed in to GitHub: run `gh auth login` or set GITHUB_TOKEN")

// tokenSource provides the GitHub token sent to Copilot: a configured token,
// or the GitHub CLI's token, which is re-read after Copilot rejects it.
type tokenSource struct {
	static string
	run    func(context.Context) (string, error)

	mu       sync.Mutex
	cached   string
	err      error // last lookup failure
	failedAt time.Time
}

func newTokenSource(static string, run func(context.Context) (string, error)) *tokenSource {
	if run == nil {
		run = ghAuthToken
	}
	return &tokenSource{static: strings.TrimSpace(static), run: run}
}

func (s *tokenSource) source() string {
	if s.static != "" {
		return "GITHUB_TOKEN"
	}
	return "gh auth token"
}

func (s *tokenSource) token(ctx context.Context) (string, error) {
	if s.static != "" {
		return s.static, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cached != "" {
		return s.cached, nil
	}
	if s.err != nil && time.Since(s.failedAt) < signedOutRetry {
		return "", s.err
	}
	// gh runs independently of the request that needs it, so a cancelled
	// request neither kills it nor turns that into a cached sign-out.
	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ghTimeout)
	defer cancel()
	token, err := s.run(runCtx)
	if err != nil && runCtx.Err() != nil {
		return "", fmt.Errorf("gh auth token: %w", runCtx.Err())
	}
	if err != nil {
		s.err, s.failedAt = &Error{Status: http.StatusUnauthorized, Type: "authentication_error", Code: "not_signed_in",
			Message: fmt.Sprintf("%v (%v)", ErrNotSignedIn, err)}, time.Now()
		return "", s.err
	}
	s.cached, s.err = token, nil
	return token, nil
}

// retry makes the next lookup run again instead of reusing a failure.
func (s *tokenSource) retry() {
	s.mu.Lock()
	s.err = nil
	s.mu.Unlock()
}

// invalidate drops a rejected token and reports whether a retry could use a
// different one.
func (s *tokenSource) invalidate(rejected string) bool {
	if s.static != "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cached != rejected {
		return true // already replaced by a concurrent request
	}
	s.cached = ""
	return true
}

// ghPath finds the GitHub CLI: GH_PATH, then PATH, then the Homebrew
// locations, which a GUI app's PATH lacks.
func ghPath() (string, error) {
	if p := os.Getenv("GH_PATH"); p != "" {
		return p, nil
	}
	if p, err := exec.LookPath("gh"); err == nil {
		return p, nil
	}
	for _, p := range []string{"/opt/homebrew/bin/gh", "/usr/local/bin/gh"} {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p, nil
		}
	}
	return "", errors.New("GitHub CLI (gh) not found")
}

func ghAuthToken(ctx context.Context) (string, error) {
	gh, err := ghPath()
	if err != nil {
		return "", err
	}
	out, err := exec.CommandContext(ctx, gh, "auth", "token", "--hostname", "github.com").Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", fmt.Errorf("gh auth token: %s", strings.TrimSpace(string(exitErr.Stderr)))
		}
		return "", fmt.Errorf("gh auth token: %w", err)
	}
	token := strings.TrimSpace(string(out))
	if token == "" {
		return "", errors.New("gh auth token returned no token")
	}
	return token, nil
}
