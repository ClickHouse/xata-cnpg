SHELL := /bin/bash

CHART_NAME := cloudnative-pg
CHART_REGISTRY ?= oci://ghcr.io/clickhouse/xata-cnpg/charts
# helm push names the registry repository after the name in Chart.yaml.
CHART_PUBLISH_NAME ?= $(CHART_NAME)

GIT_COMMIT_FULL := $(shell git rev-parse HEAD)
GIT_COMMIT_SHORT := g$(shell printf '%.7s' $(GIT_COMMIT_FULL))

# VERSION can be overridden from CI: make push-charts VERSION=g1234567
VERSION ?= $(GIT_COMMIT_SHORT)

env: # Print Makefile variables for debugging
	@echo "CHART_NAME: $(CHART_NAME)"
	@echo "CHART_REGISTRY: $(CHART_REGISTRY)"
	@echo "GIT_COMMIT_FULL: $(GIT_COMMIT_FULL)"
	@echo "GIT_COMMIT_SHORT: $(GIT_COMMIT_SHORT)"

version: # Print the chart version for the current commit
	@echo "0.0.0-$(VERSION)"

registry: # Print the chart registry/repo
	@echo "$(CHART_REGISTRY)"

# Update CRDs from operator source.
# Wraps output with Helm conditional so users can skip CRD installation via values.yaml (crds.create: false).
# This matches upstream's release process: https://github.com/cloudnative-pg/charts/blob/main/RELEASE.md
update-crds:
	@echo "Updating CRDs from config/helm"
	@echo '{{- if .Values.crds.create }}' > $(CHART_NAME)/templates/crds/crds.yaml
	@kustomize build ../config/helm >> $(CHART_NAME)/templates/crds/crds.yaml
	@echo '{{- end }}' >> $(CHART_NAME)/templates/crds/crds.yaml

# Inject image tag into chart values.yaml
# Usage: make inject-tags IMAGE=ghcr.io/xataio/xata-cnpg/cloudnative-pg TAG=g1234567
inject-tags:
	@echo "Injecting image $(IMAGE):$(TAG) into $(CHART_NAME)/values.yaml"
	yq eval '.image.repository = "$(IMAGE)"' -i $(CHART_NAME)/values.yaml
	yq eval '.image.tag = "$(TAG)"' -i $(CHART_NAME)/values.yaml

# Version the chart with git commit
version-chart:
	@echo "Setting $(CHART_NAME) version to 0.0.0-$(VERSION)"
	yq eval '.name = "$(CHART_PUBLISH_NAME)" | .version = "0.0.0-$(VERSION)" | .appVersion = "$(VERSION)"' -i $(CHART_NAME)/Chart.yaml
# Resource names derive from the chart name, so a renamed chart would rename the Deployment.
ifneq ($(CHART_PUBLISH_NAME),$(CHART_NAME))
	yq eval '.nameOverride = "$(CHART_NAME)"' -i $(CHART_NAME)/values.yaml
endif

# Package and push chart
# GHCR can answer "not found" when helm tags a manifest it uploaded a moment before.
# A second push finds the stored manifest and only applies the tag.
push-chart: version-chart
	@set -e; \
	echo "Packaging $(CHART_PUBLISH_NAME)"; \
	helm package $(CHART_NAME); \
	echo "Pushing $(CHART_PUBLISH_NAME) to $(CHART_REGISTRY)"; \
	for attempt in 1 2 3; do \
		helm push $(CHART_PUBLISH_NAME)-0.0.0-$(VERSION).tgz $(CHART_REGISTRY) && break; \
		if [ "$$attempt" -eq 3 ]; then exit 1; fi; \
		echo "Retrying push of $(CHART_PUBLISH_NAME) in 10 seconds"; \
		sleep 10; \
	done; \
	rm -f $(CHART_PUBLISH_NAME)-0.0.0-$(VERSION).tgz

# Push chart (run `make update-crds` locally if CRDs changed)
push-charts: push-chart

lint:
	helm lint $(CHART_NAME)

template:
	helm template $(CHART_NAME) $(CHART_NAME)
