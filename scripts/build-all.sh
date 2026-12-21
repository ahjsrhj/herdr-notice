#!/bin/sh
set -eu

GO="${GO:-go}"
SCRIPT_DIR=$(CDPATH= cd "$(dirname "$0")" && pwd)
ROOT=$(CDPATH= cd "$SCRIPT_DIR/.." && pwd)
DIST_DIR="${DIST_DIR:-$ROOT/dist}"

case "$GO" in
/*) ;;
*)
	if command -v "$GO" >/dev/null 2>&1; then
		GO=$(command -v "$GO")
	fi
	;;
esac
case "$DIST_DIR" in
/*) ;;
*)
	DIST_DIR="$(pwd)/$DIST_DIR"
	;;
esac

if [ ! -d "$ROOT/cmd/herdr-notice" ]; then
	printf 'error: build target %s does not exist\n' "$ROOT/cmd/herdr-notice" >&2
	exit 1
fi

VERSION="${HERDR_NOTICE_VERSION:-${VERSION:-}}"
if [ -z "$VERSION" ]; then
	if command -v git >/dev/null 2>&1 && git -C "$ROOT" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
		VERSION=$(git -C "$ROOT" describe --tags --always --dirty 2>/dev/null || printf 'dev')
	else
		VERSION="dev"
	fi
fi

COMMIT="${COMMIT:-}"
if [ -z "$COMMIT" ]; then
	if command -v git >/dev/null 2>&1 && git -C "$ROOT" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
		COMMIT=$(git -C "$ROOT" rev-parse --short HEAD 2>/dev/null || printf 'unknown')
	else
		COMMIT="unknown"
	fi
fi

BUILD_DATE="${BUILD_DATE:-$(date -u '+%Y-%m-%dT%H:%M:%SZ')}"

case "$VERSION$COMMIT$BUILD_DATE" in
*[[:space:]]*)
	printf 'error: VERSION, COMMIT, and BUILD_DATE must not contain whitespace\n' >&2
	exit 1
	;;
esac

LDFLAGS="-s -w -X main.version=$VERSION -X main.commit=$COMMIT -X main.buildDate=$BUILD_DATE"

mkdir -p "$DIST_DIR"

TARGETS="linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64"
FILES=""

for target in $TARGETS; do
	target_os=${target%/*}
	target_arch=${target#*/}
	ext=""
	if [ "$target_os" = "windows" ]; then
		ext=".exe"
	fi
	name="herdr-notice-$target_os-$target_arch$ext"
	printf 'building %s\n' "$name"
	(
		cd "$ROOT"
		CGO_ENABLED=0 GOOS="$target_os" GOARCH="$target_arch" \
			"$GO" build -trimpath -ldflags "$LDFLAGS" -o "$DIST_DIR/$name" ./cmd/herdr-notice
	)
	FILES="$FILES $name"
done

hash_file() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1"
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1"
	else
		printf 'error: neither sha256sum nor shasum is available\n' >&2
		return 1
	fi
}

CHECKSUMS="$DIST_DIR/checksums.txt"
: >"$CHECKSUMS"
for file in $FILES; do
	hash=$(cd "$DIST_DIR" && hash_file "$file")
	printf '%s\n' "$hash" >>"$CHECKSUMS"
done

printf 'wrote %s\n' "$CHECKSUMS"
