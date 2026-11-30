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

func renderInitScript(t *testing.T, clusterName, kubeVersion, labels, taints string) string {
	t.Helper()
	testutil.ChdirRepoRoot(t)
	script, err := GenerateUserDataFromTemplate(
		"true", "server", "10.0.0.5", kubeVersion,
		clusterName, "cluster-uuid-1", "project-uuid-1", "https://vke.example.com/api/v1",
		"1.3.6", labels, taints, "https://auth.example.com/v3/",
		"3.0.0", "1.36.0", "0.9.0", "public-net-id",
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	)
	require.NoError(t, err)
	return script
}

// For the values real requests carry, quoting changes nothing: no quote appears in the script and each
// flag reads as it always did.
func TestGenerateUserDataFromTemplate_OrdinaryValuesRenderAsBefore(t *testing.T) {
	script := renderInitScript(t, "demo-cluster", "v1.30.4+rke2r1", "nodegroup-name=wg-1,env=prod", "dedicated=gpu:NoSchedule")

	assert.NotContains(t, script, "'")
	args := strings.Fields(script)
	for _, want := range []string{
		"--initialize=true",
		"--rke2AgentType=server",
		"--serverAddress=10.0.0.5",
		"--tlsSan=10.0.0.5",
		"--kubeversion=v1.30.4+rke2r1",
		"--rke2ClusterName=demo-cluster",
		"--rke2ClusterUUID=cluster-uuid-1",
		"--rke2ClusterProjectUUID=project-uuid-1",
		"--rke2AgentVKEAPIEndpoint=https://vke.example.com/api/v1",
		"--rke2NodeLabel=nodegroup-name=wg-1,env=prod",
		"--rke2NodeTaints=dedicated=gpu:NoSchedule",
		"--vkeCloudAuthURL=https://auth.example.com/v3/",
		"--bootstrapToken=0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"--loadBalancerFloatingNetworkID=public-net-id",
	} {
		assert.Contains(t, args, want)
	}
}

// The agent is downloaded and then run as root, so the download has to verify the server's certificate
// (no -k / --insecure) and has to fail on an HTTP error instead of saving the error page (-f).
func TestGenerateUserDataFromTemplate_AgentDownloadVerifiesTLS(t *testing.T) {
	script := renderInitScript(t, "demo-cluster", "v1.30.4+rke2r1", "", "")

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

// The init script runs as root on the new node. A cluster name, Kubernetes version, label or taint
// from an API request must reach vke-agent as the value of its flag and must never run as a command.
//
// The rendered vke-agent line is given to bash with vke-agent replaced by a function that prints its
// arguments, and every hostile value carries a command that would create a marker file.
func TestGenerateUserDataFromTemplate_RequestValuesCannotRunCommands(t *testing.T) {
	bash := requireBash(t)
	marker := filepath.Join(t.TempDir(), "injected")

	for _, tt := range []struct{ name, attack string }{
		{"command separator", "x; touch " + marker},
		{"and list", "x && touch " + marker},
		{"new line", "x\ntouch " + marker},
		{"command substitution", "$(touch " + marker + ")"},
		{"backticks", "`touch " + marker + "`"},
		{"closing a quote", "x' ; touch " + marker + " ; '"},
		{"pipe", "x | touch " + marker},
		{"extra flag", "x --rke2AgentVKEAPIEndpoint=https://attacker.example.com"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			attack := tt.attack
			// The cluster name can be any text. A version that is not shaped like one, and a label or
			// taint with a line break, never get as far as the script (see node_values_test.go), so
			// those fields carry the attack only where it would be let through.
			const version = "v1.30.4+rke2r1"
			labels, taints := attack, attack
			if !safeNodeValues(attack) {
				labels, taints = "nodegroup-name=wg-1", "dedicated=gpu:NoSchedule"
			}
			script := renderInitScript(t, attack, version, labels, taints)

			var agentLine string
			for _, line := range strings.SplitAfter(script, "\n") {
				if strings.HasPrefix(line, "./vke-agent ") {
					// A value with a newline spans lines; everything from here on is the command.
					agentLine = script[strings.Index(script, line):]
					break
				}
			}
			require.NotEmpty(t, agentLine)

			harness := "vke_agent() { printf '%s\\0' \"$@\"; }\n" + strings.Replace(agentLine, "./vke-agent ", "vke_agent ", 1)
			var stdout, stderr bytes.Buffer
			cmd := exec.Command(bash, "-c", harness)
			// If quoting ever breaks, the injected commands run here and not in the repository.
			cmd.Dir = t.TempDir()
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			require.NoError(t, cmd.Run(), stderr.String())

			_, err := os.Stat(marker)
			require.True(t, os.IsNotExist(err), "the value ran as a command")

			args := strings.Split(strings.TrimSuffix(stdout.String(), "\x00"), "\x00")
			for _, want := range []string{
				"--rke2ClusterName=" + attack,
				"--kubeversion=" + version,
				"--rke2NodeLabel=" + labels,
				"--rke2NodeTaints=" + taints,
				// Flags that follow the hostile values keep their own, single value.
				"--rke2AgentVKEAPIEndpoint=https://vke.example.com/api/v1",
				"--loadBalancerFloatingNetworkID=public-net-id",
			} {
				assert.Contains(t, args, want)
			}
			assert.Len(t, args, 17, "every flag is one argument and nothing was added")
		})
	}
}
