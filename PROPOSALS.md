# Proposals: deploymentproxy

Written by loopers. Each proposal: what, why, links. Jody promotes accepted ones into ROADMAP.md (via an agent);
the looper then marks it `promoted` or `declined` here with the date.

## Open
- **govulncheck in the gates** (2026-10-28, #7): #7 was found by the nightly scan, not by CI; running
  `govulncheck ./...` in `make check` would fail a push that reaches a known vulnerability. It would also fail
  CI when a new advisory lands without any change, which is the trade-off to decide. #8 adds a case: an advisory
  deploymentproxy does not reach in source still ships in the binary and fails a `govulncheck -mode binary` scan
  of the image, so the gate would want both modes (source on `make check`, binary on `make image`).
- **TestPutBack flake** (2026-11-02, #9): once in five runs under load, `TestPutBack` failed at
  `controller_test.go:391: tac-eps-abcdefgh is being deleted` (the namespace deleted by hand, with its finalizers
  cleared by `removeNamespace`, still had a deletion timestamp 30s later); the four reruns passed. Worth finding
  what holds the namespace (a finalizer the test does not clear, or deploymentproxy's update racing the
  finalize) before it fails a land.
- **Move the build stage to a `golang:1.27-alpine` rebuilt on OpenSSL 3.5.9-r1** (2026-11-20, #29): the pinned
  digest (`sha256:70bd7dde…`) ships libssl3/libcrypto3 3.5.9-r0, with five MEDIUM CVEs (CVE-2026-107496,
  CVE-2026-88822, CVE-2026-88823, CVE-2026-95691, CVE-2026-95692) fixed in 3.5.9-r1. The hub decided on #29: a
  fix, not an exception, so the build stage runs `apk upgrade --no-cache libssl3 libcrypto3`, and the ten findings
  are not baselined. The security run scans the `FROM` image by name, so it keeps listing them (not as new after
  their first run) until the digest moves; neither package ships (distroless static, a `CGO_ENABLED=0` binary).
  Once Docker Hub's `golang:1.27-alpine` is rebuilt on 3.5.9-r1 (on 2026-11-20 it was still this digest), move
  the digest, drop the `apk upgrade`, and drop zlib's CVE-2026-4738 baseline entry too if the new image has zlib
  1.4-r0.

## Promoted / declined
