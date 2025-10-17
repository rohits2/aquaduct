# Makefile for project - targets to run tests (unit go tests and scripted tests)
.PHONY: all test unit scripted release build push generate manifests

all: test

KUBEBUILDER_ASSETS ?= /home/rohit/.local/share/kubebuilder-envtest/k8s/1.29.0-linux-amd64

SCRIPTS := $(wildcard test/*.sh)

IMAGE ?= ghcr.io/rohits2/aquaduct
TAG ?= latest
DOCKER_CONTEXT ?= .

test: unit scripted

unit:
	@echo "Running Go unit tests..."
	@KUBEBUILDER_ASSETS=$(KUBEBUILDER_ASSETS) go test ./...

scripted:
	@echo "Running scripted integration tests..."
	@set -euo pipefail; \
	for s in $(SCRIPTS); do \
	  echo "==== running $$s ===="; \
	  bash "$$s"; \
	done

# Generate manifests
generate:
	@echo "Generating manifests..."
	@make manifests

# Generate CRDs and RBAC
manifests:
	@echo "Generating CRDs and RBAC..."
	@~/go/bin/controller-gen crd rbac:roleName=aquaduct-controller-role paths="./..." output:crd:artifacts:config=charts/aquaduct/templates/crds/ output:rbac:artifacts:config=charts/aquaduct/templates/

# Release pipeline: build the image and push to the registry specified by IMAGE:TAG
# Usage:
#   make release            # builds and pushes $(IMAGE):$(TAG)
#   make IMAGE=... TAG=... release
release: push generate unit
	@echo "Deploying with Helm..."
	@helm upgrade --install aquaduct ./charts/aquaduct --namespace aquaduct-system --create-namespace --values charts/aquaduct/values.yaml --wait --timeout 3m --set-string secrets.cloudflareApiToken="${CLOUDFLARE_API_TOKEN}" --set-string secrets.letsencryptEmail="${LETSENCRYPT_EMAIL}" && kubectl get all -n aquaduct-system -o wide

build:
	@echo "Building docker image $(IMAGE):$(TAG)..."
	@docker build -t $(IMAGE):$(TAG) $(DOCKER_CONTEXT)

push: build
	@echo "Pushing docker image $(IMAGE):$(TAG)..."
	@docker push $(IMAGE):$(TAG)