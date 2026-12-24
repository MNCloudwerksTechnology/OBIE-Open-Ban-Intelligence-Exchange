package main

import (
	"fmt"
	"slices"
	"strings"
)

// report writes the result of a scan as Markdown. failed says what could not
// be scanned, nil if nothing.
func report(supported []string, releases []release, found []finding, known *assessments, failed error) string {
	var b strings.Builder
	b.WriteString("## Vulnerability scan of the released versions\n\n")
	lines := strings.Join(supported, ".x, ") + ".x"
	if len(releases) == 0 {
		fmt.Fprintf(&b, "Nothing scanned: no release of a supported version (%s) is published.\n", lines)
		return b.String()
	}
	var versions []string
	for _, r := range releases {
		versions = append(versions, r.version())
	}
	fmt.Fprintf(&b, "Supported: %s. Scanned, archives and image for %s: %s.\n\n", lines, strings.Join(platforms, " and "), strings.Join(versions, ", "))
	if failed != nil {
		fmt.Fprintf(&b, "**Incomplete:** a part could not be scanned.\n\n```text\n%v\n```\n\n", failed)
	}
	if len(found) == 0 && failed != nil {
		b.WriteString("Nothing found in the rest.\n")
		return b.String()
	}
	if len(found) == 0 {
		b.WriteString("No known vulnerability.\n")
		return b.String()
	}
	b.WriteString("| Vulnerability | Version | Assessment | Components |\n|---|---|---|---|\n")
	for _, f := range found {
		for _, v := range f.versions() {
			assessment := "**none yet**"
			if s := known.of(f, v); s != nil {
				assessment = s.Status
				if s.Status == fixed {
					assessment = "**recorded as fixed, but found**"
				}
			}
			var components []string
			for _, p := range f.where {
				if p.version == v && !slices.Contains(components, "`"+p.component+"`") {
					components = append(components, "`"+p.component+"`")
				}
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", f.id, v, assessment, strings.Join(components, ", "))
		}
	}
	return b.String()
}

// issueTitle is the title of the issue about a finding. It is how a later
// scan finds the issue again.
func issueTitle(f finding) string {
	return "Vulnerability scan: assess " + f.id + " in released versions"
}

// issueText tells the maintainer what was found where and what to do. It
// holds only what the public databases say about public files.
func issueText(f finding) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The scheduled scan of the released files found [%s](https://osv.dev/vulnerability/%s), which has no assessment yet.\n\n", f.id, f.id)
	aliases := ""
	if others := slices.DeleteFunc(slices.Clone(f.names), func(n string) bool { return n == f.id }); len(others) > 0 {
		fmt.Fprintf(&b, "Also known as: %s.\n\n", strings.Join(others, ", "))
		aliases = " -aliases " + strings.Join(others, ",")
	}
	b.WriteString("| Version | File | Component | Fixed in |\n|---|---|---|---|\n")
	for _, p := range f.where {
		fixedIn := p.fixed
		if fixedIn == "" {
			fixedIn = "see the link"
		}
		fmt.Fprintf(&b, "| %s | %s | `%s` | %s |\n", p.version, p.artifact, p.component, fixedIn)
	}
	fmt.Fprintf(&b, `
Whether a released version is affected is not decided yet. Record the assessment through a pull request to develop:

`+"```sh"+`
go run ./packaging/vulnwatch assess -id %[1]s%[4]s -versions %[2]s -status not_affected -justification vulnerable_code_not_in_execute_path -reason "..."
go run ./packaging/vulnwatch assess -id %[1]s%[4]s -versions %[2]s -status affected -action "Upgrade to ..."
`+"```"+`

The procedure is in [security/README.md](https://github.com/%[3]s/blob/develop/security/README.md#vulnerabilities-in-released-versions). Do not write here how a version can be attacked; use a private advisory for that. The scan fails until the assessment is on develop; then close this issue.
`, f.id, strings.Join(f.versions(), ","), githubRepo, aliases)
	return b.String()
}
