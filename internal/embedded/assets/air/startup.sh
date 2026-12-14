#!/bin/sh
# Air startup: Air runs this after checkout and on every resume. The team setup script beside
# factory.yaml is the one entry point for every surface; Air runs from the repository root, which is
# above a definition kept in a subdirectory.
set -eu

for d in "$PWD" "$PWD"/*/; do
	if [ -f "$d/factory.yaml" ] && [ -f "$d/workflow.yaml" ] && [ -x "$d/factory-setup.sh" ]; then
		exec "$d/factory-setup.sh"
	fi
done
echo "startup: no factory.yaml, workflow.yaml and executable factory-setup.sh under $PWD" >&2
exit 1
