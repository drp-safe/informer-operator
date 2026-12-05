# Outils figés dans go.mod (directive tool) : go tool controller-gen, go tool setup-envtest.
ENVTEST_K8S_VERSION ?= 1.35.x

.PHONY: generate manifests fmt vet test e2e build docker

## generate : code DeepCopy des types de l'API.
generate:
	go tool controller-gen object paths=./api/...

## manifests : CRD et ClusterRole, depuis les marqueurs +kubebuilder du code.
manifests:
	go tool controller-gen crd paths=./api/... output:crd:artifacts:config=config/crd
	go tool controller-gen rbac:roleName=informer-operator paths=./... output:rbac:artifacts:config=config/rbac

fmt:
	gofmt -w .

vet:
	go vet ./...

## test : tests unitaires et tests du contrôleur sur un vrai serveur d'API (envtest).
test: generate manifests
	KUBEBUILDER_ASSETS="$$(go tool setup-envtest use $(ENVTEST_K8S_VERSION) -p path)" go test ./... -count=1

## e2e : cluster kind + Calico jetable (hack/e2e-kind.sh).
e2e:
	hack/e2e-kind.sh

build:
	CGO_ENABLED=0 go build -o bin/manager ./cmd/manager

## docker : image multi-architecture (amd64, arm64), sans la pousser.
docker:
	docker buildx build --platform linux/amd64,linux/arm64 -t ghcr.io/drp-safe/informer-operator:dev .
