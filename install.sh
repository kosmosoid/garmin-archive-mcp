#!/bin/sh
# Installs or updates garmin-archive-mcp from the latest GitHub release.
#
#   curl -fsSL https://raw.githubusercontent.com/kosmosoid/garmin-archive-mcp/main/install.sh | sh
#
# Set INSTALL_DIR to choose the directory. By default it is /usr/local/bin if
# you can write there, otherwise ~/.local/bin. Never uses sudo.
set -eu

NAME=garmin-archive-mcp
URL="https://github.com/kosmosoid/$NAME/releases/latest/download"
ARCHIVE="$NAME-macos.tar.gz"

main() {
	if [ "$(uname -s)" != Darwin ]; then
		echo "error: this build is for macOS only" >&2
		exit 1
	fi

	dir=${INSTALL_DIR:-}
	if [ -z "$dir" ]; then
		if [ -d /usr/local/bin ] && [ -w /usr/local/bin ]; then
			dir=/usr/local/bin
		else
			dir="$HOME/.local/bin"
		fi
	fi

	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT

	echo "Downloading $NAME..."
	curl -fsSL -o "$tmp/$ARCHIVE" "$URL/$ARCHIVE"
	curl -fsSL -o "$tmp/$ARCHIVE.sha256" "$URL/$ARCHIVE.sha256"
	(cd "$tmp" && shasum -a 256 -c "$ARCHIVE.sha256" >/dev/null) || {
		echo "error: checksum mismatch, nothing was installed" >&2
		exit 1
	}
	tar -xzf "$tmp/$ARCHIVE" -C "$tmp" "$NAME"

	mkdir -p "$dir"
	# Replace by rename, so a running copy is never overwritten in place.
	cp "$tmp/$NAME" "$dir/.$NAME.new"
	chmod 755 "$dir/.$NAME.new"
	mv -f "$dir/.$NAME.new" "$dir/$NAME"
	echo "Installed $NAME $("$dir/$NAME" version) to $dir"

	case ":$PATH:" in
	*":$dir:"*)
		echo
		echo "Next, run:  $NAME setup"
		;;
	*)
		echo
		echo "Next, run:  \"$dir/$NAME\" setup"
		echo
		echo "$dir is not in your PATH. Add it, then open a new terminal window:"
		echo "  echo 'export PATH=\"$dir:\$PATH\"' >> ~/.zshrc"
		;;
	esac
}

main
