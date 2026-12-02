package main

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vmindtech/vke/internal/service"
)

func noFile(string) (*os.File, error) { return nil, errors.New("no file expected") }

func TestParseArgs(t *testing.T) {
	t.Run("defaults to a dry run over all clusters", func(t *testing.T) {
		opts, err := parseArgs(nil, noFile)
		require.NoError(t, err)
		assert.False(t, opts.apply)
		assert.Empty(t, opts.clusters)
		assert.Empty(t, opts.publicKeys)
	})

	t.Run("flags", func(t *testing.T) {
		opts, err := parseArgs([]string{
			"-apply", "-cluster", "cid-1", "-cluster", " cid-2 ",
			"-public-key", "cid-1=age1first", "-public-key", "cid-2 age1second",
		}, noFile)
		require.NoError(t, err)
		assert.True(t, opts.apply)
		assert.Equal(t, []string{"cid-1", "cid-2"}, opts.clusters)
		assert.Equal(t, map[string]string{"cid-1": "age1first", "cid-2": "age1second"}, opts.publicKeys)
	})

	t.Run("public keys file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "keys.txt")
		require.NoError(t, os.WriteFile(path, []byte("# owner list\n\ncid-1=age1first\n  cid-2\tage1second  \n"), 0o600))
		opts, err := parseArgs([]string{"-public-keys-file", path, "-public-key", "cid-3=age1third"}, os.Open)
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"cid-1": "age1first", "cid-2": "age1second", "cid-3": "age1third"}, opts.publicKeys)
	})

	t.Run("help", func(t *testing.T) {
		_, err := parseArgs([]string{"-h"}, noFile)
		require.ErrorIs(t, err, flag.ErrHelp)
	})

	for name, args := range map[string][]string{
		"unknown flag":             {"-force"},
		"stray argument":           {"cid-1"},
		"public key without uuid":  {"-public-key", "age1only"},
		"public key with too much": {"-public-key", "cid-1=age1a=age1b"},
		"two keys for one cluster": {"-public-key", "cid-1=age1a", "-public-key", "cid-1=age1b"},
		"missing file":             {"-public-keys-file", filepath.Join(t.TempDir(), "absent")},
	} {
		t.Run("rejects "+name, func(t *testing.T) {
			_, err := parseArgs(args, os.Open)
			require.Error(t, err)
		})
	}

	t.Run("file errors name the line", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "keys.txt")
		require.NoError(t, os.WriteFile(path, []byte("cid-1=age1first\nbroken\n"), 0o600))
		_, err := parseArgs([]string{"-public-keys-file", path}, os.Open)
		require.ErrorContains(t, err, "line 2")
	})
}

// A secret key pasted by mistake stops here: it is not stored, not passed on, and not printed.
func TestParseArgs_RefusesAnAgeSecretKey(t *testing.T) {
	const secret = "AGE-SECRET-KEY-1QQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQQ"
	for _, entry := range []string{"cid-1=" + secret, "cid-1 " + strings.ToLower(secret)} {
		_, err := parseArgs([]string{"-public-key", entry}, noFile)
		require.Error(t, err)
		assert.NotContains(t, strings.ToUpper(err.Error()), "AGE-SECRET-KEY-1Q")
		assert.Contains(t, err.Error(), "cid-1")
	}
}

func TestRun_UsageErrorsDoNotTouchTheDatabase(t *testing.T) {
	var stdout, stderr bytes.Buffer
	// returns before any configuration is read or connection is opened
	assert.Equal(t, 2, run([]string{"-public-key", "nonsense"}, &stdout, &stderr))
	assert.Contains(t, stderr.String(), "Usage: migrate-legacy")
	assert.Empty(t, stdout.String())

	stdout.Reset()
	stderr.Reset()
	assert.Equal(t, 0, run([]string{"-h"}, &stdout, &stderr))
	assert.Contains(t, stdout.String(), "-apply")
}

func TestPrintReport(t *testing.T) {
	results := []service.LegacyClusterResult{
		{ClusterUUID: "cid-1", ClusterStatus: "Active", Actions: []string{service.LegacyActionSealRegisterToken, service.LegacyActionSealKubeconfig}, Notes: []string{"kubeconfig stays readable"}},
		{ClusterUUID: "cid-2", ClusterStatus: "Active"},
		{ClusterUUID: "cid-3", ClusterStatus: "Creating", Skipped: "a job is running"},
		{ClusterUUID: "cid-4", Err: errors.New("row changed since it was read")},
	}

	t.Run("dry run", func(t *testing.T) {
		var out bytes.Buffer
		failed := printReport(&out, results, false)
		assert.Equal(t, 1, failed)
		text := out.String()
		assert.Contains(t, text, "dry run, nothing is written")
		assert.Contains(t, text, "cid-1  Active\n    would: seal RKE2 join token\n    would: seal kubeconfig with VKE's key\n    note: kubeconfig stays readable\n")
		assert.Contains(t, text, "cid-2  Active\n    nothing to do\n")
		assert.Contains(t, text, "cid-3  Creating\n    skipped: a job is running\n")
		assert.Contains(t, text, "cid-4  -\n    FAILED, nothing changed: row changed since it was read\n")
		assert.Contains(t, text, "4 clusters: 1 to change, 1 with nothing to do, 1 skipped, 1 failed\n")
	})

	t.Run("apply", func(t *testing.T) {
		var out bytes.Buffer
		printReport(&out, results, true)
		text := out.String()
		assert.Contains(t, text, "applying changes")
		assert.Contains(t, text, "    done: seal RKE2 join token\n")
		assert.Contains(t, text, "4 clusters: 1 changed, 1 with nothing to do, 1 skipped, 1 failed\n")
		assert.NotContains(t, text, "would:")
	})

	t.Run("no clusters", func(t *testing.T) {
		var out bytes.Buffer
		assert.Equal(t, 0, printReport(&out, nil, false))
		assert.Contains(t, out.String(), "0 clusters: 0 to change")
	})
}
