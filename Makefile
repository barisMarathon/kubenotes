IMAGE_NAME ?= kubenotes
IMAGE_TAG ?= dev
TOOLS_IMAGE ?= kubenotes-tools:dev
KIND_CLUSTER ?= kubenotes-dev
GO_CACHE_VOL ?= kubenotes-gomod-cache
GO_BUILD_VOL ?= kubenotes-gobuild-cache

DOCKER_RUN_TOOLS = docker run --rm \
	-u $$(id -u):$$(id -g) \
	-e HOME=/tmp \
	-e GOPATH=/go-mod-cache \
	-e GOCACHE=/go-build-cache \
	-e GOMODCACHE=/go-mod-cache/pkg/mod \
	-v $(CURDIR):/src \
	-v $(GO_CACHE_VOL):/go-mod-cache \
	-v $(GO_BUILD_VOL):/go-build-cache \
	-w /src \
	$(TOOLS_IMAGE)

.PHONY: help tools-image generate tidy vet test fmt build-image kind-up kind-load kind-deploy kind-demo kind-down port-forward

help:
	@echo "KubeNotes - Dockerized Dev Workflow (zero host Go/Templ dependencies)"
	@echo "  make tools-image   Build containerized Go + Templ dev image"
	@echo "  make generate      Run 'templ generate' inside Docker"
	@echo "  make tidy          Run 'go mod tidy' inside Docker"
	@echo "  make test          Run 'go vet' and 'go test ./...' inside Docker"
	@echo "  make build-image   Build production container image ($(IMAGE_NAME):$(IMAGE_TAG))"
	@echo "  make kind-up       Create isolated local kind cluster ($(KIND_CLUSTER))"
	@echo "  make kind-deploy   Build image, load into kind, and apply K8s manifests"
	@echo "  make kind-demo     Deploy sample workloads into kind for testing"
	@echo "  make port-forward  Forward http://localhost:8080 -> kubenotes service in kind"
	@echo "  make kind-down     Delete the local kind cluster ($(KIND_CLUSTER))"

tools-image:
	docker build -f Dockerfile.tools -t $(TOOLS_IMAGE) .
	docker run --rm -v $(GO_CACHE_VOL):/go-mod-cache -v $(GO_BUILD_VOL):/go-build-cache alpine:latest chown -R $$(id -u):$$(id -g) /go-mod-cache /go-build-cache

generate:
	$(DOCKER_RUN_TOOLS) templ generate

tidy:
	$(DOCKER_RUN_TOOLS) go mod tidy

fmt:
	$(DOCKER_RUN_TOOLS) gofmt -w .

vet:
	$(DOCKER_RUN_TOOLS) go vet ./...

test: generate
	$(DOCKER_RUN_TOOLS) sh -c "go vet ./... && go test -v -count=1 ./..."

build-image:
	docker build --provenance=false -t $(IMAGE_NAME):$(IMAGE_TAG) .

kind-up:
	kind get clusters | grep -qx $(KIND_CLUSTER) || kind create cluster --name $(KIND_CLUSTER) --config deploy/kind/cluster.yaml

kind-load: build-image
	kind load docker-image $(IMAGE_NAME):$(IMAGE_TAG) --name $(KIND_CLUSTER)

kind-deploy: kind-load
	kubectl --context kind-$(KIND_CLUSTER) apply -k deploy/k8s
	kubectl --context kind-$(KIND_CLUSTER) -n kubenotes rollout restart deployment/kubenotes
	kubectl --context kind-$(KIND_CLUSTER) -n kubenotes rollout status deployment/kubenotes --timeout=90s

kind-demo:
	kubectl --context kind-$(KIND_CLUSTER) apply -f deploy/demo/sample-workloads.yaml

port-forward:
	kubectl --context kind-$(KIND_CLUSTER) -n kubenotes port-forward svc/kubenotes 8080:8080

kind-down:
	kind delete cluster --name $(KIND_CLUSTER)
