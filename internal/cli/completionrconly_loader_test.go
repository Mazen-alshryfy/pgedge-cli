package cli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pgEdge/pgedge-cli/internal/module"
)

// TestZshRCLoaderRegistersInZsh runs the --rc-only line in a real zsh,
// with a stub pgedge on the PATH printing the generated script.
func TestZshRCLoaderRegistersInZsh(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh not on PATH")
	}
	cases := []struct {
		name   string
		before string
		want   string
	}{
		{name: "no compinit anywhere", want: "_pgedge|"},
		{name: "compinit earlier with a hook",
			before: "autoload -Uz compinit && compinit\n" +
				"myhook() { : }\ncompprefuncs+=(myhook)\n",
			want: "_pgedge|myhook"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("ZDOTDIR", home)
			bin := filepath.Join(home, "bin")
			if err := os.Mkdir(bin, 0o700); err != nil {
				t.Fatal(err)
			}
			var script bytes.Buffer
			if err := writeCompletionScript(NewRootCmd(&module.Runtime{}),
				"zsh", &script); err != nil {
				t.Fatal(err)
			}
			gen := filepath.Join(home, "gen.zsh")
			if err := os.WriteFile(gen, script.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
			stub := "#!/bin/sh\ncat '" + gen + "'\n"
			if err := os.WriteFile(filepath.Join(bin, "pgedge"),
				[]byte(stub), 0o700); err != nil { // #nosec G306 -- the stub must be executable
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+
				os.Getenv("PATH"))
			if err := appendRCLine(filepath.Join(home, ".zshrc"),
				tc.before+zshRCLoaderLine); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(
				context.Background(), 30*time.Second)
			defer cancel()
			// zsh comes from LookPath and every argument is fixed.
			c := exec.CommandContext(ctx, zsh, "-d", "-i", "-c", // #nosec G204 // nosemgrep
				`print -r -- "${_comps[pgedge]}|${compprefuncs[*]}"`)
			var stderr bytes.Buffer
			c.Stderr = &stderr
			out, err := c.Output()
			if err != nil {
				t.Fatalf("zsh: %v\n%s", err, stderr.String())
			}
			if got := strings.TrimSpace(string(out)); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
			if strings.Contains(stderr.String(), "compdef") {
				t.Errorf("zsh reported a compdef error:\n%s", stderr.String())
			}
		})
	}
}

func TestZshRCOnlyReplacesTheLegacyLine(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := appendRCLine(zshrcPath(home), zshLegacyLoaderLine); err != nil {
		t.Fatal(err)
	}
	var out, in bytes.Buffer
	if err := runCompletionInstallWith(
		installCmd(t, &out, &in), "zsh", false, true, true, false); err != nil {
		t.Fatalf("install --rc-only: %v", err)
	}
	data, _ := os.ReadFile(zshrcPath(home))
	if !strings.Contains(string(data), zshRCLoaderLine) {
		t.Errorf("guarded line missing:\n%s", data)
	}
	for _, l := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(l) == zshLegacyLoaderLine {
			t.Errorf("legacy line left in place:\n%s", data)
		}
	}
}

func TestZshUninstallRemovesTheLegacyLine(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := appendRCLine(zshrcPath(home), zshLegacyLoaderLine); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	root := NewRootCmd(&module.Runtime{})
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"completion", "uninstall", "--shell", "zsh",
		"--force"})
	if err := root.Execute(); err != nil {
		t.Fatalf("uninstall: %v\n%s", err, out.String())
	}
	data, _ := os.ReadFile(zshrcPath(home))
	if strings.Contains(string(data), "pgedge completion zsh") {
		t.Errorf("legacy line survived uninstall:\n%s", data)
	}
}

func TestBashRCOnlyNamesBashCompletion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	var out, in bytes.Buffer
	if err := runCompletionInstallWith(
		installCmd(t, &out, &in), "bash", false, true, true, false); err != nil {
		t.Fatalf("install --rc-only: %v", err)
	}
	if !strings.Contains(out.String(), "declare -F _get_comp_words_by_ref") {
		t.Errorf("output does not name the bash-completion check:\n%s",
			out.String())
	}
}

func TestZshRCOnlyDropsTheLegacyLineBesideTheCurrentOne(t *testing.T) {
	cases := []struct {
		name    string
		writeRC bool
		gone    bool
	}{
		{name: "--write-rc removes it", writeRC: true, gone: true},
		{name: "no consent leaves it", writeRC: false, gone: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			if err := appendRCLine(zshrcPath(home),
				zshLegacyLoaderLine, zshRCLoaderLine); err != nil {
				t.Fatal(err)
			}
			var out, in bytes.Buffer
			if err := runCompletionInstallWith(installCmd(t, &out, &in),
				"zsh", false, tc.writeRC, true, false); err != nil {
				t.Fatalf("install --rc-only: %v", err)
			}
			legacy, err := fileContainsLine(zshrcPath(home),
				zshLegacyLoaderLine)
			if err != nil {
				t.Fatal(err)
			}
			if legacy == tc.gone {
				t.Errorf("legacy line present=%v, want %v\n%s",
					legacy, !tc.gone, out.String())
			}
			current, _ := fileContainsLine(zshrcPath(home), zshRCLoaderLine)
			if !current {
				t.Error("current line was removed")
			}
		})
	}
}

func TestZshRCOnlyKeepsTheLegacyLineWhenTheAppendFails(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("read-only bits stop neither Windows owners nor root")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := appendRCLine(zshrcPath(home), zshLegacyLoaderLine); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(zshrcPath(home), 0o400); err != nil {
		t.Fatal(err)
	}
	var out, in bytes.Buffer
	if err := runCompletionInstallWith(installCmd(t, &out, &in),
		"zsh", false, true, true, false); err == nil {
		t.Fatal("want an error writing a read-only ~/.zshrc")
	}
	legacy, err := fileContainsLine(zshrcPath(home), zshLegacyLoaderLine)
	if err != nil {
		t.Fatal(err)
	}
	if !legacy {
		t.Error("the failed install removed the legacy line")
	}
}
