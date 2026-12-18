SHELL=/bin/bash -o pipefail

GOARCH=amd64
ifeq (${ARCHITECTURE},ARM64)
	GOARCH=arm64
endif
GOHOSTARCH = $(shell go env GOHOSTARCH)

build-packer: generate-prefetch-scripts build-image-fetcher build-aks-node-controller build-lister-binary
ifeq (${ARCHITECTURE},ARM64)
	@echo "${MODE}: Building with Hyper-v generation 2 ARM64 VM"
ifeq (${OS_SKU},Ubuntu)
ifeq ($(findstring NVIDIA_GB,$(FEATURE_FLAGS)),NVIDIA_GB)
	@echo "Using packer template file vhd-image-builder-arm64-gb.json"
	@packer build -timestamp-ui  -var-file=vhdbuilder/packer/settings.json vhdbuilder/packer/vhd-image-builder-arm64-gb.json
else
	@echo "Using packer template file vhd-image-builder-arm64-gen2.json"
	@packer build -timestamp-ui  -var-file=vhdbuilder/packer/settings.json vhdbuilder/packer/vhd-image-builder-arm64-gen2.json
endif
else ifeq (${OS_SKU},CBLMariner)
	@echo "Using packer template file vhd-image-builder-mariner-arm64.json"
	@packer build -timestamp-ui  -var-file=vhdbuilder/packer/settings.json vhdbuilder/packer/vhd-image-builder-mariner-arm64.json
else ifeq (${OS_SKU},AzureLinux)
	@echo "Using packer template file vhd-image-builder-mariner-arm64.json"
	@packer build -timestamp-ui  -var-file=vhdbuilder/packer/settings.json vhdbuilder/packer/vhd-image-builder-mariner-arm64.json
else ifeq (${OS_SKU},AzureContainerLinux)
ifeq ($(findstring cvm,$(FEATURE_FLAGS)),cvm)
	@echo "AzureContainerLinux CVM is currently supported only on X86_64" >&2
	@exit 1
else
	@echo "Using packer template file vhd-image-builder-acl-arm64.json"
	@packer build -timestamp-ui  -var-file=vhdbuilder/packer/settings.json vhdbuilder/packer/vhd-image-builder-acl-arm64.json
endif
else
	$(error OS_SKU was invalid ${OS_SKU})
endif
else ifeq (${ARCHITECTURE},X86_64)
ifeq (${HYPERV_GENERATION},V2)
	@echo "${MODE}: Building with Hyper-v generation 2 x86_64 VM"
else ifeq (${HYPERV_GENERATION},V1)
	@echo "${MODE}: Building with Hyper-v generation 1 X86_64 VM"
else
	$(error HYPERV_GENERATION was invalid ${HYPERV_GENERATION})
endif
ifeq (${OS_SKU},Ubuntu)
ifeq ($(findstring cvm,$(FEATURE_FLAGS)),cvm)
	@echo "Using packer template file vhd-image-builder-cvm.json"
	@packer build -timestamp-ui  -var-file=vhdbuilder/packer/settings.json vhdbuilder/packer/vhd-image-builder-cvm.json
else
	@echo "Using packer template file vhd-image-builder-base.json"
	@packer build -timestamp-ui  -var-file=vhdbuilder/packer/settings.json vhdbuilder/packer/vhd-image-builder-base.json
endif
else ifeq (${OS_SKU},CBLMariner)
	@echo "Using packer template file vhd-image-builder-mariner.json"
	@packer build -timestamp-ui  -var-file=vhdbuilder/packer/settings.json vhdbuilder/packer/vhd-image-builder-mariner.json
else ifeq (${OS_SKU},AzureLinux)
ifeq ($(findstring cvm,$(FEATURE_FLAGS)),cvm)
	@echo "Using packer template file vhd-image-builder-mariner-cvm.json"
	@packer build -timestamp-ui  -var-file=vhdbuilder/packer/settings.json vhdbuilder/packer/vhd-image-builder-mariner-cvm.json
else
	@echo "Using packer template file vhd-image-builder-mariner.json"
	@packer build -timestamp-ui  -var-file=vhdbuilder/packer/settings.json vhdbuilder/packer/vhd-image-builder-mariner.json
endif
else ifeq (${OS_SKU},AzureContainerLinux)
ifeq ($(findstring cvm,$(FEATURE_FLAGS)),cvm)
	@./vhdbuilder/packer/build-acl-cvm.sh
else
	@echo "Using packer template file vhd-image-builder-acl.json"
	@packer build -timestamp-ui  -var-file=vhdbuilder/packer/settings.json vhdbuilder/packer/vhd-image-builder-acl.json
endif
else
	$(error OS_SKU was invalid ${OS_SKU})
endif
endif

build-packer-windows:
ifeq (${MODE},windowsVhdMode)
ifeq (${SIG_FOR_PRODUCTION},True)
ifeq (${HYPERV_GENERATION},V1)
	@echo "${MODE}: Building with Hyper-v generation 1 VM and save to Classic Storage Account"
else
	@echo "${MODE}: Building with Hyper-v generation 2 VM and save to Classic Storage Account"
endif
else
ifeq (${HYPERV_GENERATION},V1)
	@echo "${MODE}: Building with Hyper-v generation 1 VM and save to Shared Image Gallery"
else
	@echo "${MODE}: Building with Hyper-v generation 2 VM and save to Shared Image Gallery"
endif
endif
	@packer build -timestamp-ui -var-file=vhdbuilder/packer/settings.json vhdbuilder/packer/windows/windows-vhd-builder-sig.json
endif

build-imagecustomizer: generate-prefetch-scripts build-image-fetcher build-aks-node-controller build-lister-binary
	@./vhdbuilder/packer/imagecustomizer/scripts/build-imagecustomizer-image.sh

az-login:
	@echo "Using the subscription ${SUBSCRIPTION_ID}"
	@az account set -s ${SUBSCRIPTION_ID}

init-packer:
	@./vhdbuilder/packer/produce-packer-settings.sh

run-packer: az-login
	@packer init ./vhdbuilder/packer/packer-plugin.pkr.hcl && packer version && ($(MAKE) -f packer.mk init-packer | tee packer-output) && ($(MAKE) -f packer.mk -j4 build-packer | tee -a packer-output)

run-imagecustomizer: az-login
	@($(MAKE) -f packer.mk init-packer | tee packer-output) && ($(MAKE) -f packer.mk -j4 build-imagecustomizer | tee -a packer-output)

# POC (gated, default-off): build the Azure Local edge node-image variant.
# Selects the azurelocal MIC config and the SFS publish target without touching
# the default AKS build. See vhdbuilder/packer/imagecustomizer/azurelocal/README.md.
run-imagecustomizer-edge: export IMG_CUSTOMIZER_CONFIG=azurelocal
run-imagecustomizer-edge: export BASE_IMG=mcr.microsoft.com/azurelinux/3.0/image/osguard
run-imagecustomizer-edge: export BASE_IMG_VERSION=3.0.20260107
run-imagecustomizer-edge: export OUTPUT_IMAGE_FORMAT ?= vhdx
run-imagecustomizer-edge: export PUBLISH_TARGET=sfs
run-imagecustomizer-edge:
	@echo "Building Azure Local edge VHD (config=azurelocal, publishTarget=sfs)"
	@$(MAKE) -f packer.mk build-imagecustomizer | tee packer-output

generate-publishing-info: az-login
	@./vhdbuilder/packer/generate-vhd-publishing-info.sh

convert-sig-to-classic-storage-account-blob: az-login
	@./vhdbuilder/packer/convert-sig-to-classic-storage-account-blob.sh

scanning-vhd: az-login
	@./vhdbuilder/packer/vhd-scanning.sh

test-scan-and-cleanup: az-login
	@./vhdbuilder/packer/test-scan-and-cleanup.sh

replicate-captured-sig-image-version: az-login
	@./vhdbuilder/packer/replicate-captured-sig-image-version.sh

evaluate-build-performance: az-login
	@./vhdbuilder/packer/buildperformance/evaluate-build-performance.sh

evaluate-grid-compatibility: az-login
	@./vhdbuilder/packer/gridcompatibility/evaluate-grid-compatibility.sh

prefetch: az-login
	@./vhdbuilder/prefetch/scripts/optimize.sh

cleanup-prefetch: az-login
	@./vhdbuilder/prefetch/scripts/cleanup.sh

generate-prefetch-scripts:
	@echo "${MODE}: Generating prefetch scripts"
	@bash -c "pushd vhdbuilder/prefetch; go run cmd/main.go --components-path=../../parts/common/components.json --postfix-path=../../parts/linux/cloud-init/artifacts/cse_preload.sh --output-path=../packer/prefetch.sh || exit 1; popd"

setup-golang:
	@echo "Setting up Go environment"
	@bash ./hack/setup_golang.sh

generate-prefetch-scripts build-image-fetcher build-aks-node-controller build-lister-binary: setup-golang

build-aks-node-controller:
	@echo "Building aks-node-controller binaries"
	@bash -c 'set -euo pipefail; \
	cd aks-node-controller; \
	go test ./...; \
	ANC_VERSION="$${IMAGE_VERSION:-$$(date +%Y%m.%d.0)}"; \
	ANC_LDFLAGS="-X main.Version=$${ANC_VERSION}"; \
	echo "Stamping ANC version: $${ANC_VERSION}"; \
	GOEXPERIMENT=ms_nocgo_opensslcrypto CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags "$${ANC_LDFLAGS}" -o bin/aks-node-controller-linux-amd64; \
	GOEXPERIMENT=ms_nocgo_opensslcrypto CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags "$${ANC_LDFLAGS}" -o bin/aks-node-controller-linux-arm64'

build-image-fetcher:
	@echo "Building image-fetcher binaries"
	@bash -c "pushd image-fetcher && \
	GOEXPERIMENT=ms_nocgo_opensslcrypto CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o bin/image-fetcher-linux-amd64 && \
	GOEXPERIMENT=ms_nocgo_opensslcrypto CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o bin/image-fetcher-linux-arm64 && \
	popd"

build-lister-binary:
	@echo "Building lister binary for $(GOARCH)"
	@bash -c "pushd vhdbuilder/lister && GOEXPERIMENT=ms_nocgo_opensslcrypto CGO_ENABLED=0 GOOS=linux GOARCH=$(GOARCH) go build -o bin/lister main.go && popd"

generate-acl-customdata: vhdbuilder/packer/acl-customdata.json
vhdbuilder/packer/acl-customdata.json: vhdbuilder/packer/acl-customdata.yaml | hack/tools/bin/butane
	@hack/tools/bin/butane --strict $< -o $@

publish-imagecustomizer:
	@echo "Publishing VHD generated by imagecustomizer"
	@./vhdbuilder/packer/imagecustomizer/scripts/publish-imagecustomizer-image.sh

hack/tools/bin/butane:
	@echo "Building butane for $(GOHOSTARCH)"
	@bash -c "pushd hack/tools && GOARCH=$(GOHOSTARCH) make $(shell pwd)/$@"
