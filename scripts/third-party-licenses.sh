#!/bin/sh
# Prints the licences of everything compiled into the tailfix binary. They ask
# to be shipped with it.
set -eu

echo "tailfix includes the software listed below."
printf '\n===== Go standard library =====\n\n'
cat "$(go env GOROOT)/LICENSE"

go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/tailfix | sort -u |
	while read -r module version dir; do
		printf '\n===== %s %s =====\n\n' "$module" "$version"
		found=
		for file in "$dir"/LICENSE* "$dir"/LICENCE* "$dir"/COPYING* "$dir"/NOTICE*; do
			[ -f "$file" ] || continue
			cat "$file"
			found=1
		done
		[ -n "$found" ] || { echo "no licence file for $module" >&2; exit 1; }
	done
