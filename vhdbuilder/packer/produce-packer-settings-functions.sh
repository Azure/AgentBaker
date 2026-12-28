#!/bin/bash

function compute_msi_resource_strings() {
	# Populates the caller-declared array named by $1 (an explicit output parameter, via
	# nameref) with the UAMI resource string to attach to the VHD build VM, or leaves it
	# empty. All other variables here are scratch and kept local to this function.
	local -n _msi_resource_strings_out="${1:?compute_msi_resource_strings requires the name of the array variable to populate}"
	local COMPONENTS_JSON="${COMPONENTS_JSON:-./parts/common/components.json}"
	local windows_azcopy_private_package_present="false"
	if [ -f "${COMPONENTS_JSON}" ] && jq -e '[.. | objects | select(has("windowsDownloadRequiresAzCopy")) | select(.windowsDownloadRequiresAzCopy == true)] | length > 0' "${COMPONENTS_JSON}" >/dev/null 2>&1; then
		windows_azcopy_private_package_present="true"
	fi

	_msi_resource_strings_out=()
	if [ "${OS_TYPE:-}" = "Windows" ]; then
		local settings="${CDIR:-./vhdbuilder/packer}/windows/windows_settings.json"
		local private_count required="${REQUIRE_PRIVATE_WINDOWS_PATCH:-false}"
		# Overrides bypass schema validation. The whole file is baked into each SKU.
		if ! private_count=$(jq -er --arg sku "$WINDOWS_SKU" '
			def valid_patch:
				(type == "object") and
				(.id | type == "string" and test("^KB[0-9]+\\z")) and
				(.url | type == "string" and length > 0) and
				((keys - ["id","url","windowsDownloadRequiresAzCopy","sha256"]) == []) and
				(if .windowsDownloadRequiresAzCopy == true then
					(.url | test("^https://[A-Za-z0-9.-]+/[^?#@\"\\\\[:space:]]+[.]msu\\z")) and
					(.sha256 | type == "string" and test("^[a-fA-F0-9]{64}\\z"))
				else
					(.windowsDownloadRequiresAzCopy == false or (has("windowsDownloadRequiresAzCopy") | not)) and
					(has("sha256") | not) and
					(.url | test("^https?://[^/]+[.]blob[.]"; "i") | not)
				end);
			.WindowsBaseVersions
			| select(has($sku) and all(.[]; .patches_to_apply | type == "array" and all(.[]; valid_patch)))
			| select([.[].patches_to_apply[]] | group_by(.url)
				| all(.[]; map(.windowsDownloadRequiresAzCopy // false) | unique | length == 1))
			| .[$sku].patches_to_apply | map(select(.windowsDownloadRequiresAzCopy)) | length
		' "$settings" 2>/dev/null); then
			echo "Invalid Windows patch settings: check KB IDs, URLs, download flags and digests across all SKUs" >&2
			return 1
		fi
		if [ "$private_count" -gt 0 ]; then
			case "${AZURE_MSI_RESOURCE_STRING:-}" in
				*[[:space:]]*) ;;
				/subscriptions/?*)
					_msi_resource_strings_out+=("$AZURE_MSI_RESOURCE_STRING")
					return 0
					;;
			esac
			echo "A private Windows patch requires AZURE_MSI_RESOURCE_STRING" >&2
			return 1
		elif [ "${required,,}" = "true" ]; then
			echo "Expected a private Windows patch for ${WINDOWS_SKU}; check the settings override" >&2
			return 1
		fi
	fi
	if [ -n "${AZURE_MSI_RESOURCE_STRING}" ] && { [ -n "${PRIVATE_PACKAGES_URL}" ] || [ -n "${WINDOWS_PRIVATE_PACKAGES_URL}" ] || [ -n "${WINDOWS_BASE_IMAGE_URL}" ] || [ -n "${WINDOWS_CONTAINERIMAGE_JSON_URL}" ] || [ "${windows_azcopy_private_package_present}" = "true" ]; }; then
		echo "AZURE_MSI_RESOURCE_STRING is set and at least one of PRIVATE_PACKAGES_URL, WINDOWS_PRIVATE_PACKAGES_URL, WINDOWS_BASE_IMAGE_URL, WINDOWS_CONTAINERIMAGE_JSON_URL is set, or ${COMPONENTS_JSON} has a package with windowsDownloadRequiresAzCopy=true. Assigning UAMI to Packer VM for VHD Build."
		_msi_resource_strings_out+=(${AZURE_MSI_RESOURCE_STRING})
	else
		echo "AZURE_MSI_RESOURCE_STRING is not set, none of PRIVATE_PACKAGES_URL/WINDOWS_PRIVATE_PACKAGES_URL/WINDOWS_BASE_IMAGE_URL is set, and no package in ${COMPONENTS_JSON} sets windowsDownloadRequiresAzCopy=true. Skipping UAMI assignment to Packer VM for VHD Build."
	fi
}

function produce_ua_token() {
	set +x
	UA_TOKEN="${UA_TOKEN:-}" # used to attach UA when building ESM-enabled Ubuntu SKUs
	if [ "$MODE" = "linuxVhdMode" ] && [ "${OS_SKU,,}" = "ubuntu" ]; then
		if [ "${OS_VERSION}" = "20.04" ] || [ "${ENABLE_FIPS,,}" = "true" ]; then
			echo "OS_VERSION: ${OS_VERSION}, ENABLE_FIPS: ${ENABLE_FIPS,,}, will use token for UA attachment"
			if [ -z "${UA_TOKEN}" ]; then
				echo "UA_TOKEN must be provided when building SKUs which require ESM"
				exit 1
			fi
		else
			echo "UA_TOKEN not used for ubuntu 20.04, and FIPS"
			UA_TOKEN="notused"
		fi
	else
		echo "UA_TOKEN only used for Ubuntu"
		UA_TOKEN="notused"
	fi
}

function resolve_security_type_feature() {
	if [ "${ENABLE_TRUSTED_LAUNCH,,}" = "true" ]; then
		# TODO: remove once all relevant images have been updated to TrustedLaunchSupported
		# Note that ordering matters here - ENABLE_TRUSTED_LAUNCH -> TrustedLaunch takes precedence over TRUSTED_LAUNCH_SUPPORTED -> TrustedLaunchSupported
		SECURITY_TYPE_FEATURE="TrustedLaunch"
	elif [ "${TRUSTED_LAUNCH_SUPPORTED,,}" = "true" ]; then
		SECURITY_TYPE_FEATURE="TrustedLaunchSupported"
	elif grep -q "cvm" <<<"$FEATURE_FLAGS"; then
		SECURITY_TYPE_FEATURE="ConfidentialVMSupported"
	else
		SECURITY_TYPE_FEATURE="Standard"
	fi
}

function ensure_sig_image_name_linux() {
	# Ensure the SIG name
	if [ -z "${SIG_GALLERY_NAME}" ]; then
		SIG_GALLERY_NAME="PackerSigGalleryEastUS"
		echo "No input for SIG_GALLERY_NAME was provided, using auto-generated value: ${SIG_GALLERY_NAME}"
	else
		echo "Using provided SIG_GALLERY_NAME: ${SIG_GALLERY_NAME}"
	fi

	if [ -z "${SIG_IMAGE_NAME}" ]; then
		SIG_IMAGE_NAME=$SKU_NAME
		# shellcheck disable=SC3010
		if [ "${IMG_OFFER,,}" = "cbl-mariner" ]; then
			# we need to add a distinction here since we currently use the same image definition names
			# for both azlinux and cblmariner in prod galleries, though we only have one gallery which Packer
			# is configured to deliver images to...
			# shellcheck disable=SC3010
			if [ "${ENABLE_CGROUPV2,,}" = "true" ]; then
				SIG_IMAGE_NAME="AzureLinux${SIG_IMAGE_NAME}"
			else
				SIG_IMAGE_NAME="CBLMariner${SIG_IMAGE_NAME}"
			fi
		elif [ "${IMG_OFFER,,}" = "azure-linux-3" ] && [ "${OS_SKU,,}" != "azurecontainerlinux" ]; then
			# for Azure Linux 3.0, only use AzureLinux prefix.
			# AzureContainerLinux (ACL) shares the azure-linux-3 marketplace offer but its destination
			# SIG image definitions (e.g. aclgen2TL, aclgen2arm64TL) intentionally have no AzureLinux prefix,
			# so it falls through to the no-prefix branch below.
			SIG_IMAGE_NAME="AzureLinux${SIG_IMAGE_NAME}"
		elif [ "${OS_SKU,,}" = "azurelinuxosguard" ]; then
			SIG_IMAGE_NAME="AzureLinuxOSGuard${SIG_IMAGE_NAME}"
		elif grep -q "cvm" <<<"$FEATURE_FLAGS"; then
			if [ "${OS_SKU,,}" != "azurecontainerlinux" ]; then
				SIG_IMAGE_NAME+="Specialized"
			fi
		fi
		echo "No input for SIG_IMAGE_NAME was provided, defaulting to: ${SIG_IMAGE_NAME}"
	else
		echo "Using provided SIG_IMAGE_NAME: ${SIG_IMAGE_NAME}"
	fi
}

function download_windows_json_artifact() {
	filename=$(basename "$WINDOWS_CONTAINERIMAGE_JSON_URL")
	echo "Downloading $filename from wcct storage account using Azure CLI auth"

	# The JSON blob is formatted where each build image name is mapped to its corresponding image URL.
	# For details on the expected format and how to manually retrieve the JSON blob,
	# see: [WINDOWS-CONTAINERIMAGE-JSON.MD](vhdbuilder/packer/WINDOWS-CONTAINERIMAGE-JSON.MD)

	# Parse storage account, container, and blob path from the URL
	# URL format: https://<account>.blob.core.windows.net/<container>/<blob_path>
	local storage_account container blob_path
	storage_account=$(echo "$WINDOWS_CONTAINERIMAGE_JSON_URL" | sed -n 's|https://\([^.]*\)\.blob\.core\.windows\.net/.*|\1|p')
	container=$(echo "$WINDOWS_CONTAINERIMAGE_JSON_URL" | sed -n 's|https://[^/]*/\([^/]*\)/.*|\1|p')
	blob_path=$(echo "$WINDOWS_CONTAINERIMAGE_JSON_URL" | sed -n 's|https://[^/]*/[^/]*/\(.*\)|\1|p')

	echo "Storage account: $storage_account, Container: $container, Blob: $blob_path"

	if az storage blob download \
		--account-name "$storage_account" \
		--container-name "$container" \
		--name "$blob_path" \
		--file "${BUILD_ARTIFACTSTAGINGDIRECTORY}/$filename" \
		--auth-mode login; then
		echo "Successfully downloaded the latest artifact: $filename"
	else
		echo "##vso[task.logissue type=error]Failed to download $filename from storage account $storage_account"
		echo "Error: az storage blob download failed for ${WINDOWS_CONTAINERIMAGE_JSON_URL}"
	fi

	# Parse the json artifact to get the image urls
	echo "Filename: $filename"
	artifact_path="${BUILD_ARTIFACTSTAGINGDIRECTORY}/$filename"
	sudo chmod 600 "$artifact_path"
}

function extract_windows_image_urls() {
	echo "Reading image URLs from $artifact_path"

	local payload_sku="${WINDOWS_SKU}"
	local windows_release container_releases base_image_name image_urls tab

	# Trusted Launch uses the same payload.json entries as the Windows 2025 Gen2 build.
	if [ "${payload_sku}" = "2025-gen2-tl" ]; then
		payload_sku="2025-gen2"
	fi

	case "${payload_sku}" in
	"2022-containerd" | "2022-containerd-gen2")
		windows_release="2022"
		container_releases="2022"
		;;
	"2025" | "2025-gen2")
		windows_release="2025"
		container_releases="2025,2022"
		;;
	*)
		echo "Unsupported WINDOWS_SKU: ${WINDOWS_SKU}"
		return 1
		;;
	esac

	base_image_name="WINDOWS_${windows_release}_BASE_IMAGE_URL"
	case "${payload_sku}" in
	*-gen2*)
		base_image_name="WINDOWS_${windows_release}_GEN2_BASE_IMAGE_URL"
		;;
	esac

	if ! image_urls=$(jq -er \
		--arg base_image_name "$base_image_name" \
		--arg container_releases "$container_releases" '
			(.images | map({key: .name, value: .value}) | from_entries) as $images |
			def image_url($name): $images[$name] // error("missing required image URL: \($name)");
			($container_releases | split(",")) as $releases |
			[
				image_url($base_image_name),
				($releases | map(image_url("WINDOWS_\(.)_NANO_IMAGE_URL")) | join(",")),
				($releases | map(image_url("WINDOWS_\(.)_CORE_IMAGE_URL")) | join(","))
			] | @tsv
		' "$artifact_path"); then
		echo "Failed to read required image URLs for WINDOWS_SKU: ${WINDOWS_SKU}"
		return 1
	fi

	tab=$(printf '\t')
	IFS="$tab" read -r WINDOWS_BASE_IMAGE_URL windows_nanoserver_image_url windows_servercore_image_url <<EOF
$image_urls
EOF
}

function create_windows_storage_account() {
	local mirs_classification_tag="ms-resiliency-classification=Non-Recovery Critical"

	avail=$(az storage account check-name -n "${STORAGE_ACCOUNT_NAME}" -o json | jq -r .nameAvailable)
	if $avail; then
		echo "creating new storage account ${STORAGE_ACCOUNT_NAME}"
		az storage account create \
			-n "$STORAGE_ACCOUNT_NAME" \
			-g "$AZURE_RESOURCE_GROUP_NAME" \
			--sku "Standard_RAGRS" \
			--tags "now=${CREATE_TIME}" "${mirs_classification_tag}" \
			--allow-shared-key-access false \
			--min-tls-version TLS1_2 \
			--location "${AZURE_LOCATION}"
		echo "creating new container system"
		az storage container create --name system "--account-name=${STORAGE_ACCOUNT_NAME}" --auth-mode login
	else
		echo "storage account ${STORAGE_ACCOUNT_NAME} already exists."
	fi

}

function copy_windows_base_image_to_storage_account() {
	echo "Copy Windows base image to ${WINDOWS_IMAGE_URL}"

	export AZCOPY_LOG_LOCATION="$(pwd)/azcopy-log-files/"
	export AZCOPY_JOB_PLAN_LOCATION="$(pwd)/azcopy-job-plan-files/"
	mkdir -p "${AZCOPY_LOG_LOCATION}"
	mkdir -p "${AZCOPY_JOB_PLAN_LOCATION}"

	if ! azcopy copy "${WINDOWS_BASE_IMAGE_URL}" "${WINDOWS_IMAGE_URL}"; then
		# loop through azcopy log files
		set +x
		shopt -s nullglob
		for f in "${AZCOPY_LOG_LOCATION}"/*.log; do
			echo "Azcopy log file: $f"
			# upload the log file as an attachment to vso
			set +x
			echo "##vso[build.uploadlog]$f"

			# print the log file
			echo "----- START LOG $f -----"
			cat "$f"
			echo "----- END LOG $f -----"

			# check if the log file contains any errors
			if grep -q '"level":"Error"' "$f"; then
				echo "log file $f contains errors"
				echo "##vso[task.logissue type=error]Azcopy log file $f contains errors"
			fi
		done
		shopt -u nullglob
		set -x
		exit 1
	fi
}

function create_new_base_image() {
	# https://www.packer.io/plugins/builders/azure/arm#image_url
	# WINDOWS_IMAGE_URL to a custom VHD to use for your base image. If this value is set, image_publisher, image_offer, image_sku, or image_version should not be set.
	WINDOWS_IMAGE_PUBLISHER=""
	WINDOWS_IMAGE_OFFER=""
	WINDOWS_IMAGE_SKU=""
	WINDOWS_IMAGE_VERSION=""

	# Need to use a sig image to create the build VM
	# create a new managed image $IMPORTED_IMAGE_NAME from os disk source $IMPORTED_IMAGE_URL
	echo "Creating new image for imported vhd ${IMPORTED_IMAGE_URL}"
	az image create \
		--resource-group $AZURE_RESOURCE_GROUP_NAME \
		--name $IMPORTED_IMAGE_NAME \
		--source ${IMPORTED_IMAGE_URL} \
		--location $AZURE_LOCATION \
		--hyper-v-generation $HYPERV_GENERATION \
		--os-type ${OS_TYPE}

	# create a gallery image definition $IMPORTED_IMAGE_NAME
	echo "Creating new image-definition for imported image ${IMPORTED_IMAGE_NAME}"
	# Need to specifiy hyper-v-generation to support Gen 2
	az sig image-definition create \
		--resource-group $AZURE_RESOURCE_GROUP_NAME \
		--gallery-name $SIG_GALLERY_NAME \
		--gallery-image-definition $IMPORTED_IMAGE_NAME \
		--location $AZURE_LOCATION \
		--hyper-v-generation $HYPERV_GENERATION \
		--os-type ${OS_TYPE} \
		--publisher microsoft-aks \
		--sku ${WINDOWS_SKU} \
		--offer $IMPORTED_IMAGE_NAME \
		--os-state generalized \
		--description "Imported image for AKS Packer build"

	# create a image version defaulting to 1.0.0 for $IMPORTED_IMAGE_NAME
	echo "Creating new image-version for imported image ${IMPORTED_IMAGE_NAME}"
	az sig image-version create \
		--location $AZURE_LOCATION \
		--resource-group $AZURE_RESOURCE_GROUP_NAME \
		--gallery-name $SIG_GALLERY_NAME \
		--gallery-image-definition $IMPORTED_IMAGE_NAME \
		--gallery-image-version 1.0.0 \
		--managed-image $IMPORTED_IMAGE_NAME

	# Use imported sig image to create the build VM
	WINDOWS_IMAGE_URL=""
	windows_sigmode_source_id="/subscriptions/${SUBSCRIPTION_ID}/resourceGroups/${AZURE_RESOURCE_GROUP_NAME}/providers/Microsoft.Compute/galleries/${SIG_GALLERY_NAME}/images/${IMPORTED_IMAGE_NAME}/versions/1.0.0"
}

function prepare_windows_vhd() {
	local skip_vhd
	skip_vhd=$(jq -r ".WindowsBaseVersions.\"${WINDOWS_SKU}\".skip_vhd // false" <$CDIR/windows/windows_settings.json)
	if [ "${skip_vhd}" = "true" ]; then
		echo "skip_vhd is set to true for ${WINDOWS_SKU}, skipping VHD build."
		echo "##vso[task.setvariable variable=skipping_vhd_build;isOutput=true]true"
		echo "##vso[task.setvariable variable=skipping_vhd_build]true"
		exit 0
	fi
	echo "##vso[task.setvariable variable=skipping_vhd_build;isOutput=true]false"
	echo "##vso[task.setvariable variable=skipping_vhd_build]false"

	echo "Set the base image sku and version from windows_settings.json"

	WINDOWS_IMAGE_SKU=$(jq -r ".WindowsBaseVersions.\"${WINDOWS_SKU}\".base_image_sku" <$CDIR/windows/windows_settings.json)
	WINDOWS_IMAGE_VERSION=$(jq -r ".WindowsBaseVersions.\"${WINDOWS_SKU}\".base_image_version" <$CDIR/windows/windows_settings.json)
	WINDOWS_IMAGE_NAME=$(jq -r ".WindowsBaseVersions.\"${WINDOWS_SKU}\".windows_image_name" <$CDIR/windows/windows_settings.json)
	OS_DISK_SIZE=$(jq -r ".WindowsBaseVersions.\"${WINDOWS_SKU}\".os_disk_size" <$CDIR/windows/windows_settings.json)

	local sku_publisher
	if sku_publisher=$(jq -re ".WindowsBaseVersions.\"${WINDOWS_SKU}\".base_image_publisher" <$CDIR/windows/windows_settings.json); then
		if [ -n "${sku_publisher}" ] && [ "${sku_publisher}" != "null" ]; then
			WINDOWS_IMAGE_PUBLISHER="${sku_publisher}"
		fi
	fi
	local sku_offer
	if sku_offer=$(jq -re ".WindowsBaseVersions.\"${WINDOWS_SKU}\".base_image_offer" <$CDIR/windows/windows_settings.json); then
		if [ -n "${sku_offer}" ] && [ "${sku_offer}" != "null" ]; then
			WINDOWS_IMAGE_OFFER="${sku_offer}"
		fi
	fi

	if [ "null" != "${OS_DISK_SIZE}" ]; then
		echo "Setting os_disk_size_gb to the value in windows-settings.json for ${WINDOWS_SKU}: ${OS_DISK_SIZE}"
		os_disk_size_gb=${OS_DISK_SIZE}
	else
		os_disk_size_gb="30"
	fi

	imported_windows_image_name="${WINDOWS_IMAGE_NAME}-imported-${CREATE_TIME}-${RANDOM}"

	echo "Got base image data: "
	echo "  WINDOWS_IMAGE_PUBLISHER: ${WINDOWS_IMAGE_PUBLISHER}"
	echo "  WINDOWS_IMAGE_OFFER: ${WINDOWS_IMAGE_OFFER}"
	echo "  WINDOWS_IMAGE_SKU: ${WINDOWS_IMAGE_SKU}"
	echo "  WINDOWS_IMAGE_VERSION: ${WINDOWS_IMAGE_VERSION}"
	echo "  WINDOWS_IMAGE_NAME: ${WINDOWS_IMAGE_NAME}"
	echo "  OS_DISK_SIZE: ${OS_DISK_SIZE}"
	echo "  imported_windows_image_name: ${imported_windows_image_name}"

	if [ "${WINDOWS_IMAGE_SKU}" = "null" ]; then
		echo "unsupported windows sku: ${WINDOWS_SKU}"
		exit 1
	fi

	# By default, packer uses marketplace source (image_publisher/offer/sku/version).
	# For VHD imports, we use shared_image_gallery.id (full ARM resource ID).
	# For embargo builds, we use direct_shared_gallery_image_id to source from a 1P shared gallery.
	windows_sigmode_source_id=""
	windows_sigmode_direct_shared_gallery_image_id=""

	local sig_source_gallery_name
	if sig_source_gallery_name=$(jq -re ".WindowsBaseVersions.\"${WINDOWS_SKU}\".sig_source_gallery_name" <$CDIR/windows/windows_settings.json); then
		if [ -n "${sig_source_gallery_name}" ] && [ "${sig_source_gallery_name}" != "null" ]; then
			local sig_image_name="${WINDOWS_IMAGE_SKU}"
			# Use AZURE_LOCATION for gallery queries — PACKER_BUILD_LOCATION may not be normalized yet for Windows
			local gallery_location="${AZURE_LOCATION:-${PACKER_BUILD_LOCATION}}"

			# List latest 3 available versions for this image in the shared gallery
			echo "  Latest 3 available versions in gallery:"
			az sig image-version list-shared \
				--gallery-unique-name "${sig_source_gallery_name}" \
				--gallery-image-definition "${sig_image_name}" \
				--location "${gallery_location}" \
				--shared-to tenant \
				--query "[-3:].name" -o tsv | while read -r ver; do
				echo "    - ${ver}"
			done

			# Resolve version dynamically if base_image_version is empty
			if [ -z "${WINDOWS_IMAGE_VERSION}" ] || [ "${WINDOWS_IMAGE_VERSION}" = "null" ]; then
				echo "base_image_version is empty, resolving latest from shared gallery ${sig_source_gallery_name}/${sig_image_name}..."
				WINDOWS_IMAGE_VERSION=$(az sig image-version list-shared \
					--gallery-unique-name "${sig_source_gallery_name}" \
					--gallery-image-definition "${sig_image_name}" \
					--location "${gallery_location}" \
					--shared-to tenant \
					--query "sort_by(@, &name)[-1].name" -o tsv)
				if [ -z "${WINDOWS_IMAGE_VERSION}" ]; then
					echo "ERROR: Failed to resolve latest image version from gallery ${sig_source_gallery_name}/${sig_image_name}"
					exit 1
				fi
				echo "Resolved base_image_version: ${WINDOWS_IMAGE_VERSION}"
			fi

			windows_sigmode_direct_shared_gallery_image_id="/SharedGalleries/${sig_source_gallery_name}/Images/${sig_image_name}/Versions/${WINDOWS_IMAGE_VERSION}"
			# Clear marketplace and raw VHD source fields — packer requires exactly one source type
			WINDOWS_IMAGE_URL=""
			WINDOWS_BASE_IMAGE_URL=""
			WINDOWS_IMAGE_PUBLISHER=""
			WINDOWS_IMAGE_OFFER=""
			WINDOWS_IMAGE_SKU=""
			WINDOWS_IMAGE_VERSION=""
			echo "Using direct shared gallery source:"
			echo "  ID: ${windows_sigmode_direct_shared_gallery_image_id}"

		fi
	fi

	# default: build VHD images from a marketplace base image
	export AZCOPY_AUTO_LOGIN_TYPE="AZCLI" # use AZCLI for AzCopy authentication
	export AZCOPY_LOG_LOCATION="$(pwd)/azcopy-log-files/"
	export AZCOPY_JOB_PLAN_LOCATION="$(pwd)/azcopy-job-plan-files/"
	mkdir -p "${AZCOPY_LOG_LOCATION}"
	mkdir -p "${AZCOPY_JOB_PLAN_LOCATION}"

	if [ -n "${WINDOWS_CONTAINERIMAGE_JSON_URL}" ]; then
		echo "VALID IMAGE URL: ${WINDOWS_CONTAINERIMAGE_JSON_URL}"
		download_windows_json_artifact
		extract_windows_image_urls
	else
		# If USE_CONTAINER_URLS_FROM_JSON is not true, fall back to default URLs
		echo "Falling back to default Windows image URLs"
	fi

	# Check if base, nano, and servercore urls are set
	if [ -n "${windows_nanoserver_image_url}" ] && [ -n "${windows_servercore_image_url}" ] && [ -n "${WINDOWS_BASE_IMAGE_URL}" ]; then
		echo "All Windows image URLs are set."
	else
		echo "At least one of the Windows image URLs are not set:"
	fi
		echo "  Windows base image URL: ${WINDOWS_BASE_IMAGE_URL}"
		echo "  Windows Nano Server image URL: ${windows_nanoserver_image_url}"
		echo "  Windows Server Core image URL: ${windows_servercore_image_url}"

	# build from a pre-supplied VHD blob a.k.a. external raw VHD
	if [ -n "${WINDOWS_BASE_IMAGE_URL}" ]; then
		echo "WINDOWS_BASE_IMAGE_URL is set in pipeline variable to ${WINDOWS_BASE_IMAGE_URL}"

		STORAGE_ACCOUNT_NAME="aksimages${CREATE_TIME}$RANDOM"
		echo "storage name: ${STORAGE_ACCOUNT_NAME}"

		IMPORTED_IMAGE_NAME=$imported_windows_image_name
		IMPORTED_IMAGE_URL="https://${STORAGE_ACCOUNT_NAME}.blob.core.windows.net/system/${IMPORTED_IMAGE_NAME}.vhd"

		create_windows_storage_account

		WINDOWS_IMAGE_URL=${IMPORTED_IMAGE_URL}

		copy_windows_base_image_to_storage_account

		create_new_base_image
	fi

	# Set nanoserver image url if the pipeline variable is set and the parameter is not already set
	if [ -n "${WINDOWS_NANO_IMAGE_URL}" ] && [ -z "${windows_nanoserver_image_url}" ]; then
		echo "WINDOWS_NANO_IMAGE_URL is set in pipeline variables"
		windows_nanoserver_image_url="${WINDOWS_NANO_IMAGE_URL}"
	fi

	# Set servercore image url if the pipeline variable is set and the parameter is not already set
	if [ -n "${WINDOWS_CORE_IMAGE_URL}" ] && [ -z "${windows_servercore_image_url}" ]; then
		echo "WINDOWS_CORE_IMAGE_URL is set in pipeline variables"
		windows_servercore_image_url="${WINDOWS_CORE_IMAGE_URL}"
	fi

	# Set windows private packages url if the pipeline variable is set
	if [ -n "${WINDOWS_PRIVATE_PACKAGES_URL}" ]; then
		echo "WINDOWS_PRIVATE_PACKAGES_URL is set in pipeline variables"
		windows_private_packages_url="${WINDOWS_PRIVATE_PACKAGES_URL}"
	fi
}

function ensure_sig_trusted_launch_supported() {
	local definition_id="$1"
	local api_version="2024-03-03"
	local definition
	if ! definition=$(az resource show --ids "${definition_id}" --api-version "${api_version}" -o json); then
		echo "Failed to read image definition ${definition_id} for Trusted Launch support" >&2
		return 1
	fi

	local security_type
	security_type=$(jq -r '(.properties.features // []) | map(select(.name == "SecurityType")) | .[0].value // ""' <<<"${definition}")
	if [ "${security_type}" = "TrustedLaunchSupported" ]; then
		# Existing staging definitions may advertise support without a version boundary.
		if ! jq -e --arg version "${SIG_IMAGE_VERSION:-}" '
			def gallery_version:
				if type == "string" and test("^[0-9]+\\.[0-9]+\\.[0-9]+$") then
					split(".") | map(tonumber) |
					if all(.[]; . <= 2147483647) then . else error("gallery version component out of range") end
				else error("invalid gallery image version") end;
			(.properties.features | map(select(.name == "SecurityType")) | .[0].startsAtVersion) as $start
			| if $start == null then true
			  else ($start | gallery_version) <= ($version | gallery_version) end
		' <<<"${definition}" >/dev/null; then
			echo "Image definition ${definition_id} cannot support build version ${SIG_IMAGE_VERSION:-}: invalid or newer Trusted Launch boundary" >&2
			return 1
		fi
		return 0
	fi
	if [ "$(jq -r '.properties.hyperVGeneration' <<<"${definition}")" != "V2" ]; then
		echo "Image definition ${definition_id} must be Gen2 to support Trusted Launch" >&2
		return 1
	fi

	local features
	features=$(jq -c --arg version "${SIG_IMAGE_VERSION:?SIG_IMAGE_VERSION is required to update Trusted Launch support}" '
		((.properties.features // []) | map(select(.name != "SecurityType")))
		+ [{name: "SecurityType", value: "TrustedLaunchSupported", startsAtVersion: $version}]
	' <<<"${definition}") || return 1
	echo "Updating image definition ${definition_id} to TrustedLaunchSupported from version ${SIG_IMAGE_VERSION}"
	if ! definition=$(az resource update --ids "${definition_id}" --api-version "${api_version}" \
		--set properties.allowUpdateImage=true "properties.features=${features}" \
		--remove properties.provisioningState -o json); then
		echo "Failed to update Trusted Launch support for ${definition_id}" >&2
		return 1
	fi
	if ! jq -e --arg version "${SIG_IMAGE_VERSION}" '.properties.provisioningState == "Succeeded" and
		any(.properties.features[]; .name == "SecurityType" and .value == "TrustedLaunchSupported" and .startsAtVersion == $version)' \
		<<<"${definition}" >/dev/null; then
		echo "Image definition ${definition_id} did not converge to TrustedLaunchSupported from version ${SIG_IMAGE_VERSION}" >&2
		return 1
	fi
}

function ensure_sig_vhd_exists() {
	echo "SIG existence checking for $MODE"
	local supported_features="DiskControllerTypes=SCSI,NVMe SecurityType=TrustedLaunchSupported"

	is_need_create=true
	state=$(az sig show --resource-group "${AZURE_RESOURCE_GROUP_NAME}" --gallery-name "${SIG_GALLERY_NAME}" | jq -r '.provisioningState') || state=""

	# {
	#   "description": null,
	#   "id": "/subscriptions/xxx/resourceGroups/xxx/providers/Microsoft.Compute/galleries/WSGallery240719",
	#   "identifier": {
	#     "uniqueName": "xxx-WSGALLERY240719"
	#   },
	#   "location": "eastus",
	#   "name": "WSGallery240719",
	#   "provisioningState": "Failed",
	#   "resourceGroup": "xxx",
	#   "sharingProfile": null,
	#   "sharingStatus": null,
	#   "softDeletePolicy": null,
	#   "tags": {},
	#   "type": "Microsoft.Compute/galleries"
	# }
	if [ -n "$state" ]; then
		echo "Gallery ${SIG_GALLERY_NAME} exists in the resource group ${AZURE_RESOURCE_GROUP_NAME} location ${AZURE_LOCATION}"

		if [ $state = "Failed" ]; then
			echo "Gallery ${SIG_GALLERY_NAME} is in a failed state, deleting and recreating"

			image_defs=$(az sig image-definition list -g ${AZURE_RESOURCE_GROUP_NAME} -r ${SIG_GALLERY_NAME} | jq -r '.[] | select(.osType == "Windows").name')
			for image_definition in $image_defs; do
				echo "Finding sig image versions associated with ${image_definition} in gallery ${SIG_GALLERY_NAME}"
				image_versions=$(az sig image-version list -g ${AZURE_RESOURCE_GROUP_NAME} -r ${SIG_GALLERY_NAME} -i ${image_definition} | jq -r '.[].name')
				for image_version in $image_versions; do
					echo "Deleting sig image-version ${image_version} ${image_definition} from gallery ${SIG_GALLERY_NAME} rg ${AZURE_RESOURCE_GROUP_NAME}"
					az sig image-version delete -e $image_version -i ${image_definition} -r ${SIG_GALLERY_NAME} -g ${AZURE_RESOURCE_GROUP_NAME} --no-wait false
				done
				image_versions=$(az sig image-version list -g ${AZURE_RESOURCE_GROUP_NAME} -r ${SIG_GALLERY_NAME} -i ${image_definition} | jq -r '.[].name')
				echo "image versions are $image_versions"
				if [ -z "${image_versions}" ]; then
					echo "Deleting sig image-definition ${image_definition} from gallery ${SIG_GALLERY_NAME} rg ${AZURE_RESOURCE_GROUP_NAME}"
					az sig image-definition delete --gallery-image-definition ${image_definition} -r ${SIG_GALLERY_NAME} -g ${AZURE_RESOURCE_GROUP_NAME} --no-wait false
				fi
			done
			image_defs=$(az sig image-definition list -g ${AZURE_RESOURCE_GROUP_NAME} -r ${SIG_GALLERY_NAME} | jq -r '.[] | select(.osType == "Windows").name')

			if [ -n "$image_defs" ]; then
				echo $image_defs
			fi

			echo "Deleting gallery ${gallery}"
			az sig delete --resource-group ${AZURE_RESOURCE_GROUP_NAME} --gallery-name ${SIG_GALLERY_NAME} --no-wait false

			is_need_create=true
		else
			echo "Gallery ${SIG_GALLERY_NAME} is in a $state state"
			is_need_create=false
		fi
	fi

	if $is_need_create; then
		echo "Creating gallery ${SIG_GALLERY_NAME} in the resource group ${AZURE_RESOURCE_GROUP_NAME} location ${AZURE_LOCATION}"
		az sig create --resource-group ${AZURE_RESOURCE_GROUP_NAME} --gallery-name ${SIG_GALLERY_NAME} --location ${AZURE_LOCATION}
	fi

	id=$(az sig image-definition show \
		--resource-group ${AZURE_RESOURCE_GROUP_NAME} \
		--gallery-name ${SIG_GALLERY_NAME} \
		--gallery-image-definition ${SIG_IMAGE_NAME}) || id=""
	if [ -z "$id" ]; then
		echo "Creating image definition ${SIG_IMAGE_NAME} in gallery ${SIG_GALLERY_NAME} resource group ${AZURE_RESOURCE_GROUP_NAME}"
		# The following conditionals do not require NVMe tagging on disk controller type
		# shellcheck disable=SC3010,SC3014
		if [[ ${ARCHITECTURE,,} == "arm64" ]] || grep -q "cvm" <<<"$FEATURE_FLAGS" || [[ ${HYPERV_GENERATION} == "V1" ]]; then
			if [ "${ARCHITECTURE,,}" = "arm64" ]; then
				# This path must be used for images that are built on VMs with TrustedLaunch enabled (e.g. images that ONLY are designed to run on VMs with TrustedLaunch enabled).
				# At the time of writing, all "TL" images are built using the "Standard" security type, and thus can be snapshotted into image definitions with the "TrustedLaunchSupported" security type.
				# TODO: revisit whether we can remove this image definition creation path if we plan on continuing to always build trusted launch capable images on standard VMs.
				if [ "${ENABLE_TRUSTED_LAUNCH,,}" = "true" ]; then
					az sig image-definition create \
						--resource-group ${AZURE_RESOURCE_GROUP_NAME} \
						--gallery-name ${SIG_GALLERY_NAME} \
						--gallery-image-definition ${SIG_IMAGE_NAME} \
						--publisher microsoft-aks \
						--offer ${SIG_GALLERY_NAME} \
						--sku ${SIG_IMAGE_NAME} \
						--os-type ${OS_TYPE} \
						--hyper-v-generation ${HYPERV_GENERATION} \
						--location ${AZURE_LOCATION} \
						--architecture Arm64 \
						--features "DiskControllerTypes=SCSI,NVMe SecurityType=TrustedLaunch"
				elif [ "${TRUSTED_LAUNCH_SUPPORTED,,}" = "true" ]; then
					az sig image-definition create \
						--resource-group ${AZURE_RESOURCE_GROUP_NAME} \
						--gallery-name ${SIG_GALLERY_NAME} \
						--gallery-image-definition ${SIG_IMAGE_NAME} \
						--publisher microsoft-aks \
						--offer ${SIG_GALLERY_NAME} \
						--sku ${SIG_IMAGE_NAME} \
						--os-type ${OS_TYPE} \
						--hyper-v-generation ${HYPERV_GENERATION} \
						--location ${AZURE_LOCATION} \
						--architecture Arm64 \
						--features "${supported_features}"
				else
					az sig image-definition create \
						--resource-group ${AZURE_RESOURCE_GROUP_NAME} \
						--gallery-name ${SIG_GALLERY_NAME} \
						--gallery-image-definition ${SIG_IMAGE_NAME} \
						--publisher microsoft-aks \
						--offer ${SIG_GALLERY_NAME} \
						--sku ${SIG_IMAGE_NAME} \
						--os-type ${OS_TYPE} \
						--hyper-v-generation ${HYPERV_GENERATION} \
						--location ${AZURE_LOCATION} \
						--architecture Arm64 \
						--features "DiskControllerTypes=SCSI,NVMe"
				fi
			elif [ "${OS_SKU,,}" = "azurecontainerlinux" ] && grep -q "cvm" <<<"$FEATURE_FLAGS"; then
				az sig image-definition create \
					--resource-group ${AZURE_RESOURCE_GROUP_NAME} \
					--gallery-name ${SIG_GALLERY_NAME} \
					--gallery-image-definition ${SIG_IMAGE_NAME} \
					--publisher microsoft-aks \
					--offer ${SIG_GALLERY_NAME} \
					--sku ${SIG_IMAGE_NAME} \
					--os-type ${OS_TYPE} \
					--hyper-v-generation ${HYPERV_GENERATION} \
					--location ${AZURE_LOCATION} \
					--os-state Generalized \
					--features "DiskControllerTypes=SCSI,NVMe SecurityType=TrustedLaunchAndConfidentialVmSupported"
			elif grep -q "cvm" <<<"$FEATURE_FLAGS"; then
				az sig image-definition create \
					--resource-group ${AZURE_RESOURCE_GROUP_NAME} \
					--gallery-name ${SIG_GALLERY_NAME} \
					--gallery-image-definition ${SIG_IMAGE_NAME} \
					--publisher microsoft-aks \
					--offer ${SIG_GALLERY_NAME} \
					--sku ${SIG_IMAGE_NAME} \
					--os-type ${OS_TYPE} \
					--hyper-v-generation ${HYPERV_GENERATION} \
					--location ${AZURE_LOCATION} \
					--os-state Specialized \
					--features "SecurityType=ConfidentialVM"
			else
				az sig image-definition create \
					--resource-group ${AZURE_RESOURCE_GROUP_NAME} \
					--gallery-name ${SIG_GALLERY_NAME} \
					--gallery-image-definition ${SIG_IMAGE_NAME} \
					--publisher microsoft-aks \
					--offer ${SIG_GALLERY_NAME} \
					--sku ${SIG_IMAGE_NAME} \
					--os-type ${OS_TYPE} \
					--hyper-v-generation ${HYPERV_GENERATION} \
					--location ${AZURE_LOCATION}
			fi
		else
			# TL can only be enabled on Gen2 VMs, therefore if TL enabled = true, mark features for both TL and NVMe
			# This path must be used for images that are built on VMs with TrustedLaunch enabled (e.g. images that ONLY are designed to run on VMs with TrustedLaunch enabled).
			# At the time of writing, all "TL" images are built using the "Standard" security type, and thus can be snapshotted into image definitions with the "TrustedLaunchSupported" security type.
			# TODO: revisit whether we can remove this image definition creation path if we plan on continuing to always build trusted launch capable images on standard VMs.
			if [ "${ENABLE_TRUSTED_LAUNCH,,}" = "true" ]; then
				az sig image-definition create \
					--resource-group ${AZURE_RESOURCE_GROUP_NAME} \
					--gallery-name ${SIG_GALLERY_NAME} \
					--gallery-image-definition ${SIG_IMAGE_NAME} \
					--publisher microsoft-aks \
					--offer ${SIG_GALLERY_NAME} \
					--sku ${SIG_IMAGE_NAME} \
					--os-type ${OS_TYPE} \
					--hyper-v-generation ${HYPERV_GENERATION} \
					--location ${AZURE_LOCATION} \
					--features "DiskControllerTypes=SCSI,NVMe SecurityType=TrustedLaunch"
			elif [ "${TRUSTED_LAUNCH_SUPPORTED,,}" = "true" ]; then
				az sig image-definition create \
					--resource-group ${AZURE_RESOURCE_GROUP_NAME} \
					--gallery-name ${SIG_GALLERY_NAME} \
					--gallery-image-definition ${SIG_IMAGE_NAME} \
					--publisher microsoft-aks \
					--offer ${SIG_GALLERY_NAME} \
					--sku ${SIG_IMAGE_NAME} \
					--os-type ${OS_TYPE} \
					--hyper-v-generation ${HYPERV_GENERATION} \
					--location ${AZURE_LOCATION} \
					--features "${supported_features}"
			else
				# For vanilla Gen2, mark only NVMe
				az sig image-definition create \
					--resource-group ${AZURE_RESOURCE_GROUP_NAME} \
					--gallery-name ${SIG_GALLERY_NAME} \
					--gallery-image-definition ${SIG_IMAGE_NAME} \
					--publisher microsoft-aks \
					--offer ${SIG_GALLERY_NAME} \
					--sku ${SIG_IMAGE_NAME} \
					--os-type ${OS_TYPE} \
					--hyper-v-generation ${HYPERV_GENERATION} \
					--location ${AZURE_LOCATION} \
					--features DiskControllerTypes=SCSI,NVMe
			fi
		fi
		local create_status=$?
		if [ "${create_status}" -ne 0 ]; then
			return "${create_status}"
		fi
	else
		echo "Image definition ${SIG_IMAGE_NAME} existing in gallery ${SIG_GALLERY_NAME} resource group ${AZURE_RESOURCE_GROUP_NAME}"
		if [ "${MODE}" = "windowsVhdMode" ] &&
			[ "${ENABLE_TRUSTED_LAUNCH,,}" != "true" ] &&
			[ "${TRUSTED_LAUNCH_SUPPORTED,,}" = "true" ]; then
			local definition_id
			definition_id=$(jq -r '.id' <<<"${id}")
			ensure_sig_trusted_launch_supported "${definition_id}" || return 1
		fi
	fi
}
