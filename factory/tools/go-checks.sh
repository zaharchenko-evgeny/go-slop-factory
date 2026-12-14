#!/usr/bin/env sh
# Go checks the developer and reviewer run before they report an outcome.
set -eu
export PATH="/opt/homebrew/bin:$PATH"
# Unset active run and git env vars so tests never leak into the calling run's environment or repo.
for name in $(env | awk -F= '/^(FACTORY_|GIT_)/ { print $1 }'); do
  unset "$name"
done
go vet ./...
go test -race ./...
