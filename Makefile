# The gates: make check (formatting, vet, build, tests). Tests run a real API server (envtest).
ENVTEST_K8S_VERSION ?= 1.37.x
SETUP_ENVTEST ?= go run sigs.k8s.io/controller-runtime/tools/setup-envtest@release-0.25
# envtest's binaries go under the checkout (git ignores bin/), not the home directory: in the build container that is
# the container's own writable layer, where writing kube-apiserver failed (#59).
ENVTEST_BIN_DIR ?= $(CURDIR)/bin/envtest

.PHONY: check fmt vet build test image

check: fmt vet build test

fmt:
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "gofmt: the files above need formatting"; exit 1; }

vet:
	go vet ./...

build:
	go build ./...

# A setup-envtest failure stops here, with its own error, rather than running the tests without envtest (#59).
test:
	assets="$$($(SETUP_ENVTEST) use -p path --bin-dir $(ENVTEST_BIN_DIR) $(ENVTEST_K8S_VERSION))" && \
	KUBEBUILDER_ASSETS="$$assets" go test -count=1 ./...

image:
	docker build -t ghcr.io/tacplus-dev/deploymentproxy:latest .
