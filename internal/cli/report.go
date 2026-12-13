package cli

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/VersionLock/versionlock/internal/api"
)

// severities maps --fail-on to a threshold: 0 never fails, 1 fails on
// critical only, and 5 on any open finding, unknown severity included.
var severities = map[string]int{
	"none":     0,
	"critical": 1,
	"high":     2,
	"medium":   3,
	"low":      4,
	"any":      5,
	"unknown":  5,
}

// names of the thresholds, for messages.
var names = map[int]string{1: "critical", 2: "high", 3: "medium", 4: "low", 5: "any severity"}

// atOrAbove counts the open findings a threshold fails on.
func atOrAbove(f api.Findings, threshold int) int {
	n := 0
	for i, c := range []int{f.Critical, f.High, f.Medium, f.Low, f.Unknown} {
		if i < threshold {
			n += c
		}
	}
	return n
}

func counts(f api.Findings) string {
	return fmt.Sprintf("%d critical, %d high, %d medium, %d low, %d unknown", f.Critical, f.High, f.Medium, f.Low, f.Unknown)
}

// report prints a result for people.
func report(w io.Writer, r *api.Result) {
	line := fmt.Sprintf("versionlock: done: %s", plural(r.PackageCount, "package"))
	if r.UnknownVersions > 0 {
		line += fmt.Sprintf(", %d with a version that cannot be compared", r.UnknownVersions)
	}
	switch {
	case r.Superseded:
		line += "; a later snapshot was already applied, so this one changed nothing"
	case !r.Changed:
		line += "; unchanged since the last snapshot"
	}
	fmt.Fprintln(w, line)
	for _, f := range r.Files {
		fmt.Fprintf(w, "  %s: %s (%s)\n", f.Path, plural(f.Packages, "package"), f.Parser)
	}
	for _, u := range r.Unparsed {
		msg := u.Reason
		if u.Message != nil && *u.Message != "" {
			msg += ": " + *u.Message
		}
		fmt.Fprintf(w, "  %s: not parsed (%s)\n", u.Path, msg)
	}
	fmt.Fprintf(w, "versionlock: open findings: %s\n", counts(r.Findings))
	for _, f := range r.Top {
		fmt.Fprintf(w, "  %-8s %s  %s %s%s  %s\n", f.Severity, f.AdvisoryID, f.Name, strings.Join(f.Versions, ", "), fixed(f.FixedIn), f.Summary)
	}
	if total := atOrAbove(r.Findings, 5); total > len(r.Top) {
		fmt.Fprintf(w, "  and %d more on the site's page in VersionLock\n", total-len(r.Top))
	}
}

func fixed(in []string) string {
	if len(in) == 0 {
		return ", no fix yet"
	}
	return ", fixed in " + strings.Join(in, ", ")
}

// writeSummary appends a Markdown summary, such as a GitHub job summary.
func writeSummary(path, scope string, r *api.Result, threshold, over int) error {
	parts := []string{
		"### VersionLock",
		fmt.Sprintf("Scope `%s`: %s, open findings %s.", scope, plural(r.PackageCount, "package"), counts(r.Findings)),
	}
	if len(r.Top) > 0 {
		var b strings.Builder
		b.WriteString("| Severity | Advisory | Package | Fixed in | Summary |\n|---|---|---|---|---|")
		for _, f := range r.Top {
			advisory := cell(f.AdvisoryID)
			if strings.HasPrefix(f.URL, "https://") {
				advisory = "[" + advisory + "](" + strings.ReplaceAll(f.URL, ")", "%29") + ")"
			}
			fix := "no fix yet"
			if len(f.FixedIn) > 0 {
				fix = strings.Join(f.FixedIn, ", ")
			}
			fmt.Fprintf(&b, "\n| %s | %s | %s %s | %s | %s |", f.Severity, advisory, cell(f.Name), cell(strings.Join(f.Versions, ", ")), cell(fix), cell(f.Summary))
		}
		parts = append(parts, b.String())
	}
	if len(r.Unparsed) > 0 {
		var lines []string
		for _, u := range r.Unparsed {
			lines = append(lines, fmt.Sprintf("- Not parsed: `%s` (%s).", cell(u.Path), u.Reason))
		}
		parts = append(parts, strings.Join(lines, "\n"))
	}
	if threshold > 0 {
		if over > 0 {
			parts = append(parts, fmt.Sprintf("**Failed:** %s at %s or above.", plural(over, "open finding"), names[threshold]))
		} else {
			parts = append(parts, fmt.Sprintf("No open finding at %s or above.", names[threshold]))
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(strings.Join(parts, "\n\n") + "\n\n"); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// cell keeps text from breaking a Markdown table or adding markup.
func cell(s string) string {
	r := strings.NewReplacer("|", `\|`, "\n", " ", "\r", " ", "<", "&lt;", ">", "&gt;", "`", "'")
	return r.Replace(s)
}
