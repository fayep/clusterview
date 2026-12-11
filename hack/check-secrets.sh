#!/usr/bin/env bash
# Fails if any staged file looks like a credential: kubeconfig/env file names, or content with
# private keys, kubeconfig client credentials or bearer tokens. Run by the pre-commit hook.
#
#   hack/check-secrets.sh            (checks the index, i.e. what would be committed)
set -euo pipefail

name_re='(^|/)(\.env(\..*)?|.*kube_?config.*|\.kube/.*)$'
# The kubeconfig field names are split so this file doesn't match its own pattern.
content_re='-----BEGIN ([A-Z]+ )?PRIVATE KEY-----|client-key''-data:|client-certificate''-data:|^[[:space:]]*token:[[:space:]]*[A-Za-z0-9._-]{20,}'

bad=0
while IFS= read -r -d '' f; do
  if grep -qiE "$name_re" <<<"$f"; then
    echo "refusing to commit credential-like file: $f" >&2
    bad=1
    continue
  fi
  if git show ":$f" 2>/dev/null | grep -qE -- "$content_re"; then
    echo "refusing to commit $f: content looks like a private key, client credential or token" >&2
    bad=1
  fi
done < <(git diff --cached --name-only --diff-filter=ACMR -z)
exit "$bad"
