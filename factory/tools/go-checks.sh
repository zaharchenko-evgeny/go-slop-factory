#!/usr/bin/env bash
# Go checks the developer and reviewer run before they report an outcome.
set -euo pipefail
export PATH="/opt/homebrew/bin:$PATH"
# Unset active run and git env vars so tests never leak into the calling run's FACTORY_OUT or repo.
while IFS='=' read -r name _; do
  case "$name" in
    FACTORY_*|GIT_*) unset "$name" ;;
  esac
done < <(env)
go vet ./...
go test -race ./...
