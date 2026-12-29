
.PHONY: go-module-version
go-module-version: go-check git-check
	@echo "go get $(shell $(GO) list ./pkg/app)@$(shell $(GIT) rev-parse HEAD)"

.PHONY: examples
examples: go-check examples-mod examples-test examples-lint
	@echo "Running examples tests and linting"
	@$(GOLANGCI_LINT) run ./... --fix

.PHONY: examples-mod
examples-mod: go-check
	@for dir in $$(find . -mindepth 2 -name go.mod | sed -r 's/(.*)(go.mod)/\1/g'); do \
		echo "Running go mod tidy in $${dir}"; \
		cd $(CURDIR)/$${dir} && go mod tidy && cd $(CURDIR); \
	done

.PHONY: examples-test
examples-test: go-check
	@for dir in $$(find . -mindepth 2 -name go.mod | sed -r 's/(.*)(go.mod)/\1/g'); do \
		echo "Running tests in $${dir}"; \
		cd $(CURDIR)/$${dir} && $(GO) test --race --cover ./... && cd $(CURDIR); \
	done

.PHONY: examples-lint
examples-lint: golangci-lint
	@for dir in $$(find . -mindepth 2 -name go.mod | sed -r 's/(.*)(go.mod)/\1/g'); do \
		echo "Running linter in $${dir}"; \
		cd $(CURDIR)/$${dir} && $(GOLANGCI_LINT) run ./... --fix && cd $(CURDIR); \
	done

.PHONY: lint
lint: golangci-lint ## Run linter.
	@$(GOLANGCI_LINT) run --fix

.PHONY: test
test: go-check
	@$(GO) test --race --cover ./...

## Run all generate-* jobs in bulk.
.PHONY: generate
generate: generate-agents update-workflows-go-version update-workflows-golangci-lint-version

.PHONY: generate-agents
generate-agents:
	@bash internal/generate-agents.sh


##@ Dependencies

WHOAMI ?= $(shell whoami)

## Location to install dependencies to
LOCALBIN ?= $(shell pwd)/bin
$(LOCALBIN):
	mkdir -p $(LOCALBIN)

## Tool Binaries
GO=$(shell which go)
GIT=$(shell which git)
GOLANGCI_LINT = $(LOCALBIN)/golangci-lint
YQ = $(LOCALBIN)/yq

## TODO: remap in yaml file (version.yaml or smthng)
## Tool Versions
# GO_BUILDER_VERSION must be without 'v' prefix
GO_BUILDER_VERSION = 1.26.1
GOLANGCI_LINT_VERSION = v2.11.4
YQ_VERSION ?= v4.50.1


.PHONY: update-workflows-go-version
update-workflows-go-version: yq
	for file in $$(find .github/workflows -name "*.yaml" -o -name "*.yml"); do \
		if grep -q "actions/setup-go" $$file; then \
			$(YQ) -i '(.env.GO_VERSION) = "$(GO_BUILDER_VERSION)"' $$file; \
		fi; \
	done
	echo "Updated go-version in workflow files to $(GO_BUILDER_VERSION)"

.PHONY: update-workflows-golangci-lint-version
update-workflows-golangci-lint-version: yq
	for file in $$(find .github/workflows -name "*.yaml" -o -name "*.yml"); do \
		if grep -q "golangci/golangci-lint-action" $$file; then \
			$(YQ) -i '(.env.GOLANGCI_LINT_VERSION) = "$(GOLANGCI_LINT_VERSION)"' $$file; \
		fi; \
	done
	echo "Updated golangci-lint version in workflow files to $(GOLANGCI_LINT_VERSION)"

## Installed tools check

.PHONY: go-check
go-check:
	$(call error-if-empty,$(GO),go)

.PHONY: git-check
git-check:
	$(call error-if-empty,$(GIT),git)

## Tool installations

.PHONY: golangci-lint
golangci-lint: $(GOLANGCI_LINT) ## Download golangci-lint locally if necessary.
$(GOLANGCI_LINT): $(LOCALBIN)
	$(call go-install-tool,$(GOLANGCI_LINT),github.com/golangci/golangci-lint/v2/cmd/golangci-lint,$(GOLANGCI_LINT_VERSION))

.PHONY: yq
yq: $(YQ) ## Download yq locally if necessary.
$(YQ): $(LOCALBIN)
	$(call go-install-tool,$(YQ),github.com/mikefarah/yq/v4,$(YQ_VERSION))


# go-install-tool will 'go install' any package with custom target and name of binary, if it doesn't exist
# $1 - target path with name of binary
# $2 - package url which can be installed
# $3 - specific version of package
define go-install-tool
@[ -f "$(1)-$(3)" ] || { \
set -e; \
package=$(2)@$(3) ;\
echo "Downloading $${package}" ;\
rm -f $(1) || true ;\
GOBIN=$(LOCALBIN) GOTOOLCHAIN=$(GO_TOOLCHAIN_AUTOINSTALL_VERSION) go install $${package} ;\
mv $(1) $(1)-$(3) ;\
} ;\
ln -sf $(1)-$(3) $(1)
endef


define error-if-empty
@if [[ -z $(1) ]]; then echo "$(2) not installed"; false; fi
endef