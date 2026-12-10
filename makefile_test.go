// SPDX-License-Identifier: Apache-2.0

package deploymentproxy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// makeTest runs `make test` with setup-envtest and go replaced by the given scripts, and returns make's output, the
// arguments and KUBEBUILDER_ASSETS the go stub was called with ("" if it was not called), and make's error.
func makeTest(t *testing.T, setupEnvtest string) (string, string, error) {
	t.Helper()
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("no make on the PATH")
	}
	dir := t.TempDir()
	stub := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	called := filepath.Join(dir, "go-called")
	stub("go", `echo "$* KUBEBUILDER_ASSETS=$KUBEBUILDER_ASSETS" > `+called)
	cmd := exec.Command("make", "-s", "test", "SETUP_ENVTEST="+stub("setup-envtest", setupEnvtest))
	cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	b, rerr := os.ReadFile(called)
	if rerr != nil && !os.IsNotExist(rerr) {
		t.Fatal(rerr)
	}
	return string(out), strings.TrimSpace(string(b)), err
}

// TestMakeTestStopsWhenEnvtestFails proves `make test` fails on setup-envtest's own error (#59): it never runs the
// tests without envtest's binaries, which buried the cause under the controller suite's "KUBEBUILDER_ASSETS is not
// set".
func TestMakeTestStopsWhenEnvtestFails(t *testing.T) {
	out, goCall, err := makeTest(t, `echo "unable to store version to disk" >&2; exit 2`)
	if err == nil {
		t.Errorf("make test passed with setup-envtest failing; output:\n%s", out)
	}
	if goCall != "" {
		t.Errorf("make test ran go (%s) after setup-envtest failed", goCall)
	}
	if !strings.Contains(out, "unable to store version to disk") {
		t.Errorf("make test's output does not carry setup-envtest's error:\n%s", out)
	}
}

// TestMakeTestEnvtestInCheckout proves `make test` installs envtest's binaries under the checkout, bin/envtest (#59),
// not in the home directory: in the build container that is its own writable layer, where writing kube-apiserver
// failed, while the checkout is on the build host's cache disk. bin/ is ignored by git.
func TestMakeTestEnvtestInCheckout(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(wd, "bin", "envtest")
	out, goCall, err := makeTest(t, `
while [ $# -gt 0 ]; do
  if [ "$1" = --bin-dir ]; then echo "$2/k8s/1.37.0-linux-arm64"; exit 0; fi
  shift
done
echo "no --bin-dir" >&2; exit 1`)
	if err != nil {
		t.Fatalf("make test: %v\n%s", err, out)
	}
	if want := "test -count=1 ./... KUBEBUILDER_ASSETS=" + binDir + "/k8s/1.37.0-linux-arm64"; goCall != want {
		t.Errorf("make test ran go as %q, want %q", goCall, want)
	}
	if b, err := exec.Command("git", "check-ignore", "-q", "bin/envtest/k8s/kube-apiserver").CombinedOutput(); err != nil {
		t.Errorf("bin/ is not ignored by git: %v %s", err, b)
	}
}
