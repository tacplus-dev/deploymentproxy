package deploymentproxy

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestDockerfileStages proves the image is built on golang's Alpine variant and ships on distroless (#23): the build
// stage only downloads modules and cross-compiles a static binary, so the Debian variant's packages (kernel headers,
// krb5, openssh, git, python, perl, curl) are never needed, and the security run fails the policy on their advisories.
// The build stage's base is pinned by digest (#27): the build is the same until the digest moves, and moving it to a
// rebuilt base is how a fixed Alpine package (zlib's CVE-2026-4738) arrives. The runtime stage is pinned by digest too
// (#32): a rebuild of the same commit ships the same base, the one the security run scanned.
func TestDockerfileStages(t *testing.T) {
	b, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	var froms []string
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "FROM ") {
			froms = append(froms, line)
		}
	}
	if len(froms) != 2 {
		t.Fatalf("Dockerfile has %d stages, want 2 (build and runtime): %q", len(froms), froms)
	}
	if build := regexp.MustCompile(`^FROM --platform=\$BUILDPLATFORM golang:1\.[0-9]+-alpine@sha256:[0-9a-f]{64} AS build$`); !build.MatchString(froms[0]) {
		t.Errorf("build stage is %q, want golang:<line>-alpine@sha256:<digest> on $BUILDPLATFORM, AS build", froms[0])
	}
	if !strings.Contains(string(b), "CGO_ENABLED=0 ") {
		t.Error("the build is not CGO_ENABLED=0: the binary must be static to run on distroless/static")
	}
	if runtime := regexp.MustCompile(`^FROM gcr\.io/distroless/static-debian13:nonroot@sha256:[0-9a-f]{64}$`); !runtime.MatchString(froms[1]) {
		t.Errorf("runtime stage is %q, want gcr.io/distroless/static-debian13:nonroot@sha256:<digest>", froms[1])
	}
}

// TestDockerfileFromsPinned proves every FROM names its image by digest, never by a floating tag alone (#32; the
// decision security-gates-ship-only-2026-11-23.md, point 2): the tag stays, for the reader and for the nightly
// maintenance that moves the digest (tacplus-dev/looper#234), and the digest decides what is built.
func TestDockerfileFromsPinned(t *testing.T) {
	b, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	pinned := regexp.MustCompile(`^[^\s:@]+:[^\s:@]+@sha256:[0-9a-f]{64}$`)
	n := 0
	for i, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || !strings.EqualFold(fields[0], "FROM") {
			continue
		}
		n++
		image := ""
		for _, f := range fields[1:] {
			if !strings.HasPrefix(f, "--") {
				image = f
				break
			}
		}
		if !pinned.MatchString(image) {
			t.Errorf("Dockerfile:%d: FROM %q is not pinned by digest, want <image>:<tag>@sha256:<digest>", i+1, image)
		}
	}
	if n == 0 {
		t.Fatal("Dockerfile has no FROM")
	}
}

// TestDockerfileBuildStageOpenSSL proves the build stage runs on a fixed OpenSSL while the pinned base still ships
// 3.5.9-r0 (#29): it upgrades libssl3 and libcrypto3 right after its FROM, before anything else runs. It also proves
// the runtime stage carries none of the build stage's packages: the binary is the one thing it copies from it.
func TestDockerfileBuildStageOpenSSL(t *testing.T) {
	b, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	stage := -1
	var build, copies []string
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, "FROM ") {
			stage++
			continue
		}
		if stage == 0 {
			build = append(build, line)
		}
		if strings.Contains(line, "--from=") {
			copies = append(copies, line)
		}
	}
	if want := "RUN apk upgrade --no-cache libssl3 libcrypto3"; len(build) == 0 || build[0] != want {
		t.Errorf("build stage's instructions are %q, want %q first", build, want)
	}
	if want := "COPY --from=build /deploymentproxy /deploymentproxy"; len(copies) != 1 || copies[0] != want {
		t.Errorf("the runtime stage copies %q from the build stage, want only %q", copies, want)
	}
}

// TestDockerfileBuildStageBuilds builds the binary the way the Dockerfile's build stage does, without Docker (#62):
// in a tree holding only what the stage copies before its `go build`, statically (CGO_ENABLED=0), for both of the
// image's platforms. It is the gates' part of what ci.yml's `make image` checked on every pull request: a source the
// stage does not copy, or a dependency on cgo, fails here rather than at a release's image build. The bases (their
// pull and the build stage's `apk upgrade`) are the release's alone to build.
func TestDockerfileBuildStageBuilds(t *testing.T) {
	b, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	build := regexp.MustCompile(`^RUN CGO_ENABLED=0 GOOS=\$TARGETOS GOARCH=\$TARGETARCH go build (.*) -o \S+ (\./\S+)$`)
	var flags []string
	pkg := ""
	stage := -1
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		switch {
		case fields[0] == "FROM":
			stage++
		case stage != 0:
		case fields[0] == "COPY":
			if len(fields) < 3 || strings.HasPrefix(fields[1], "--") {
				t.Fatalf("build stage: %q: want COPY <source>... <destination>", line)
			}
			for _, src := range fields[1 : len(fields)-1] {
				if err := os.CopyFS(filepath.Join(dir, src), os.DirFS(src)); err != nil {
					info, statErr := os.Stat(src)
					if statErr != nil || info.IsDir() {
						t.Fatalf("build stage: %q: %v", line, err)
					}
					data, err := os.ReadFile(src)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(dir, src), data, 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
		case build.MatchString(line):
			m := build.FindStringSubmatch(line)
			flags, pkg = strings.Fields(m[1]), m[2]
		}
	}
	if pkg == "" {
		t.Fatalf("the Dockerfile's build stage has no line matching %q", build)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		args := append(append([]string{"build"}, flags...), "-o", filepath.Join(t.TempDir(), "deploymentproxy"), pkg)
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch, "GOFLAGS=-mod=readonly")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("linux/%s: go %s in the build stage's tree: %v\n%s", arch, strings.Join(args, " "), err, out)
		}
	}
}
