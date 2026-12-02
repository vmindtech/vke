// Command migrate-legacy brings clusters created by older VKE builds to the storage rules new clusters
// follow. It reports by default and writes only with -apply.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/vmindtech/vke/config"
	"github.com/vmindtech/vke/internal/repository"
	"github.com/vmindtech/vke/internal/service"
	"github.com/vmindtech/vke/pkg/mysqldb"
)

const usage = `Usage: migrate-legacy [flags]

Reads the same configuration as the API and the worker (golang_env, config-<env>.json or environment).
Without -apply nothing is written.

  -apply
        write the changes; without it the command only reports what it would do
  -cluster UUID
        limit the run to this cluster; repeat for more (default: all clusters)
  -public-key UUID=RECIPIENT
        register an age recipient ("age1...") as the kubeconfig public key of a cluster that has none,
        and encrypt its stored kubeconfig to it; repeat for more
  -public-keys-file PATH
        the same, one "UUID=RECIPIENT" (or "UUID RECIPIENT") per line; lines starting with # are ignored
`

type repeated []string

func (r *repeated) String() string     { return strings.Join(*r, ",") }
func (r *repeated) Set(v string) error { *r = append(*r, v); return nil }

type options struct {
	apply      bool
	clusters   []string
	publicKeys map[string]string
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	opts, err := parseArgs(args, os.Open)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, usage)
			return 0
		}
		fmt.Fprintf(stderr, "migrate-legacy: %v\n\n%s", err, usage)
		return 2
	}

	cfg := config.NewConfigureManager()
	mysqlInstance, err := mysqldb.InitMysqlDB(cfg.GetMysqlDBConfig().URL)
	if err != nil {
		fmt.Fprintf(stderr, "migrate-legacy: connect to MySQL: %v\n", err)
		return 1
	}
	defer mysqlInstance.Close()

	results, err := service.MigrateLegacyClusters(context.Background(), repository.NewLegacyRepository(mysqlInstance), service.LegacyMigrationOptions{
		Apply:        opts.apply,
		ClusterUUIDs: opts.clusters,
		PublicKeys:   opts.publicKeys,
	})
	if err != nil {
		fmt.Fprintf(stderr, "migrate-legacy: %v\n", err)
		return 1
	}
	if failed := printReport(stdout, results, opts.apply); failed > 0 {
		return 1
	}
	return 0
}

// parseArgs reads the flags. open is os.Open; a parameter so the file flag can be tested.
func parseArgs(args []string, open func(string) (*os.File, error)) (options, error) {
	fs := flag.NewFlagSet("migrate-legacy", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var (
		apply    = fs.Bool("apply", false, "")
		clusters repeated
		keys     repeated
		keysFile = fs.String("public-keys-file", "", "")
	)
	fs.Var(&clusters, "cluster", "")
	fs.Var(&keys, "public-key", "")
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	if fs.NArg() > 0 {
		return options{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}

	opts := options{apply: *apply, publicKeys: map[string]string{}}
	for _, c := range clusters {
		if c = strings.TrimSpace(c); c != "" {
			opts.clusters = append(opts.clusters, c)
		}
	}
	for _, entry := range keys {
		if err := addPublicKey(opts.publicKeys, entry); err != nil {
			return options{}, fmt.Errorf("-public-key: %w", err)
		}
	}
	if *keysFile != "" {
		f, err := open(*keysFile)
		if err != nil {
			return options{}, fmt.Errorf("-public-keys-file: %w", err)
		}
		defer f.Close()
		if err := readPublicKeys(f, opts.publicKeys); err != nil {
			return options{}, fmt.Errorf("-public-keys-file: %w", err)
		}
	}
	return opts, nil
}

func readPublicKeys(r io.Reader, into map[string]string) error {
	scanner := bufio.NewScanner(r)
	for line := 1; scanner.Scan(); line++ {
		text := strings.TrimSpace(scanner.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		if err := addPublicKey(into, text); err != nil {
			return fmt.Errorf("line %d: %w", line, err)
		}
	}
	return scanner.Err()
}

// addPublicKey parses "UUID=RECIPIENT" or "UUID RECIPIENT". The recipient itself is validated later, by
// the same code that validates it on a create request.
func addPublicKey(into map[string]string, entry string) error {
	fields := strings.FieldsFunc(entry, func(r rune) bool { return r == '=' || r == ' ' || r == '\t' })
	if len(fields) != 2 {
		return errors.New(`expected "CLUSTER_UUID=RECIPIENT"`)
	}
	clusterUUID, recipient := fields[0], fields[1]
	if strings.HasPrefix(strings.ToUpper(recipient), "AGE-SECRET-KEY-") {
		// Never echo it, and never let it travel any further.
		return fmt.Errorf("the value for cluster %s is an age secret key; give the public key (\"age1...\") and keep the secret key with the cluster's owner", clusterUUID)
	}
	if previous, ok := into[clusterUUID]; ok && previous != recipient {
		return fmt.Errorf("cluster %s is given two different public keys", clusterUUID)
	}
	into[clusterUUID] = recipient
	return nil
}

// printReport writes one block per cluster and returns how many clusters failed.
func printReport(w io.Writer, results []service.LegacyClusterResult, apply bool) (failed int) {
	verb := "would"
	if apply {
		fmt.Fprintln(w, "VKE legacy cluster migration: applying changes")
		verb = "done"
	} else {
		fmt.Fprintln(w, "VKE legacy cluster migration: dry run, nothing is written (pass -apply to write)")
	}
	fmt.Fprintln(w)

	var changed, current, skipped int
	for _, r := range results {
		status := r.ClusterStatus
		if status == "" {
			status = "-"
		}
		fmt.Fprintf(w, "%s  %s\n", r.ClusterUUID, status)
		switch {
		case r.Err != nil:
			failed++
			fmt.Fprintf(w, "    FAILED, nothing changed: %v\n", r.Err)
		case r.Skipped != "":
			skipped++
			fmt.Fprintf(w, "    skipped: %s\n", r.Skipped)
		case len(r.Actions) == 0:
			current++
			fmt.Fprintln(w, "    nothing to do")
		default:
			changed++
			for _, action := range r.Actions {
				fmt.Fprintf(w, "    %s: %s\n", verb, action)
			}
		}
		for _, note := range r.Notes {
			fmt.Fprintf(w, "    note: %s\n", note)
		}
	}

	fmt.Fprintln(w)
	label := "to change"
	if apply {
		label = "changed"
	}
	fmt.Fprintf(w, "%d clusters: %d %s, %d with nothing to do, %d skipped, %d failed\n", len(results), changed, label, current, skipped, failed)
	return failed
}
