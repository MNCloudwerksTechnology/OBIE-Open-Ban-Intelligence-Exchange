// Command vulnwatch scans what OBIE released, not what the repository holds
// now, for vulnerabilities found since (ADR 0053):
//
//	go run ./packaging/vulnwatch scan [-issues]
//	go run ./packaging/vulnwatch assess -id GO-2026-1234 -versions 0.1.0 -status not_affected ...
//	go run ./packaging/vulnwatch check
//	go run ./packaging/vulnwatch schedule
//
// scan downloads the archives and the image of every release of a supported
// version (SECURITY.md), scans the programs with govulncheck and the image,
// its base included, with osv-scanner, and compares the findings with the
// recorded assessments (security/assessments.openvex.json). It exits with 1
// if a finding has no assessment, and with 2 if it could not scan everything.
// With -issues it opens an issue for each such finding, also if a part of the
// scan failed.
//
// assess records an assessment. check validates the assessments and the
// advisories in security/advisories. schedule fails if the scheduled scan stopped
// running.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"time"
)

const (
	exitUnassessed = 1
	exitFailed     = 2

	githubAPI  = "https://api.github.com"
	githubRepo = "MNCloudwerksTechnology/OBIE-Open-Ban-Intelligence-Exchange"
	image      = "ghcr.io/mncloudwerkstechnology/obie"

	assessmentsFile = "security/assessments.openvex.json"
	advisoriesDir   = "security/advisories"
)

// errUnassessed says that the scan worked and found something new.
var errUnassessed = errors.New("findings without an assessment")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// run runs vulnwatch with args and returns the exit code.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	commands := map[string]func(context.Context, []string, io.Writer, io.Writer) error{
		"scan": runScan, "assess": runAssess, "check": runCheck, "schedule": runSchedule,
	}
	if len(args) == 0 || commands[args[0]] == nil {
		_, _ = fmt.Fprintln(stderr, "usage: vulnwatch scan|assess|check|schedule [flags]")
		return exitFailed
	}
	err := commands[args[0]](ctx, args[1:], stdout, stderr)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errUnassessed):
		_, _ = fmt.Fprintln(stderr, "vulnwatch:", err)
		return exitUnassessed
	case errors.Is(err, flag.ErrHelp):
		return 0
	default:
		_, _ = fmt.Fprintln(stderr, "vulnwatch:", err)
		return exitFailed
	}
}

// parse parses the flags of a subcommand that takes no arguments.
func parse(flags *flag.FlagSet, args []string, stderr io.Writer) error {
	flags.SetOutput(stderr)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	return nil
}

// forgeFlags adds the flags that name a repository on a forge. The token
// comes from the environment variable TOKEN and is optional for reading.
func forgeFlags(flags *flag.FlagSet) *forge {
	f := &forge{token: os.Getenv("TOKEN")}
	flags.StringVar(&f.api, "api", githubAPI, "the forge's API `URL`")
	flags.StringVar(&f.repo, "repo", githubRepo, "the `repository` (owner/name)")
	return f
}

func runScan(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("scan", flag.ContinueOnError)
	f := forgeFlags(flags)
	s := scanner{stderr: stderr}
	flags.StringVar(&s.image, "image", image, "the released `image`, without a tag")
	flags.StringVar(&s.govulncheck, "govulncheck", "govulncheck", "the govulncheck `program`")
	flags.StringVar(&s.db, "govulncheck-db", "", "the vulnerability database `URL` for govulncheck (default its own)")
	flags.StringVar(&s.osvScanner, "osv-scanner", "osv-scanner", "the osv-scanner `program`")
	flags.StringVar(&s.crane, "crane", "crane", "the crane `program`")
	policy := flags.String("policy", "SECURITY.md", "the `file` whose table names the supported versions")
	assessments := flags.String("assessments", assessmentsFile, "the `file` with the recorded assessments (OpenVEX)")
	issues := flags.Bool("issues", false, "open an issue for each finding without an assessment (needs TOKEN)")
	author := flags.String("issue-author", "github-actions[bot]", "the `user` TOKEN belongs to; issues of others are ignored")
	assignee := flags.String("assignee", "", "assign the issues to this `user`")
	summary := flags.String("summary", os.Getenv("GITHUB_STEP_SUMMARY"), "append the report to this `file` too")
	if err := parse(flags, args, stderr); err != nil {
		return err
	}

	// The scanners are programs of others; they need no token.
	if err := os.Unsetenv("TOKEN"); err != nil {
		return err
	}
	supported, err := supportedLines(*policy)
	if err != nil {
		return err
	}
	known, err := readAssessments(*assessments)
	if err != nil {
		return err
	}
	releases, err := f.supportedReleases(ctx, supported)
	if err != nil {
		return err
	}
	var found []finding
	var failed []error
	for _, r := range releases {
		here, err := s.scanRelease(ctx, f, r)
		if err != nil {
			failed = append(failed, fmt.Errorf("release %s: %w", r.version(), err))
		}
		found = append(found, here...)
	}
	found = merge(found)
	open := known.unassessed(found)

	text := report(supported, releases, found, known, errors.Join(failed...))
	if _, err := io.WriteString(stdout, text); err != nil {
		return err
	}
	if *summary != "" {
		if err := appendFile(*summary, text); err != nil {
			return err
		}
	}
	if *issues {
		if err := f.syncIssues(ctx, open, *author, *assignee, stdout); err != nil {
			return err
		}
	}
	if err := errors.Join(failed...); err != nil {
		return err
	}
	if len(open) > 0 {
		return fmt.Errorf("%w: %d", errUnassessed, len(open))
	}
	return nil
}

func runAssess(_ context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("assess", flag.ContinueOnError)
	file := flags.String("assessments", assessmentsFile, "the `file` with the recorded assessments (OpenVEX)")
	id := flags.String("id", "", "the vulnerability's `ID`, as the scan names it")
	aliases := flags.String("aliases", "", "its other `names`, separated by commas; needed if it stands for several CVEs")
	versions := flags.String("versions", "", "the released `versions` the assessment is about, separated by commas")
	status := flags.String("status", "", "not_affected, affected or fixed")
	justification := flags.String("justification", "", "for not_affected: "+strings.Join(justifications, ", "))
	reason := flags.String("reason", "", "for not_affected: why, in one or two sentences")
	action := flags.String("action", "", "for affected: what operators should do, such as the version to upgrade to")
	if err := parse(flags, args, stderr); err != nil {
		return err
	}
	known, err := readAssessments(*file)
	if err != nil {
		return err
	}
	s := statement{
		Vulnerability: vulnerability{Name: *id},
		Status:        *status, Justification: *justification, ImpactStatement: *reason, ActionStatement: *action,
	}
	for _, name := range strings.Split(*aliases, ",") {
		if name = strings.TrimSpace(name); name != "" && name != *id && !slices.Contains(s.Vulnerability.Aliases, name) {
			s.Vulnerability.Aliases = append(s.Vulnerability.Aliases, name)
		}
	}
	for _, v := range strings.Split(*versions, ",") {
		s.Products = append(s.Products, product{ID: productID(strings.TrimSpace(v))})
	}
	if err := known.record(s, time.Now()); err != nil {
		return err
	}
	if err := known.write(*file); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "recorded %s as %s for %s in %s\n", *id, *status, *versions, *file)
	return err
}

func runCheck(_ context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	file := flags.String("assessments", assessmentsFile, "the `file` with the recorded assessments (OpenVEX)")
	dir := flags.String("advisories", advisoriesDir, "the `directory` of the published advisories (OSV)")
	if err := parse(flags, args, stderr); err != nil {
		return err
	}
	known, err := readAssessments(*file)
	if err != nil {
		return err
	}
	n, err := checkAdvisories(*dir)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%d assessments, %d advisories\n", len(known.Statements), n)
	return err
}

func runSchedule(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("schedule", flag.ContinueOnError)
	f := forgeFlags(flags)
	workflow := flags.String("workflow", "vulnerability-watch.yml", "the `file` name of the scheduled workflow")
	maxAge := flags.Duration("max-age", 36*time.Hour, "how old the last scheduled run may be")
	if err := parse(flags, args, stderr); err != nil {
		return err
	}
	state, err := f.checkSchedule(ctx, *workflow, *maxAge, time.Now())
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, "vulnwatch:", state)
	return err
}

func appendFile(path, text string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) // #nosec G304 G703 -- named by the caller.
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	return errors.Join(err, f.Close())
}
