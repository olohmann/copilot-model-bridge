package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/olohmann/copilot-model-bridge/internal/copilot/copilottest"
)

const smokeVersion = "9.9.9-it"

// buildServer builds cmd/server with the integration tag, which lets the
// binary use a fake Copilot API.
func buildServer(t *testing.T) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(file), "..", "..")
	bin := filepath.Join(t.TempDir(), "server")
	cmd := exec.Command("go", "build", "-tags", "integration", "-ldflags", "-X main.version="+smokeVersion, "-o", bin, "./cmd/server")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	return port
}

// process is a running server binary.
type process struct {
	cmd  *exec.Cmd
	logs *lockedBuffer
	done chan error
}

func start(t *testing.T, bin string, env []string, args ...string) *process {
	t.Helper()
	p := &process{cmd: exec.Command(bin, args...), logs: &lockedBuffer{}, done: make(chan error, 1)}
	p.cmd.Env = append(os.Environ(), env...)
	p.cmd.Stdout, p.cmd.Stderr = p.logs, p.logs
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { p.done <- p.cmd.Wait() }()
	t.Cleanup(func() {
		_ = p.cmd.Process.Kill()
		if t.Failed() {
			t.Logf("server output:\n%s", p.logs.String())
		}
	})
	return p
}

// exitCode waits for the process to exit.
func (p *process) exitCode(t *testing.T, within time.Duration) int {
	t.Helper()
	select {
	case err := <-p.done:
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode()
		}
		if err != nil {
			t.Fatal(err)
		}
		return 0
	case <-time.After(within):
		t.Fatalf("process still running after %s", within)
		return -1
	}
}

func waitHealthy(t *testing.T, url string, p *process) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-p.done:
			t.Fatalf("server exited during startup: %v", err)
		default:
		}
		if resp, err := http.Get(url + "/healthz"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("server did not become healthy")
}

func TestSmoke_Binary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the server binary")
	}
	bin := buildServer(t)

	out, err := exec.Command(bin, "--version").Output()
	if err != nil || strings.TrimSpace(string(out)) != smokeVersion {
		t.Fatalf("--version = %q, %v", out, err)
	}

	// The fake upstream checks the token and the server's identity.
	up := &env{t: t, handlers: map[string]http.HandlerFunc{}}
	up.up = copilottest.NewServer(t, catalog, up.dispatch)

	port, adminPort := freePort(t), freePort(t)
	vars := []string{
		"HOST=127.0.0.1", "PORT=" + port, "API_KEY=" + apiKey, "GITHUB_TOKEN=" + githubToken,
		"DEFAULT_MODEL=gpt-chat", "LOG_LEVEL=debug",
		"ADMIN_ADDR=127.0.0.1:" + adminPort, "ADMIN_TOKEN=admin-token",
		"COPILOT_TEST_API_URL=" + up.up.URL, "COPILOT_TEST_GITHUB_API_URL=" + up.up.URL,
	}
	srv := start(t, bin, vars)
	url := "http://127.0.0.1:" + port
	waitHealthy(t, url, srv)

	t.Run("healthcheck", func(t *testing.T) {
		probe := exec.Command(bin, "--healthcheck")
		probe.Env = append(os.Environ(), "HOST=127.0.0.1", "PORT="+port)
		if err := probe.Run(); err != nil {
			t.Fatalf("--healthcheck against a healthy server: %v", err)
		}
		probe = exec.Command(bin, "--healthcheck")
		probe.Env = append(os.Environ(), "HOST=127.0.0.1", "PORT="+freePort(t))
		if err := probe.Run(); err == nil {
			t.Fatal("--healthcheck succeeded without a server")
		}
	})

	t.Run("every API", func(t *testing.T) {
		client := &env{t: t, url: url}
		var c chatCompletion
		decode(t, client.post("/v1/chat/completions", `{"messages":[{"role":"user","content":"Hi"}]}`), 200, &c)
		if c.Model != "gpt-chat" || *c.Choices[0].Message.Content != "Hello from chat" {
			t.Fatalf("openai = %+v", c)
		}
		lines := readNDJSON(t, client.post("/api/chat", `{"model":"gpt-chat","messages":[{"role":"user","content":"Hi"}]}`))
		if lines[len(lines)-1]["done"] != true {
			t.Fatalf("ollama = %v", lines)
		}
		if got := readAll(t, client.post("/v1/messages", `{"model":"claude-test-5.5","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"Hi"}]}`)); got != messagesText("Hello from messages", 13, 5) {
			t.Fatalf("messages = %s", got)
		}
		if resp := client.send(request{method: "GET", path: "/v1/models", noAuth: true}); resp.StatusCode != 401 {
			t.Fatalf("unauthenticated /v1/models = %d", resp.StatusCode)
		}
		reqs := up.upstreamRequests()
		if len(reqs) != 3 {
			t.Fatalf("upstream requests = %d", len(reqs))
		}
		for _, r := range reqs {
			if ua := r.Header.Get("User-Agent"); ua != "copilot-model-bridge/"+smokeVersion {
				t.Errorf("User-Agent = %q", ua)
			}
		}
	})

	t.Run("admin API", func(t *testing.T) {
		req, _ := http.NewRequest("GET", "http://127.0.0.1:"+adminPort+"/admin/v1/requests", nil)
		req.Header.Set("Authorization", "Bearer admin-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Requests []struct {
				API, Model string
			} `json:"requests"`
		}
		decode(t, resp, 200, &body)
		if len(body.Requests) < 3 {
			t.Fatalf("admin requests = %+v", body)
		}
	})

	t.Run("port in use", func(t *testing.T) {
		second := start(t, bin, vars)
		if code := second.exitCode(t, 15*time.Second); code != 3 {
			t.Fatalf("exit code %d, want 3\n%s", code, second.logs.String())
		}
	})

	t.Run("removed --mode flag", func(t *testing.T) {
		p := start(t, bin, []string{"PORT=" + freePort(t), "GITHUB_TOKEN=x"}, "--mode", "openai")
		if code := p.exitCode(t, 15*time.Second); code == 0 {
			t.Fatal("--mode was accepted")
		}
	})

	t.Run("graceful shutdown", func(t *testing.T) {
		if err := srv.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if code := srv.exitCode(t, 15*time.Second); code != 0 {
			t.Fatalf("exit code %d after SIGTERM", code)
		}
		var started, stopped bool
		for _, line := range strings.Split(strings.TrimSpace(srv.logs.String()), "\n") {
			var entry map[string]any
			if err := json.Unmarshal([]byte(line), &entry); err != nil {
				t.Fatalf("log line is not JSON: %q", line)
			}
			started = started || entry["msg"] == "server starting"
			stopped = stopped || entry["msg"] == "server stopped"
		}
		if !started || !stopped {
			t.Fatalf("lifecycle not logged:\n%s", srv.logs.String())
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "GET", url+"/healthz", nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
			t.Fatalf("server still answers after shutdown: %d", resp.StatusCode)
		}
	})
}
