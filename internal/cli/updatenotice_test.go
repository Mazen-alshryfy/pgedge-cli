package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/pgEdge/pgedge-cli/internal/module"
	"github.com/pgEdge/pgedge-cli/internal/selfupdate"
	"github.com/pgEdge/pgedge-cli/internal/testsupport"
)

// noticeSource is a stub release list; block makes Releases wait for
// its context, standing in for a network that never answers.
type noticeSource struct {
	tags  []string
	err   error
	block bool
	calls int
}

func (s *noticeSource) Releases(ctx context.Context) ([]selfupdate.Release, error) {
	s.calls++
	if s.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	rels := make([]selfupdate.Release, len(s.tags))
	for i, tag := range s.tags {
		rels[i] = selfupdate.Release{TagName: tag}
	}
	return rels, s.err
}

func (s *noticeSource) Download(context.Context, string, string, string) (string, error) {
	return "", errors.New("noticeSource: no downloads")
}

var errNoop = errors.New("noop failed")

type noticeRun struct {
	version  string
	args     []string
	src      *noticeSource
	tty      bool
	method   string
	ci       string
	config   string // written to the default config path when set
	cache    string // written to the update-check cache when set
	now      time.Time
	cmdFails bool
}

// runNotice executes r.args through a real root with the notice
// attached, under an isolated HOME. "noop" is a test command that
// writes "out" to stdout.
func runNotice(t *testing.T, r noticeRun) (stdout, stderr string, err error) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	testsupport.ClearEnv(t)
	if r.ci != "" {
		t.Setenv("CI", r.ci)
	}
	prev := Version
	Version = r.version
	t.Cleanup(func() { Version = prev })

	dir := filepath.Join(home, ".pgedge", "cli")
	writeFile(t, filepath.Join(dir, "config.yaml"), r.config)
	writeFile(t, filepath.Join(dir, "cache", updateCheckFile), r.cache)

	var out, errOut bytes.Buffer
	rt := &module.Runtime{Stdout: &out, Stderr: &errOut}
	root := NewRootCmd(rt)
	root.SetOut(io.Discard)
	root.AddCommand(&cobra.Command{
		Use: "noop",
		RunE: func(*cobra.Command, []string) error {
			_, _ = rt.Stdout.Write([]byte("out"))
			if r.cmdFails {
				return errNoop
			}
			return nil
		},
	})
	deps := &UpdateNoticeDeps{
		Source:           r.src,
		StderrIsTerminal: func() bool { return r.tty },
		InstallMethod:    func() string { return r.method },
	}
	if !r.now.IsZero() {
		deps.Now = func() time.Time { return r.now }
	}
	n := AttachUpdateNotice(root, rt, deps)
	root.SetArgs(r.args)
	err = root.Execute()
	n.Finish()
	return out.String(), errOut.String(), err
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if body == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateNoticeOutcomes(t *testing.T) {
	tests := []struct {
		name      string
		version   string
		tags      []string
		fetchErr  error
		method    string
		debug     bool
		want      string // "" means stderr must be empty
		wantFetch bool
	}{
		{name: "newer, script install", version: "0.6.0",
			tags: []string{"v0.6.0", "v0.7.0"}, method: "install-script",
			want: "0.6.0 -> 0.7.0\nTo upgrade, run: pgedge self update\n", wantFetch: true},
		{name: "newer, unknown install", version: "0.6.0",
			tags: []string{"v0.7.0"}, method: "unknown",
			want: "To upgrade, run: pgedge self update\n", wantFetch: true},
		{name: "newer, homebrew", version: "0.6.0",
			tags: []string{"v0.7.0"}, method: "homebrew",
			want: "To upgrade, run: brew upgrade pgedge\n", wantFetch: true},
		{name: "newer, npm", version: "0.6.0",
			tags: []string{"v0.7.0"}, method: "npm",
			want: "To upgrade, run: npm install -g @pgedge/cli@beta\n", wantFetch: true},
		{name: "newer prerelease", version: "0.6.0-beta.1",
			tags: []string{"v0.6.0-beta.2"}, method: "unknown",
			want: "0.6.0-beta.1 -> 0.6.0-beta.2\n", wantFetch: true},
		{name: "same version", version: "0.7.0",
			tags: []string{"v0.7.0"}, wantFetch: true},
		{name: "running newer than latest", version: "0.8.0",
			tags: []string{"v0.7.0"}, wantFetch: true},
		{name: "describe build past the latest tag", version: "v0.7.0-3-gabc1234",
			tags: []string{"v0.7.0"}, wantFetch: true},
		{name: "dev build never fetches", version: "dev",
			tags: []string{"v0.7.0"}},
		{name: "fetch error is silent", version: "0.6.0",
			fetchErr: errors.New("boom"), wantFetch: true},
		{name: "fetch error under --debug", version: "0.6.0",
			fetchErr: errors.New("boom"), debug: true,
			want: "update check: boom\n", wantFetch: true},
		{name: "no valid tag is silent", version: "0.6.0",
			tags: []string{"nightly"}, wantFetch: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := &noticeSource{tags: tt.tags, err: tt.fetchErr}
			args := []string{"noop"}
			if tt.debug {
				args = append(args, "--debug")
			}
			stdout, stderr, err := runNotice(t, noticeRun{
				version: tt.version, args: args, src: src,
				tty: true, method: tt.method,
			})
			if err != nil {
				t.Fatalf("command error: %v", err)
			}
			if stdout != "out" {
				t.Errorf("stdout = %q, want the command's own %q", stdout, "out")
			}
			if (src.calls > 0) != tt.wantFetch {
				t.Errorf("fetches = %d, want fetch %v", src.calls, tt.wantFetch)
			}
			if tt.want == "" {
				if stderr != "" {
					t.Errorf("stderr = %q, want nothing", stderr)
				}
				return
			}
			if !strings.Contains(stderr, tt.want) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tt.want)
			}
		})
	}
}

func TestUpdateNoticeSilencedWithoutFetching(t *testing.T) {
	tests := []struct {
		name   string
		args   []string
		tty    bool
		ci     string
		config string
	}{
		{name: "stderr not a terminal", args: []string{"noop"}},
		{name: "CI=true", args: []string{"noop"}, tty: true, ci: "true"},
		{name: "CI non-boolean", args: []string{"noop"}, tty: true, ci: "github"},
		{name: "config off switch", args: []string{"noop"}, tty: true,
			config: "update_notice: false\n"},
		{name: "json output", args: []string{"noop", "-o", "json"}, tty: true},
		{name: "yaml from config", args: []string{"noop"}, tty: true,
			config: "output:\n  format: yaml\n"},
		{name: "self group", args: []string{"self"}, tty: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := &noticeSource{tags: []string{"v9.0.0"}}
			_, stderr, _ := runNotice(t, noticeRun{
				version: "0.6.0", args: tt.args, src: src, tty: tt.tty,
				ci: tt.ci, config: tt.config,
			})
			if src.calls != 0 {
				t.Errorf("fetched %d times, want none", src.calls)
			}
			if stderr != "" {
				t.Errorf("stderr = %q, want nothing", stderr)
			}
		})
	}
}

// TestUpdateNoticeControls proves the silencing table above is not
// silent for every input: CI=false and update_notice: true both print.
func TestUpdateNoticeControls(t *testing.T) {
	for _, r := range []noticeRun{
		{ci: "false"},
		{ci: "0"},
		{ci: "No"},
		{config: "update_notice: true\n"},
	} {
		r.version, r.args, r.tty = "0.6.0", []string{"noop"}, true
		r.src = &noticeSource{tags: []string{"v9.0.0"}}
		_, stderr, _ := runNotice(t, r)
		if !strings.Contains(stderr, "-> 9.0.0") {
			t.Errorf("%+v: stderr = %q, want the notice", r, stderr)
		}
	}
}

func TestUpdateNoticeSkippedCommands(t *testing.T) {
	root := NewRootCmd(&module.Runtime{})
	root.AddCommand(&cobra.Command{Use: "__complete"})
	for _, path := range [][]string{
		{"self", "update"}, {"completion"}, {"llms"}, {"version"},
		{"doctor"}, {"__complete"},
	} {
		cmd, _, err := root.Find(path)
		if err != nil || cmd.Name() != path[len(path)-1] {
			t.Fatalf("find %v: got %v, %v", path, cmd, err)
		}
		if !updateNoticeSkipped(cmd) {
			t.Errorf("%v shows the notice, want it skipped", path)
		}
	}
	cmd, _, _ := root.Find([]string{"profile", "list"})
	if updateNoticeSkipped(cmd) {
		t.Error("profile list is skipped, want the notice shown")
	}
}

func TestUpdateNoticeCache(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	stamp := func(ago time.Duration) string {
		raw, _ := json.Marshal(updateCheckState{CheckedAt: now.Add(-ago)})
		return string(raw)
	}
	tests := []struct {
		name      string
		cache     string
		wantFetch bool
	}{
		{name: "no cache", wantFetch: true},
		{name: "fresh cache skips the network", cache: stamp(23 * time.Hour)},
		{name: "stale cache refreshes", cache: stamp(25 * time.Hour), wantFetch: true},
		{name: "future timestamp refreshes", cache: stamp(-time.Hour), wantFetch: true},
		{name: "corrupt cache refreshes", cache: "{not json", wantFetch: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := &noticeSource{tags: []string{"v9.0.0"}}
			_, stderr, _ := runNotice(t, noticeRun{
				version: "0.6.0", args: []string{"noop"}, src: src,
				tty: true, cache: tt.cache, now: now,
			})
			if got := src.calls > 0; got != tt.wantFetch {
				t.Fatalf("fetched = %v, want %v", got, tt.wantFetch)
			}
			if tt.wantFetch != strings.Contains(stderr, "9.0.0") {
				t.Errorf("stderr = %q; a notice belongs to a fetch", stderr)
			}
			if !tt.wantFetch {
				return
			}
			path := filepath.Join(os.Getenv("HOME"), ".pgedge", "cli",
				"cache", updateCheckFile)
			if !checkedRecently(path, now) {
				t.Error("a fetch did not record its check time")
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("cache file: %v, %v; want mode 0600", info, err)
			}
		})
	}
}

// TestUpdateNoticeFailedFetchStillWaitsADay pins that a failed check
// is recorded: offline, only the first command of the day pays for it.
func TestUpdateNoticeFailedFetchStillWaitsADay(t *testing.T) {
	src := &noticeSource{err: errors.New("offline")}
	r := noticeRun{version: "0.6.0", args: []string{"noop"}, src: src, tty: true}
	_, _, _ = runNotice(t, r)
	path := filepath.Join(os.Getenv("HOME"), ".pgedge", "cli", "cache",
		updateCheckFile)
	if !checkedRecently(path, time.Now()) {
		t.Fatal("a failed fetch left no check time behind")
	}
}

// TestUpdateNoticeKeepsTheCommandsResult runs a failing command against
// a newer release, a fetch error and an unanswered fetch: the command's
// error and stdout are its own in every case, and the hang costs no
// more than the timeout.
func TestUpdateNoticeKeepsTheCommandsResult(t *testing.T) {
	tests := []struct {
		name string
		src  *noticeSource
	}{
		{name: "newer release", src: &noticeSource{tags: []string{"v9.0.0"}}},
		{name: "fetch error", src: &noticeSource{err: errors.New("boom")}},
		{name: "fetch timeout", src: &noticeSource{block: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start := time.Now()
			stdout, stderr, err := runNotice(t, noticeRun{
				version: "0.6.0", args: []string{"noop"}, src: tt.src,
				tty: true, cmdFails: true,
			})
			if !errors.Is(err, errNoop) || ExitCode(err) != ExitCode(errNoop) {
				t.Errorf("err = %v (exit %d), want the command's own", err, ExitCode(err))
			}
			if stdout != "out" {
				t.Errorf("stdout = %q, want %q", stdout, "out")
			}
			if tt.src.err != nil || tt.src.block {
				if stderr != "" {
					t.Errorf("stderr = %q, want nothing", stderr)
				}
			}
			limit := selfupdate.NoticeCheckTimeout + 2*time.Second
			if d := time.Since(start); d > limit {
				t.Errorf("took %s, want under %s", d, limit)
			}
		})
	}
}
