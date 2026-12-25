package nvx

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestExplicitCLIWillNotRepairOnHelpOrDownloadInAgentMode(t *testing.T) {
	home := tempDir(t)
	project := tempDir(t)
	exe := filepath.Join(tempDir(t), "nvx"+exeSuffixForTest())
	if out, err := runGoBuild(exe); err != nil {
		t.Fatalf("build nvx: %v: %s", err, out)
	}
	writeFileT(t, filepath.Join(project, ".nvmrc"), "22\n")
	for _, tt := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"doctor", "--fix", "--help"}, 0, "nvx doctor [--fix]"},
		{[]string{"--agent-mode", "-y", "use", "22", "--shell=bash"}, 77, "not installed"},
		{[]string{"--agent-mode", "auto", "--shell=bash"}, 77, "not installed"},
	} {
		cmd := execCommandForTest(exe, tt.args...)
		cmd.Dir = project
		cmd.Env = append(os.Environ(), "NVX_HOME="+home, "HOME="+home, "USERPROFILE="+home, "SHELL=/bin/bash", "NVX_YES=true")
		out, err := cmd.CombinedOutput()
		got := 0
		if e, ok := err.(*exec.ExitError); ok {
			got = e.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if got != tt.code || !strings.Contains(string(out), tt.want) {
			t.Fatalf("%v: exit %d: %s", tt.args, got, out)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "bin")); !os.IsNotExist(err) {
		t.Fatalf("help/refusal touched shims: %v", err)
	}
}
