#!/bin/sh
# Builds what the design assistant of the pipeline editor runs in the browser:
# the shell of hardness, its JavaScript host, and the commands of
# cmd/pipeline-check. The versions are those of go.mod.
set -eu

cd "$(dirname "$0")/../.."
out=internal/http/handler/webui/pipeline/assets/assistant
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

find "$out" -mindepth 1 ! -name .gitignore -delete

# A module has no directory until it is downloaded.
go mod download github.com/bornholm/hardness
hardness=$(go list -m -f '{{.Dir}}' github.com/bornholm/hardness)
[ -d "$hardness/web" ]

# The flags of hardness's own build: a reactor, whose memory is capped.
GOOS=wasip1 GOARCH=wasm GOFLAGS= CGO_ENABLED=0 go build -buildvcs=false -buildmode=c-shared -trimpath -ldflags="-s -w" \
	-o "$tmp/hardness.wasm" github.com/bornholm/hardness/cmd/hardness-wasm
go run github.com/bornholm/hardness/scripts/wasm-max-memory -max 512MiB "$tmp/hardness.wasm"
GOOS=wasip1 GOARCH=wasm GOFLAGS= CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags="-s -w" \
	-o "$tmp/pipeline-check.wasm" ./cmd/pipeline-check

# Kept compressed in the binary, and served as is. -n leaves the date out, so
# that the same sources give the same files.
for module in hardness pipeline-check; do
	gzip -9 -n -c "$tmp/$module.wasm" >"$out/$module.wasm.gz"
done
for script in hardness hardness-async hardness-worker opfs remote-commands stores; do
	cp "$hardness/web/$script.js" "$out/"
done

# The notices of what the modules are made of go with them. The Go runtime and
# standard library are under the licence of golang.org/x/text.
{
	GOOS=wasip1 GOARCH=wasm go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}{{end}}{{end}}' \
		./cmd/pipeline-check github.com/bornholm/hardness/cmd/hardness-wasm
} | sort -u >"$tmp/modules"
while read -r module; do
	dir=$(go list -m -f '{{.Dir}}' "$module")
	for notice in "$dir"/LICEN[CS]E* "$dir"/NOTICE* "$dir"/third_party/*/LICEN[CS]E*; do
		[ -f "$notice" ] || continue
		printf '==== %s%s\n\n' "$module" "${notice#"$dir"}"
		cat "$notice"
		echo
	done
done <"$tmp/modules" >"$out/LICENSES.txt"
# The licence of the modified mvdan.cc/sh is a condition of its distribution.
grep -q '^==== github.com/bornholm/hardness/third_party/mvdan-sh/LICENSE$' "$out/LICENSES.txt"
chmod 644 "$out"/*

ls -l "$out" | awk 'NR > 1 { print $5, $9 }'
