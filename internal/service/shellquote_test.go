package service

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vmindtech/vke/internal/testutil"
)

func TestShellQuote(t *testing.T) {
	for _, tt := range []struct{ name, in, want string }{
		// Ordinary values are left exactly as they are.
		{"empty", "", ""},
		{"name", "demo-cluster_01", "demo-cluster_01"},
		{"uuid", "0b6f7c1e-3d2a-4f5b-8c9d-1e2f3a4b5c6d", "0b6f7c1e-3d2a-4f5b-8c9d-1e2f3a4b5c6d"},
		{"rke2 version", "v1.30.4+rke2r1", "v1.30.4+rke2r1"},
		{"url", "https://vke.example.com/api/v1", "https://vke.example.com/api/v1"},
		{"labels", "nodegroup-name=wg-1,env=prod", "nodegroup-name=wg-1,env=prod"},
		{"taint", "dedicated=gpu:NoSchedule", "dedicated=gpu:NoSchedule"},
		{"email-like", "team@example.com", "team@example.com"},

		// Anything the shell could interpret is wrapped in single quotes.
		{"space", "a b", `'a b'`},
		{"command separator", "x; reboot", `'x; reboot'`},
		{"command substitution", "$(id)", `'$(id)'`},
		{"backticks", "`id`", "'`id`'"},
		{"variable", "$HOME", `'$HOME'`},
		{"pipe", "a|b", `'a|b'`},
		{"redirect", "a>b", `'a>b'`},
		{"background", "a&b", `'a&b'`},
		{"glob", "*", `'*'`},
		{"tilde", "~root", `'~root'`},
		{"comment", "#x", `'#x'`},
		{"double quote", `a"b`, `'a"b'`},
		{"backslash", `a\b`, `'a\b'`},
		{"newline", "a\nb", "'a\nb'"},
		{"tab", "a\tb", "'a\tb'"},
		{"single quote", "it's", `'it'\''s'`},
		{"only single quotes", "''", `''\'''\'''`},
		{"non-ASCII", "küme", `'küme'`},

		// A NUL byte cannot be part of a shell word.
		{"NUL in a safe value", "a\x00b", "ab"},
		{"NUL in an unsafe value", "a\x00 b", `'a b'`},
		{"only NUL", "\x00", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, shellQuote(tt.in))
		})
	}
}

func TestShellQuoteValues_QuotesEveryValueAndLeavesTheInputAlone(t *testing.T) {
	in := map[string]string{"safe": "demo", "unsafe": "x; reboot", "empty": ""}
	got := shellQuoteValues(in)
	assert.Equal(t, map[string]string{"safe": "demo", "unsafe": `'x; reboot'`, "empty": ""}, got)
	assert.Equal(t, "x; reboot", in["unsafe"])
}

// hostileValues are strings that do something other than arrive as data when a shell reads them unquoted.
var hostileValues = []string{
	"plain",
	"two words",
	"x; echo injected",
	"x && echo injected",
	"x | cat",
	"$(echo injected)",
	"`echo injected`",
	"${HOME}",
	"it's",
	`say "hi"`,
	`back\slash`,
	"line one\nline two",
	"tab\there",
	"*",
	"~",
	"a > /dev/null",
	"x #comment",
	"!history",
	"'; echo injected; '",
	`'\''`,
	"küme-ğüşıöç",
}

func requireBash(t *testing.T) string {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	return bash
}

// The quoting is checked against the shell itself: bash has to hand each value back unchanged, as one
// argument, whatever the value contains.
func TestShellQuote_BashReadsTheValueBackUnchanged(t *testing.T) {
	bash := requireBash(t)
	for _, value := range hostileValues {
		t.Run(value, func(t *testing.T) {
			script := "printf '%s\\0' --flag=" + shellQuote(value) + " end"
			cmd := exec.Command(bash, "-c", script)
			cmd.Dir = t.TempDir() // if quoting ever breaks, nothing is written into the repository
			out, err := cmd.Output()
			require.NoError(t, err)
			assert.Equal(t, []string{"--flag=" + value, "end", ""}, strings.Split(string(out), "\x00"))
		})
	}
}

func renderInitScript(t *testing.T, vkeAPIEndpoint, vkeAgentVersion string) string {
	t.Helper()
	testutil.ChdirRepoRoot(t)
	script, err := GenerateUserDataFromTemplate(vkeAPIEndpoint, vkeAgentVersion,
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	require.NoError(t, err)
	return script
}

// For the values a deployment has, quoting changes nothing: no quote appears in the script.
func TestGenerateUserDataFromTemplate_OrdinaryValuesRenderUnquoted(t *testing.T) {
	script := renderInitScript(t, "https://vke.example.com/api/v1", "1.3.6")

	assert.NotContains(t, script, "'")
	lines := strings.Split(script, "\n")
	assert.Equal(t, []string{
		"./vke-agent",
		"--vkeAPIEndpoint=https://vke.example.com/api/v1",
		"--bootstrapToken=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}, strings.Fields(lines[len(lines)-1]))
}

// The agent is downloaded and then run as root, so the download has to verify the server's certificate
// (no -k / --insecure) and has to fail on an HTTP error instead of saving the error page (-f).
func TestGenerateUserDataFromTemplate_AgentDownloadVerifiesTLS(t *testing.T) {
	script := renderInitScript(t, "https://vke.example.com/api/v1", "1.3.6")

	var download string
	for _, line := range strings.Split(script, "\n") {
		if strings.HasPrefix(line, "curl ") {
			require.Empty(t, download, "one download is expected")
			download = line
		}
	}
	assert.Equal(t, "curl -fLO https://github.com/vmindtech/vke-agent/releases/download/v1.3.6/vke-agent_v1.3.6_linux_amd64.tar.gz", download)
	for _, flag := range strings.Fields(download) {
		assert.NotEqual(t, "-k", flag)
		assert.NotEqual(t, "--insecure", flag)
	}
}

// The init script runs as root on the new node. Nothing from an API request is written into it any more:
// a cluster name, version, label or taint reaches the node as JSON over HTTPS. The two values that are
// written, besides the token, come from VKE's own configuration, and they are quoted all the same.
//
// The whole script is given to bash with every command replaced by a function that records its
// arguments, and both values carry a command that would create a marker file.
func TestGenerateUserDataFromTemplate_ValuesCannotRunCommands(t *testing.T) {
	bash := requireBash(t)
	marker := filepath.Join(t.TempDir(), "injected")
	const token = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	for _, tt := range []struct{ name, attack string }{
		{"command separator", "x; touch " + marker},
		{"and list", "x && touch " + marker},
		{"new line", "x\ntouch " + marker},
		{"command substitution", "$(touch " + marker + ")"},
		{"backticks", "`touch " + marker + "`"},
		{"closing a quote", "x' ; touch " + marker + " ; '"},
		{"pipe", "x | touch " + marker},
		{"extra flag", "x --bootstrapToken=attacker"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			attack := tt.attack
			script := renderInitScript(t, attack, attack)
			body, isScript := strings.CutPrefix(script, "#!/bin/bash\n")
			require.True(t, isScript)
			require.Equal(t, 1, strings.Count(body, "./vke-agent "))

			harness := `record() { printf '%s\0' "$@"; printf '\036'; }
curl() { record curl "$@"; }
systemctl() { record systemctl "$@"; }
tar() { record tar "$@"; }
chmod() { record chmod "$@"; }
vke_agent() { record vke-agent "$@"; }
` + strings.Replace(body, "./vke-agent ", "vke_agent ", 1)
			var stdout, stderr bytes.Buffer
			cmd := exec.Command(bash, "-c", harness)
			// If quoting ever breaks, the injected commands run here and not in the repository.
			cmd.Dir = t.TempDir()
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			require.NoError(t, cmd.Run(), stderr.String())

			_, err := os.Stat(marker)
			require.True(t, os.IsNotExist(err), "the value ran as a command")

			var commands [][]string
			for _, recorded := range strings.Split(strings.TrimSuffix(stdout.String(), "\x1e"), "\x1e") {
				commands = append(commands, strings.Split(strings.TrimSuffix(recorded, "\x00"), "\x00"))
			}
			// Every value is one argument of the command it was written for, and nothing else ran.
			assert.Equal(t, [][]string{
				{"curl", "-fLO", "https://github.com/vmindtech/vke-agent/releases/download/v" + attack + "/vke-agent_v" + attack + "_linux_amd64.tar.gz"},
				{"systemctl", "stop", "ufw"},
				{"systemctl", "disable", "ufw"},
				{"tar", "-xvf", "vke-agent_v" + attack + "_linux_amd64.tar.gz"},
				{"chmod", "+x", "vke-agent"},
				{"vke-agent", "--vkeAPIEndpoint=" + attack, "--bootstrapToken=" + token},
			}, commands)
		})
	}
}
