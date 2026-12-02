package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/pgEdge/pgedge-cli/internal/atomicfile"
	"github.com/pgEdge/pgedge-cli/internal/config"
	"github.com/pgEdge/pgedge-cli/internal/module"
	"github.com/pgEdge/pgedge-cli/internal/output"
	"github.com/pgEdge/pgedge-cli/internal/selfupdate"
)

// updateCheckInterval is the minimum gap between two release fetches.
const updateCheckInterval = 24 * time.Hour

// updateCheckFile, under config.DefaultCacheDir, records the last
// check attempt.
const updateCheckFile = "update-check.json"

type updateCheckState struct {
	CheckedAt time.Time `json:"checked_at"`
}

// updateNoticeSkip names the commands that never show the notice. A
// match on any ancestor counts, so `self update` is covered by self.
var updateNoticeSkip = map[string]bool{
	"self":             true,
	"completion":       true,
	"llms":             true,
	"version":          true,
	"doctor":           true,
	"__complete":       true,
	"__completeNoDesc": true,
}

// UpdateNoticeDeps injects the notice's outside world for tests; a nil
// field takes the production default.
type UpdateNoticeDeps struct {
	// Source lists releases. nil is the unauthenticated HTTP rung
	// alone: a background check has no business exec'ing gh.
	Source           selfupdate.Source
	StderrIsTerminal func() bool
	Now              func() time.Time
	InstallMethod    func() string
}

// UpdateNotice is a passive new-release check started alongside a
// command and reported after it.
type UpdateNotice struct {
	rt     *module.Runtime
	deps   UpdateNoticeDeps
	done   chan struct{}
	latest string
	err    error
}

// AttachUpdateNotice starts the check from root's setup hook, once the
// config and output format are known. Call Finish when the command
// has returned.
func AttachUpdateNotice(
	root *cobra.Command, rt *module.Runtime, deps *UpdateNoticeDeps,
) *UpdateNotice {
	n := &UpdateNotice{rt: rt}
	if deps != nil {
		n.deps = *deps
	}
	if n.deps.Source == nil {
		n.deps.Source = selfupdate.NewHTTPSource(
			"https://api.github.com", "https://github.com")
	}
	if n.deps.StderrIsTerminal == nil {
		n.deps.StderrIsTerminal = func() bool {
			return term.IsTerminal(int(os.Stderr.Fd()))
		}
	}
	if n.deps.Now == nil {
		n.deps.Now = time.Now
	}
	if n.deps.InstallMethod == nil {
		n.deps.InstallMethod = checkInstallMethod
	}

	pre := root.PersistentPreRunE
	root.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		if pre != nil {
			if err := pre(cmd, args); err != nil {
				return err
			}
		}
		n.start(cmd)
		return nil
	}
	return n
}

func (n *UpdateNotice) wanted(cmd *cobra.Command) bool {
	if n.rt == nil || !n.rt.Config.UpdateNoticeEnabled() {
		return false
	}
	if n.rt.Output != nil && n.rt.Output.Structured() {
		return false
	}
	return selfupdate.Comparable(Version) && !inCI() &&
		n.deps.StderrIsTerminal() && !updateNoticeSkipped(cmd)
}

func updateNoticeSkipped(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		if updateNoticeSkip[c.Name()] {
			return true
		}
	}
	return false
}

// inCI treats CI as set unless it is empty or a false value.
func inCI() bool {
	switch v := strings.ToLower(os.Getenv("CI")); v {
	case "", "no", "off":
		return false
	default:
		b, err := strconv.ParseBool(v)
		return err != nil || b
	}
}

func (n *UpdateNotice) start(cmd *cobra.Command) {
	if !n.wanted(cmd) {
		return
	}
	dir, err := config.DefaultCacheDir()
	if err != nil {
		return
	}
	path := filepath.Join(dir, updateCheckFile)
	now := n.deps.Now()
	if checkedRecently(path, now) {
		return
	}
	// The attempt is recorded before the fetch, whatever its outcome,
	// so an offline machine pays the timeout once a day rather than on
	// every command.
	if err := writeUpdateCheck(path, now); err != nil {
		return
	}

	n.done = make(chan struct{})
	go func() {
		defer close(n.done)
		ctx, cancel := context.WithTimeout(
			context.Background(), selfupdate.NoticeCheckTimeout)
		defer cancel()
		releases, err := n.deps.Source.Releases(ctx)
		if err != nil {
			n.err = err
			return
		}
		release, err := selfupdate.Resolve(releases, "")
		n.latest, n.err = release.TagName, err
	}()
}

func checkedRecently(path string, now time.Time) bool {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: a fixed name under the CLI's own cache dir
	if err != nil {
		return false
	}
	var st updateCheckState
	if json.Unmarshal(raw, &st) != nil {
		return false
	}
	// A timestamp in the future (a clock set back) counts as stale.
	age := now.Sub(st.CheckedAt)
	return age >= 0 && age < updateCheckInterval
}

func writeUpdateCheck(path string, now time.Time) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(updateCheckState{CheckedAt: now.UTC()})
	if err != nil {
		return err
	}
	return atomicfile.Write(path, raw, 0o600)
}

// Finish waits for a started check, bounded by NoticeCheckTimeout, and
// prints the notice to stderr when a newer release exists. Failures
// print only under --debug.
func (n *UpdateNotice) Finish() {
	if n == nil || n.done == nil {
		return
	}
	<-n.done
	if n.err != nil {
		if n.rt.Debug {
			fmt.Fprintf(n.rt.Stderr, "update check: %s\n",
				output.Sanitize(n.err.Error()))
		}
		return
	}
	if selfupdate.AtLeast(Version, n.latest) {
		return
	}
	fmt.Fprintf(n.rt.Stderr,
		"\nA new release of pgedge is available: %s -> %s\n"+
			"To upgrade, run: %s\n",
		output.Sanitize(strings.TrimPrefix(Version, "v")),
		output.Sanitize(strings.TrimPrefix(n.latest, "v")),
		output.Sanitize(upgradeCommand(n.deps.InstallMethod())))
}

func upgradeCommand(method string) string {
	switch method {
	case "homebrew":
		return "brew upgrade pgedge"
	case "npm":
		return "npm install -g @pgedge/cli@beta"
	default:
		return "pgedge self update"
	}
}
