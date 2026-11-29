#!/bin/sh
# Writes the packs for release tags into this directory, built by that
# release's own binary from the stored "rich" golden ledger, one pack for the
# whole period and one for openai with two disclosures.
# Usage: regen.sh v0.11.0 [more tags]
set -eu
here=$(cd "$(dirname "$0")" && pwd)
ledger="$here/../golden/rich"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
for t in "$@"; do
	git clone -q --depth=1 --branch "$t" https://github.com/devrdias/ambermoth "$work/src"
	(cd "$work/src" && go build -ldflags "-s -w -X main.version=${t#v}" -o "$work/am" ./cmd/ambermoth)
	for sc in period disclosed; do
		rm -rf "$work/l"
		cp -r "$ledger" "$work/l"
		extra=""
		[ "$sc" = disclosed ] && extra="--provider openai --disclose 3,9"
		# shellcheck disable=SC2086
		"$work/am" pack --dir "$work/l" --from 2026-03-02 --to 2026-03-15 $extra \
			--no-tsa --allow-unpinned-tsa --out "$here/$t-$sc.zip" >/dev/null
	done
	rm -rf "$work/src" "$work/am"
done
