#!/bin/sh
# Packages that moved to ForgetMeNote Core live only there (docs/architecture.md,
# "ForgetMeNote Core"). A server package with one of their names would be a second
# copy that drifts, so change the package in Core and take the new version instead.
# Each move adds its packages to this list.
set -eu
moved="gitobj durable retrieval llmwire decide memory gitpack notefmt sourcefmt"
status=0
for name in $moved; do
	found=$(find cmd internal -type d -name "$name" 2>/dev/null || true)
	if [ -n "$found" ]; then
		echo "$found: $name lives in ForgetMeNote Core; change it there" >&2
		status=1
	fi
done
exit $status
