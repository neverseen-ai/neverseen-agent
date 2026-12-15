package proxy

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neverseen-ai/neverseen-agent/internal/detector"
	"github.com/neverseen-ai/neverseen-agent/internal/vault"
)

// TestE2ECodex is TestE2EClaudeCode for the Codex CLI: the same task and the same
// two halves, asserted on what left for the provider and on what Codex printed.
//
// Codex is the client that exercises what Claude Code does not. It speaks the
// Responses API, it asks for a WebSocket before falling back to HTTPS — which the
// agent must refuse, since it cannot read a frame — and, signed in with a ChatGPT
// account, it sends its body compressed as zstd.
//
// Codex reads no base-URL variable: the URL goes in as `-c openai_base_url=…`,
// which overrides ~/.codex/config.toml for this run alone.
//
// TODO: ChatGPT sign-in only. That account talks to chatgpt.com/backend-api/codex,
// which is why the tap points there; a Codex signed in with an API key talks to
// api.openai.com/v1 and would be refused there. The upgrade is to read auth_mode
// from ~/.codex/auth.json and pick the upstream, the day an API-key run is wanted.
//
// Skipped unless NEVERSEEN_E2E_CODEX is set: it spends the operator's quota and
// needs the CLI signed in. Run it with:
//
//	NEVERSEEN_E2E_CODEX=1 go test ./internal/proxy/ -run TestE2ECodex -v
func TestE2ECodex(t *testing.T) {
	if os.Getenv("NEVERSEEN_E2E_CODEX") == "" {
		t.Skip("NEVERSEEN_E2E_CODEX is unset: this test runs the Codex CLI against the real " +
			"provider and spends the operator's quota. Set it to run.")
	}
	if _, err := exec.LookPath("codex"); err != nil {
		t.Skipf("the codex CLI is not on PATH: %v", err)
	}

	tap := newUpstreamTap(t, "https://chatgpt.com/backend-api/codex")

	det := detector.New(detector.Config{Locales: []string{"fr", "gb", "us"}})
	v, err := vault.New(vault.NewMemory(), nil, vault.DefaultTTL)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(Config{Providers: []Provider{
		{Code: "codex", BaseURL: tap.URL()},
	}}, det, v)
	if err != nil {
		t.Fatal(err)
	}

	agent := httptest.NewServer(srv.Handler())
	defer agent.Close()

	// Eight minutes rather than Claude's five: the model takes close to three to
	// write this page, and a run cut at five was killed with the answer half
	// streamed — a failure about the clock, not the agent.
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()

	// A read-only sandbox in a directory of its own, and an ephemeral session, so
	// nothing the run does touches the repository or Codex's own history. The last
	// message goes to a file: stdout carries Codex's progress lines as well.
	dir := t.TempDir()
	last := filepath.Join(t.TempDir(), "last-message.txt")
	cmd := exec.CommandContext(ctx, "codex", "exec",
		"--ephemeral", "--skip-git-repo-check", "--sandbox", "read-only",
		"--cd", dir, "--output-last-message", last,
		"-c", `openai_base_url="`+agent.URL+`/codex"`,
		e2ePrompt(det))

	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	if err := cmd.Run(); err != nil {
		t.Fatalf("the codex session failed: %v\nstderr:\n%s", err, tail(stderr.String(), 4000))
	}
	raw, err := os.ReadFile(last)
	if err != nil {
		t.Fatalf("codex wrote no last message: %v\nstderr:\n%s", err, tail(stderr.String(), 4000))
	}
	answer := string(raw)

	// Written before the assertions, so a failure leaves the evidence behind
	// rather than only a message about it.
	page := saveE2EPage(t, "codex-session.html", answer)

	restored := assertE2EExchange(t, tap.bodies(), answer)

	t.Logf("%d requests reached the provider; %d/6 sampled values came back restored: %s",
		len(tap.bodies()), len(restored), strings.Join(restored, ", "))
	t.Logf("the page the session produced is at %s", page)
}

// tail is the end of s: Codex echoes the whole prompt on stderr before it works,
// so the line that says what went wrong is at the bottom.
func tail(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return "… truncated\n" + s[len(s)-limit:]
}
