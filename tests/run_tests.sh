#!/usr/bin/env bash
# @@License : MIT
set -eo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
exec "${script_dir}/docker.sh" "$@"
