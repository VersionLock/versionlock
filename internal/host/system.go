package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// System is how the collectors reach the machine: files under a root, and
// commands. Tests replace both, so no test runs a package manager or reads
// the real /var. Ported from upkeep's ospkg machine.
type System struct {
	// Root is "" on a real machine, a directory of fixtures in tests.
	Root string
	// Run runs a command found by LookPath. Nil runs it for real.
	Run func(ctx context.Context, c Command) (Output, error)
	// Path is the PATH to look in before SearchPath; "" reads $PATH.
	Path string
}

// Command is one program to run. It gets a small fixed environment, never
// the CLI's own: that could hold the token.
type Command struct {
	Path    string // as LookPath found it, without Root
	Args    []string
	Timeout time.Duration
}

func (c Command) String() string { return strings.Join(append([]string{c.Path}, c.Args...), " ") }

// Output is what a command that ran to its end left behind. A non-zero exit
// code is not an error here.
type Output struct {
	Stdout, Stderr string
	Code           int
}

// SearchPath is where commands are looked for, after PATH. A service started
// by systemd or FreeBSD's rc may have neither /usr/local/sbin nor /usr/sbin.
var SearchPath = []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}

func (s *System) path(p string) string { return filepath.Join(s.Root, p) }

// dirs lists the directories commands are looked for in, absolute only: a
// relative PATH entry would run whatever sits in the working directory.
func (s *System) dirs() []string {
	p := s.Path
	if p == "" && s.Root == "" {
		p = os.Getenv("PATH")
	}
	seen := map[string]bool{}
	var out []string
	for _, d := range append(filepath.SplitList(p), SearchPath...) {
		if !filepath.IsAbs(d) || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

// LookPath finds an executable by name, and returns its path without Root.
func (s *System) LookPath(name string) (string, bool) {
	for _, dir := range s.dirs() {
		p := filepath.Join(dir, name)
		if s.executable(p) {
			return p, true
		}
	}
	return "", false
}

// executable reports whether p (without Root) is a regular executable file.
func (s *System) executable(p string) bool {
	st, err := os.Stat(s.path(p))
	return err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0
}

// real resolves symbolic links, so that /usr/bin/php and /usr/bin/php8.3,
// one file under two names, are probed once.
func (s *System) real(p string) string {
	r, err := filepath.EvalSymlinks(s.path(p))
	if err != nil {
		return s.path(p)
	}
	return r
}

// maxOutput is far above anything a package manager prints; it only stops a
// command that went wrong from filling the memory of a small machine.
const maxOutput = 32 << 20

func (s *System) run(ctx context.Context, c Command) (Output, error) {
	if s.Run != nil {
		return s.Run(ctx, c)
	}
	return runCommand(ctx, c)
}

// runCommand runs c to its end, at most for c.Timeout. The environment is
// fixed: the C locale, because the output is parsed, and nothing inherited.
func runCommand(ctx context.Context, c Command) (Output, error) {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, c.Path, c.Args...)
	cmd.Env = []string{
		"PATH=" + strings.Join(SearchPath, string(os.PathListSeparator)),
		"LC_ALL=C",
		"LANG=C",
	}
	stdout, stderr := &capped{left: maxOutput}, &capped{left: maxOutput}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = 2 * time.Second // do not wait for a pipe a killed command left open

	err := cmd.Run()
	out := Output{Stdout: stdout.buf.String(), Stderr: stderr.buf.String()}
	var exit *exec.ExitError
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		return out, fmt.Errorf("%s: no answer within %s", c, c.Timeout)
	case ctx.Err() != nil:
		return out, fmt.Errorf("%s: %w", c, ctx.Err())
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		out.Code = exit.ExitCode()
		return out, nil
	case err != nil:
		return out, fmt.Errorf("%s: %w", c, err)
	}
	return out, nil
}

// capped is a buffer that silently drops what does not fit.
type capped struct {
	buf  bytes.Buffer
	left int
}

func (c *capped) Write(p []byte) (int, error) {
	n := len(p)
	if n > c.left {
		p = p[:c.left]
	}
	c.buf.Write(p)
	c.left -= len(p)
	return n, nil
}

// failure describes a command that ended badly, in the tool's own words.
func failure(c Command, out Output) error {
	msg := tail(strings.TrimSpace(out.Stderr + "\n" + out.Stdout))
	if msg == "" {
		return fmt.Errorf("%s: exit status %d", c, out.Code)
	}
	return fmt.Errorf("%s: exit status %d: %s", c, out.Code, msg)
}

// tail returns the last lines of text on one line, short enough to print.
func tail(text string) string {
	lines := strings.Split(text, "\n")
	if len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	for i := range lines {
		lines[i] = strings.TrimSpace(lines[i])
	}
	s := strings.Join(lines, "; ")
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return strings.ToValidUTF8(s, "?")
}
