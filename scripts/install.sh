#!/bin/sh
set -eu

tmp_dir=""
tmp_install=""

cleanup() {
	if [ -n "$tmp_dir" ] && [ -d "$tmp_dir" ]; then
		rm -rf "$tmp_dir" 2>/dev/null || true
	fi
	if [ -n "$tmp_install" ] && [ -f "$tmp_install" ]; then
		rm -f "$tmp_install" 2>/dev/null || true
	fi
}

trap cleanup 0
trap 'exit 130' INT
trap 'exit 143' TERM

die() {
	printf 'herdr-notice install: error: %s\n' "$*" >&2
	exit 1
}

warn() {
	printf 'herdr-notice install: warning: %s\n' "$*" >&2
}

usage() {
	cat <<'EOF'
Install herdr-notice for Linux or macOS.

Usage:
  curl -fsSL <install.sh URL> | sh
  curl -fsSL <install.sh URL> | sh -s -- --no-init
  curl -fsSL <install.sh URL> | sh -s -- --force
  curl -fsSL <install.sh URL> | sh -s -- --version v0.1.0

Environment:
  HERDR_NOTICE_REPO           GitHub owner/repo or release base URL
  HERDR_NOTICE_VERSION        Release tag; defaults to latest
  HERDR_NOTICE_FORCE          Set to 1 to reinstall even if already current
  HERDR_NOTICE_DOWNLOAD_URL   Explicit asset URL (supports {os}, {arch}, {version})
  HERDR_NOTICE_LOCAL_BIN      Local executable or archive to install
  HERDR_NOTICE_INSTALL_DIR    Installation directory (default: ~/.local/bin)
  HERDR_NOTICE_NO_INIT        Set to 1 to skip the init wizard
  HERDR_NOTICE_SHA256         Expected SHA-256 for the downloaded asset
  HERDR_NOTICE_CHECKSUM_URL   URL of a checksums.txt/SHA256SUMS file
EOF
}

as_bool() {
	case "$1" in
	1 | [Tt][Rr][Uu][Ee] | [Yy][Ee][Ss] | [Oo][Nn])
		printf '1'
		;;
	*)
		printf '0'
		;;
	esac
}

no_init="${HERDR_NOTICE_NO_INIT:-0}"
force="${HERDR_NOTICE_FORCE:-0}"
version="${HERDR_NOTICE_VERSION:-}"
while [ "$#" -gt 0 ]; do
	case "$1" in
	--no-init)
		no_init=1
		;;
	--force)
		force=1
		;;
	--version)
		[ "$#" -ge 2 ] || die "--version requires a value"
		version=$2
		shift
		;;
	--version=*)
		version=${1#--version=}
		;;
	-h | --help)
		usage
		exit 0
		;;
	*)
		die "unknown argument: $1"
		;;
	esac
	shift
done
no_init=$(as_bool "$no_init")
force=$(as_bool "$force")

fetch_to() {
	fetch_url=$1
	fetch_dest=$2
	if [ -f "$fetch_url" ]; then
		cp "$fetch_url" "$fetch_dest"
		return 0
	fi
	case "$fetch_url" in
	http://* | https://* | file://*)
		if command -v curl >/dev/null 2>&1; then
			curl -fsSL --retry 3 --connect-timeout 10 -o "$fetch_dest" "$fetch_url"
		elif command -v wget >/dev/null 2>&1; then
			wget -q -O "$fetch_dest" "$fetch_url"
		else
			die "curl or wget is required to download herdr-notice"
		fi
		;;
	*)
		return 1
		;;
	esac
}

fetch_github_release() {
	github_url=$1
	github_dest=$2
	github_token="${GH_TOKEN:-${GITHUB_TOKEN:-}}"
	if command -v curl >/dev/null 2>&1; then
		if [ -n "$github_token" ]; then
			curl -fsSL --retry 3 --connect-timeout 10 \
				-A 'herdr-notice-installer' \
				-H 'Accept: application/vnd.github+json' \
				-H "Authorization: Bearer $github_token" \
				-o "$github_dest" "$github_url"
		else
			curl -fsSL --retry 3 --connect-timeout 10 \
				-A 'herdr-notice-installer' \
				-H 'Accept: application/vnd.github+json' \
				-o "$github_dest" "$github_url"
		fi
	elif command -v wget >/dev/null 2>&1; then
		if [ -n "$github_token" ]; then
			wget -q --user-agent='herdr-notice-installer' \
				--header='Accept: application/vnd.github+json' \
				--header="Authorization: Bearer $github_token" \
				-O "$github_dest" "$github_url"
		else
			wget -q --user-agent='herdr-notice-installer' \
				--header='Accept: application/vnd.github+json' \
				-O "$github_dest" "$github_url"
		fi
	else
		return 1
	fi
}

parse_release_tag() {
	sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$1" | sed -n '1p'
}

parse_release_url_tag() {
	case "$1" in
	*"/releases/tag/"*)
		;;
	*)
		return 0
		;;
	esac
	release_url_tag=${1#*"/releases/tag/"}
	release_url_tag=${release_url_tag%%[?#]*}
	release_url_tag=${release_url_tag%%/*}
	case "$release_url_tag" in
	"" | *[[:space:]]*)
		;;
	*)
		printf '%s\n' "$release_url_tag"
		;;
	esac
}

resolve_latest_version() {
	resolve_repo_slug=$1
	resolve_latest_url="https://github.com/$resolve_repo_slug/releases/latest"
	resolve_tag=""

	if command -v curl >/dev/null 2>&1; then
		resolve_target=$(curl -fsSL --retry 2 --connect-timeout 10 --max-time 30 \
			-A 'herdr-notice-installer' \
			-o /dev/null -w '%{url_effective}' "$resolve_latest_url" 2>/dev/null) ||
			resolve_target=""
		resolve_tag=$(parse_release_url_tag "$resolve_target")
	fi

	if [ -z "$resolve_tag" ] && command -v wget >/dev/null 2>&1; then
		resolve_headers=$(wget -S --max-redirect=0 --timeout=20 --tries=1 \
			--user-agent='herdr-notice-installer' \
			-O /dev/null "$resolve_latest_url" 2>&1) || true
		resolve_location=$(printf '%s\n' "$resolve_headers" | awk '
			tolower($1) == "location:" {
				sub(/^[^:]*:[[:space:]]*/, "")
				sub(/\r$/, "")
				print
				exit
			}
		')
		resolve_tag=$(parse_release_url_tag "$resolve_location")
	fi

	if [ -n "$resolve_tag" ]; then
		printf '%s\n' "$resolve_tag"
		return 0
	fi

	resolve_api_file="$tmp_dir/release.json"
	if fetch_github_release \
		"https://api.github.com/repos/$resolve_repo_slug/releases/latest" \
		"$resolve_api_file"; then
		resolve_tag=$(parse_release_tag "$resolve_api_file")
	fi
	case "$resolve_tag" in
	"" | *[[:space:]]* | */*)
		;;
	*)
		printf '%s\n' "$resolve_tag"
		return 0
		;;
	esac
	return 1
}

validate_version() {
	case "$1" in
	"" | latest)
		;;
	*[[:space:]]* | */*)
		die "invalid release version: $1"
		;;
	esac
}

normalize_version() {
	printf '%s' "$1" | sed 's/^[vV]//'
}

installed_version_at() {
	installed_output=$("$1" version 2>/dev/null) || return 1
	printf '%s\n' "$installed_output" | awk '
		/^version:[[:space:]]*/ {
			sub(/^version:[[:space:]]*/, "")
			print
			exit
		}
	'
}

expand_url() {
	expand_input=$1
	expand_version=${version:-latest}
	printf '%s' "$expand_input" | sed \
		-e "s|{os}|$os|g" \
		-e "s|{arch}|$arch|g" \
		-e "s|{version}|$expand_version|g" \
		-e "s|{ext}||g"
}

sha256_file() {
	hash_input=$1
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$hash_input" | awk '{print $1}'
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$hash_input" | awk '{print $1}'
	elif command -v openssl >/dev/null 2>&1; then
		openssl dgst -sha256 "$hash_input" | awk '{print $NF}'
	else
		die "no SHA-256 tool found (need sha256sum, shasum, or openssl)"
	fi
}

verify_sha256() {
	verify_file=$1
	verify_expected=$2
	verify_expected=$(printf '%s' "$verify_expected" | tr '[:upper:]' '[:lower:]')
	case "$verify_expected" in
	"" | *[!0-9a-f]*)
		die "invalid SHA-256 value for ${verify_file##*/}"
		;;
	esac
	if [ "${#verify_expected}" -ne 64 ]; then
		die "invalid SHA-256 length for ${verify_file##*/}"
	fi
	verify_actual=$(sha256_file "$verify_file" | tr '[:upper:]' '[:lower:]')
	if [ "$verify_actual" != "$verify_expected" ]; then
		die "SHA-256 mismatch for ${verify_file##*/} (expected $verify_expected, got $verify_actual)"
	fi
}

lookup_checksum() {
	lookup_file=$1
	lookup_asset=$2
	awk -v asset="$lookup_asset" '
		NF >= 2 && ($2 == asset || $2 == "*" asset) {
			print tolower($1)
			exit
		}
	' "$lookup_file"
}

validate_archive() {
	validate_file=$1
	validate_list="$tmp_dir/archive.list"
	case "$validate_file" in
	*.tar.gz | *.tgz)
		command -v tar >/dev/null 2>&1 || die "tar is required to extract ${validate_file##*/}"
		tar -tzf "$validate_file" >"$validate_list" || die "cannot read archive: ${validate_file##*/}"
		;;
	*.zip)
		command -v unzip >/dev/null 2>&1 || die "unzip is required to extract ${validate_file##*/}"
		unzip -Z1 "$validate_file" >"$validate_list" || die "cannot read archive: ${validate_file##*/}"
		;;
	*)
		die "unsupported archive format: ${validate_file##*/}"
		;;
	esac
	while IFS= read -r entry; do
		case "$entry" in
		/* | ../* | */../* | */.. | ..)
			die "archive contains unsafe path: $entry"
			;;
		esac
	done <"$validate_list"
}

extract_archive() {
	extract_file=$1
	extract_dir="$tmp_dir/extract"
	mkdir -p "$extract_dir"
	case "$extract_file" in
	*.tar.gz | *.tgz)
		tar -xzf "$extract_file" -C "$extract_dir"
		;;
	*.zip)
		unzip -q "$extract_file" -d "$extract_dir"
		;;
	*)
		die "unsupported archive format: ${extract_file##*/}"
		;;
	esac
}

find_extracted_binary() {
	find_root=$1
	for candidate_name in "herdr-notice-$os-$arch" "herdr-notice"; do
		find_result=$(find "$find_root" -type f -name "$candidate_name" -print | sed -n '1p')
		if [ -n "$find_result" ]; then
			return 0
		fi
	done
	return 1
}

install_binary() {
	install_source=$1
	mkdir -p "$install_dir" || die "cannot create install directory: $install_dir"
	tmp_install="$install_dir/.herdr-notice.$$.tmp"
	cp "$install_source" "$tmp_install" || die "cannot stage binary at $tmp_install"
	chmod 0755 "$tmp_install" || die "cannot make binary executable"
	mv -f "$tmp_install" "$install_path" || die "cannot replace $install_path"
	tmp_install=""
}

uname_s=$(uname -s)
case "$uname_s" in
Linux | linux)
	os=linux
	;;
Darwin | darwin)
	os=darwin
	;;
*)
	die "unsupported operating system: $uname_s (supported: Linux, macOS)"
	;;
esac

uname_m=$(uname -m)
case "$uname_m" in
x86_64 | amd64)
	arch=amd64
	;;
arm64 | aarch64)
	arch=arm64
	;;
*)
	die "unsupported architecture: $uname_m (supported: amd64, arm64)"
	;;
esac

if [ -z "${HOME:-}" ]; then
	die "HOME is not set"
fi

install_dir="${HERDR_NOTICE_INSTALL_DIR:-$HOME/.local/bin}"
case "$install_dir" in
/*) ;;
*)
	install_dir="$(pwd)/$install_dir"
	;;
esac
case "$install_dir" in
/) ;;
*)
	install_dir="${install_dir%/}"
	;;
esac
install_path="$install_dir/herdr-notice"
config_path="${HERDR_NOTICE_CONFIG:-$HOME/.config/herdr-notice/config.toml}"
had_config=0
if [ -f "$config_path" ]; then
	had_config=1
fi

if command -v mktemp >/dev/null 2>&1; then
	tmp_dir=$(mktemp -d "${TMPDIR:-/tmp}/herdr-notice-install.XXXXXX") || die "cannot create temporary directory"
else
	tmp_dir="${TMPDIR:-/tmp}/herdr-notice-install.$$"
	mkdir -p "$tmp_dir" || die "cannot create temporary directory: $tmp_dir"
fi

repo="${HERDR_NOTICE_REPO:-ahjsrhj/herdr-notice}"
custom_url="${HERDR_NOTICE_DOWNLOAD_URL:-}"
local_source=""
local_mode=0
remote_managed=0
release_base=""
custom_base=""
target_version=""
resolved_latest=0

if [ -n "${HERDR_NOTICE_LOCAL_BIN:-}" ]; then
	local_source="$HERDR_NOTICE_LOCAL_BIN"
	local_mode=1
elif [ -n "${HERDR_NOTICE_LOCAL_ARCHIVE:-}" ]; then
	local_source="$HERDR_NOTICE_LOCAL_ARCHIVE"
	local_mode=1
elif [ -n "$custom_url" ]; then
	remote_managed=0
else
	remote_managed=1
fi

if [ "$local_mode" -eq 1 ]; then
	[ -f "$local_source" ] || die "local binary or archive not found: $local_source"
	source_file="$local_source"
	asset_name="${source_file##*/}"
	if [ -n "$version" ] && [ "$version" != "latest" ]; then
		validate_version "$version"
		target_version="$version"
	fi
else
	if [ -n "$custom_url" ]; then
		validate_version "$version"
		download_url=$(expand_url "$custom_url")
		asset_name="${download_url%%\?*}"
		asset_name="${asset_name##*/}"
		[ -n "$asset_name" ] || asset_name="herdr-notice"
		source_file="$tmp_dir/$asset_name"
		case "$download_url" in
		*/*)
			custom_base="${download_url%/*}"
			;;
		esac
		if [ -n "$version" ] && [ "$version" != "latest" ]; then
			target_version="$version"
		fi
	else
		repo_slug=""
		case "$repo" in
		https://github.com/*)
			repo_path="${repo#https://github.com/}"
			repo_path="${repo_path%/}"
			case "$repo_path" in
			*/releases/latest/download)
				repo_slug="${repo_path%/releases/latest/download}"
				;;
			*/releases/download/*)
				repo_slug="${repo_path%%/releases/download/*}"
				embedded_version="${repo_path#*/releases/download/}"
				embedded_version="${embedded_version%%/*}"
				if [ -z "$version" ] || [ "$version" = "latest" ]; then
					version="$embedded_version"
				fi
				;;
			*/releases)
				repo_slug="${repo_path%/releases}"
				;;
			*)
				repo_slug="${repo_path%.git}"
				;;
			esac
			;;
		*://* | /*)
			;;
		*/*)
			repo_slug="${repo%/}"
			;;
		esac

		if [ -n "$repo_slug" ]; then
			if [ -z "$version" ] || [ "$version" = "latest" ]; then
				if version=$(resolve_latest_version "$repo_slug"); then
					validate_version "$version"
					resolved_latest=1
					target_version="$version"
					release_base="https://github.com/$repo_slug/releases/download/$version"
				else
					version=""
					resolved_latest=1
					release_base="https://github.com/$repo_slug/releases/latest/download"
					warn "could not resolve the latest release tag for $repo_slug; downloading directly from $release_base"
				fi
			else
				validate_version "$version"
				target_version="$version"
				release_base="https://github.com/$repo_slug/releases/download/$version"
			fi
		elif [ "${repo#http://}" != "$repo" ] || [ "${repo#https://}" != "$repo" ]; then
			if [ -n "$version" ] && [ "$version" != "latest" ]; then
				validate_version "$version"
				target_version="$version"
				release_base="${repo%/}/$version"
			else
				release_base="${repo%/}"
			fi
		else
			die "invalid repository or release base URL: $repo"
		fi
	fi
fi

installed_version=""
if [ -x "$install_path" ]; then
	installed_version=$(installed_version_at "$install_path" 2>/dev/null || true)
fi
if [ -n "$target_version" ] && [ -n "$installed_version" ] && [ "$force" -ne 1 ]; then
	if [ "$(normalize_version "$installed_version")" = "$(normalize_version "$target_version")" ]; then
		if [ "$resolved_latest" -eq 1 ]; then
			printf 'herdr-notice %s is already the latest version at %s; skipping download\n' \
				"$target_version" "$install_path"
		else
			printf 'herdr-notice %s is already installed at %s; skipping download\n' \
				"$target_version" "$install_path"
		fi
		exit 0
	fi
fi
if [ "$force" -eq 1 ] && [ -n "$target_version" ]; then
	printf 'force reinstalling herdr-notice %s\n' "$target_version"
elif [ -n "$installed_version" ] && [ -n "$target_version" ]; then
	printf 'updating herdr-notice from %s to %s\n' "$installed_version" "$target_version"
fi

if [ "$local_mode" -eq 1 ]; then
	:
elif [ -n "$custom_url" ]; then
	fetch_to "$download_url" "$source_file" || die "failed to download $download_url"
else
	for candidate in \
		"herdr-notice-$os-$arch" \
		"herdr-notice-$os-$arch.tar.gz" \
		"herdr-notice-$os-$arch.tgz" \
		"herdr-notice-$os-$arch.zip"; do
		candidate_url="$release_base/$candidate"
		if fetch_to "$candidate_url" "$tmp_dir/$candidate" >/dev/null 2>&1; then
			asset_name="$candidate"
			download_url="$candidate_url"
			source_file="$tmp_dir/$candidate"
			break
		fi
	done
	[ -n "${source_file:-}" ] || die "failed to download herdr-notice $os/$arch from $release_base"
fi

expected_sha="${HERDR_NOTICE_SHA256:-}"
checksum_url="${HERDR_NOTICE_CHECKSUM_URL:-}"
checksum_file=""

if [ -z "$expected_sha" ]; then
	if [ -n "$checksum_url" ]; then
		checksum_file="$tmp_dir/checksums.txt"
		fetch_to "$checksum_url" "$checksum_file" || die "failed to download checksum file: $checksum_url"
	elif [ "$local_mode" -eq 0 ]; then
		for base in "$release_base" "$custom_base"; do
			[ -n "$base" ] || continue
			for checksum_name in checksums.txt SHA256SUMS; do
				if fetch_to "$base/$checksum_name" "$tmp_dir/checksums.txt" >/dev/null 2>&1; then
					checksum_file="$tmp_dir/checksums.txt"
					break 2
				fi
			done
		done
		if [ -z "$checksum_file" ] && [ -n "$download_url" ]; then
			if fetch_to "${download_url}.sha256" "$tmp_dir/checksums.txt" >/dev/null 2>&1; then
				checksum_file="$tmp_dir/checksums.txt"
			fi
		fi
	fi
fi

if [ -z "$expected_sha" ] && [ -n "$checksum_file" ]; then
	expected_sha=$(lookup_checksum "$checksum_file" "$asset_name")
	if [ -z "$expected_sha" ]; then
		nonempty_lines=$(awk 'NF { count++ } END { print count + 0 }' "$checksum_file")
		if [ "$nonempty_lines" -eq 1 ]; then
			single_hash=$(awk 'NF { print $1; exit }' "$checksum_file")
			case "$single_hash" in
			"" | *[!0-9a-fA-F]*) ;;
			*)
				expected_sha="$single_hash"
				;;
			esac
		fi
	fi
fi

if [ -n "$expected_sha" ]; then
	verify_sha256 "$source_file" "$expected_sha"
else
	case "${HERDR_NOTICE_REQUIRE_CHECKSUM:-0}" in
	1 | [Tt][Rr][Uu][Ee] | [Yy][Ee][Ss])
		die "checksum not found for $asset_name"
		;;
	esac
	if [ "$remote_managed" -eq 1 ]; then
		die "checksum not found for $asset_name"
	fi
	if [ "$local_mode" -eq 0 ]; then
		warn "checksum not available for $asset_name; skipping verification"
	fi
fi

case "$source_file" in
*.tar.gz | *.tgz | *.zip)
	validate_archive "$source_file"
	extract_archive "$source_file"
	find_extracted_binary "$tmp_dir/extract" || die "archive does not contain an expected herdr-notice binary"
	binary_path="$find_result"
	;;
*)
	binary_path="$source_file"
	;;
esac

service_was_running=0
process_was_running=0
if [ -x "$install_path" ]; then
	service_status=$("$install_path" service status 2>/dev/null || true)
	case "$service_status" in
	*"运行中: 是"* | *"运行中：是"* | *"Running: true"* | *"Running: True"*)
		service_was_running=1
		;;
	esac
	if [ "$service_was_running" -eq 0 ] && command -v ps >/dev/null 2>&1; then
		if ps -axww -o command= 2>/dev/null |
			awk -v path="$install_path" '
				index($0, path " run") { found = 1 }
				END { exit(found ? 0 : 1) }
			'; then
			process_was_running=1
		fi
	fi
fi

install_binary "$binary_path"
if [ -n "$target_version" ]; then
	printf 'installed herdr-notice %s to %s\n' "$target_version" "$install_path"
else
	installed_version=$(installed_version_at "$install_path" 2>/dev/null || true)
	if [ -n "$installed_version" ]; then
		printf 'installed herdr-notice %s to %s\n' "$installed_version" "$install_path"
	else
		printf 'installed herdr-notice to %s\n' "$install_path"
	fi
fi

case ":${PATH:-}:" in
*":$install_dir:"*)
	;;
*)
	printf 'herdr-notice install: warning: %s is not on PATH\n' "$install_dir" >&2
	case "${SHELL:-}" in
	*fish)
		printf '  fish_add_path %s\n' "$install_dir" >&2
		;;
	*)
		if [ "$install_dir" = "$HOME/.local/bin" ]; then
			path_value='$HOME/.local/bin'
		else
			path_value="$install_dir"
		fi
		printf '  export PATH="%s:$PATH"\n' "$path_value" >&2
		;;
	esac
	;;
esac

if [ "$had_config" -eq 1 ]; then
	printf 'existing configuration preserved: %s\n' "$config_path"
	if [ "$service_was_running" -eq 1 ] || [ "$process_was_running" -eq 1 ]; then
		if "$install_path" service restart; then
			printf 'restarted the running herdr-notice daemon\n'
		else
			warn "installed the update, but could not restart the running daemon automatically; run: $install_path service restart"
		fi
	fi
	exit 0
fi

if [ "$no_init" -eq 1 ]; then
	printf 'skipped initialization (--no-init or HERDR_NOTICE_NO_INIT=1)\n'
	printf 'run manually: %s init\n' "$install_path"
	exit 0
fi

if ( : </dev/tty >/dev/tty ) 2>/dev/null; then
	"$install_path" init </dev/tty || {
		rc=$?
		printf 'herdr-notice install: error: init failed with exit code %d\n' "$rc" >&2
		exit "$rc"
	}
else
	printf 'no interactive terminal available; skipped initialization\n'
	printf 'run manually: %s init\n' "$install_path"
fi
