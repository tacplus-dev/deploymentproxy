# History: nsproxy

Append-only: add entries at the end, never edit or remove one (CI enforces it). One line each:
`- <YYYY-MM-DD> <who: looper|agent|jody> <kind: issue|decision|release|deploy> <one line> (<links>)`

- 2026-10-28 looper issue Go floor go1.27.0: gates build on a toolchain with 10 reachable stdlib vulnerabilities; declare go 1.27.3 (#7, 6b1d613)
- 2026-10-28 looper release v0.1.3 (https://github.com/tacplus-dev/nsproxy/releases/tag/v0.1.3)
- 2026-10-28 looper issue Vulnerable golang.org/x/net v0.60.0 (GO-2026-6866, GO-2026-6860): bump to v0.62.0 (#8, 0229643)
- 2026-10-28 looper release v0.1.4 (https://github.com/tacplus-dev/nsproxy/releases/tag/v0.1.4)
- 2026-11-02 looper issue Rename nsproxy to deploymentproxy: module, API group, labels, image, docs (v0.2.0) (#9, 7f55164)
- 2026-11-02 looper release v0.2.0 (https://github.com/tacplus-dev/deploymentproxy/releases/tag/v0.2.0)
- 2026-11-03 looper issue Pods can't schedule on Axion (arm64) nodes: no arm64 nodeSelector or toleration for GKE's kubernetes.io/arch taint (#11, 30da9ef)
- 2026-11-09 looper issue Remove NetworkPolicy-based isolation from tenant namespaces: bearer tokens isolate, not reachability (#14)
- 2026-11-14 looper issue Security run fails the policy: gosec G404 (HIGH) on PodFault's math/rand pod pick, internal/controller/podfault.go:396 (#20, ac89260)
- 2026-11-14 looper issue Gates flake: TestPodFaultSpecImmutable gets Conflict, not Invalid, when the controller writes the PodFault first (#18, 8c85af2)
- 2026-11-15 looper issue Go floor go1.27.3: GO-2026-6859 (net/http MaxBytesReader race) is reachable; declare go 1.27.4 (#17)
- 2026-11-15 looper issue Pin the build: a committed build.lock naming this repository's build image by digest (#13, 3bac8ad)
- 2026-11-17 looper issue ClusterRole's cluster-wide delete on networkpolicies (kept only for #14's retired policies) fails the security run: trivy KSV-0056 (HIGH) (#24)
- 2026-11-17 looper issue Dockerfile build stage golang:1.27 (Debian 13.7) fails the security run: 182 HIGH/CRITICAL package advisories (7 failing the policy); build on golang:1.27-alpine (#23)
- 2026-11-18 looper issue Security run, below the bar: zlib CVE-2026-4738 in the build stage, and six trivy manifest/Dockerfile checks (KSV-0048, KSV-0125, KSV-0011, KSV-0020, KSV-0021, DS-0026) with no exception (#27)
- 2026-11-22 looper issue Pinned images behind their lines: relock (build.lock: ghcr.io/tacplus-dev/tacplus/build:2.6.8 → ghcr.io/tacplus-dev/tacplus/build:2.6.13) (#30)
- 2026-11-23 looper issue Pinned images behind their lines: relock (build.lock: ghcr.io/tacplus-dev/tacplus/build:2.6.13 → ghcr.io/tacplus-dev/tacplus/build:2.6.14) (#31)
- 2026-11-24 looper issue Release image base pinned by digest, not the floating tag (#32)
- 2026-11-25 looper issue Pinned images behind their lines: relock (build.lock: ghcr.io/tacplus-dev/tacplus/build:2.6.14 → ghcr.io/tacplus-dev/tacplus/build:20261123-57a6521) (#34)
- 2026-11-27 looper issue Pinned images behind their lines: relock (build.lock: ghcr.io/tacplus-dev/tacplus/build:20261123-57a6521 → ghcr.io/tacplus-dev/tacplus/build:20261126-57a6521) (#35)
- 2026-11-28 looper issue Pinned images behind their lines: relock (build.lock: ghcr.io/tacplus-dev/tacplus/build:20261126-57a6521 → ghcr.io/tacplus-dev/tacplus/build:20261128-7319ce5) (#38)
- 2026-11-28 looper issue Bind each deployment's deploy account read-only (pods, pods/log, events) in its tenant namespaces, for fleet-seatrials#85 (#39)
- 2026-11-29 looper issue Pinned images behind their lines: relock (build.lock: ghcr.io/tacplus-dev/tacplus/build:20261128-7319ce5 → ghcr.io/tacplus-dev/tacplus/build:20261128-336b3fa) (#44)
- 2026-11-30 looper issue Pinned images behind their lines: relock (build.lock: ghcr.io/tacplus-dev/tacplus/build:20261128-336b3fa → ghcr.io/tacplus-dev/tacplus/build:20261129-d295f75) (#47)
- 2026-12-01 looper release v0.2.3 (https://github.com/tacplus-dev/deploymentproxy/releases/tag/v0.2.3)
- 2026-12-01 looper issue Build stage golang:1.27-alpine@sha256:70bd7dde… ships OpenSSL 3.5.9-r0: five MEDIUM CVEs (libssl3, libcrypto3) fixed in 3.5.9-r1, not yet in a rebuilt image (#29)
- 2026-12-01 looper issue build.lock pins the tacplus 2.6 build image; 2.7 is the latest released line (#46)
- 2026-12-01 looper issue Pinned images behind their lines: relock (build.lock: ghcr.io/tacplus-dev/tacplus/build:20261129-d295f75 → ghcr.io/tacplus-dev/tacplus/build:20261130-d295f75) (#48)
- 2026-12-02 looper issue Backport #41 again: #42 into release/0.2 conflicts with the line (#54)
- 2026-12-09: a PodFault Failure the scope refuses to revert is no longer recorded Reverted: it stays Reverted False with the refusal, holds its finalizer and retries every 30 s; nothing of the pod is read out of scope; a fault that never patched its pod lets go at once; a pod main already marked reverted falsely is put back when in scope (#64).
- 2026-12-10: the tenant reader (`deploymentproxy-tenant-reader`) may also get, list and watch a tenant namespace's Deployments and StatefulSets, for fleet-seatrials' workload check (#141); still no write, no secrets, no configmaps; its rules pinned by TestTenantReaderRules (#65).
- 2026-12-10 project looper: golang.org/x/net v0.62.0 → v0.64.0 (GO-2026-7051, GO-2026-7052, tacplus#1169); tidy moved golang.org/x/sync v0.25.0, golang.org/x/sys v0.50.0, golang.org/x/term v0.48.0, golang.org/x/text v0.44.0 with it and lists k8s.io/utils (imported directly, same version) as a direct requirement; the go1.27.5 standard library (GO-2026-7037/7038/7039/7049/7051/7052) comes with the tacplus build image published after its go1.27.5 floor, pinned in a following commit
- 2026-12-10 project looper: the Dockerfile's build stage moves to golang:1.27-alpine@sha256:cf2fc05a… (go1.27.5, of 2026-12-08; it was go1.27.4): the release binary's standard library clears GO-2026-7037/7038/7039/7049/7051/7052 (tacplus#1169)
- 2026-12-10 project looper: Go floor go 1.27.5 in go.mod (GO-2026-7037/7038/7039/7049/7051/7052, fixed in go1.27.5; tacplus#1169), as 1.27.4 was for GO-2026-6859: the build image (go1.27.4) runs with GOTOOLCHAIN=auto, so its go switches to go1.27.5 for this module
