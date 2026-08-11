#!/usr/bin/env bash
# tools/lint-dark-bid-vocab.sh
# Fails (exit 1) if the parser-layer dark-bid phrase list and the
# audit-svc rule-layer copy drift apart. Run locally before pushing
# and from CI (the go-test job is a fine place to wire it).
#
# Source of truth lives in two places on purpose:
#   - `backend/services/document-svc/internal/darkbid/darkbid.go`
#   - `backend/services/audit-svc/internal/rules/compliance_rules.go::sharedDarkBidPhrases`
# They can't import each other (would create a service-to-service dep),
# so we lint the literal lists stay equal.

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
PARSER_FILE="$ROOT/backend/services/document-svc/internal/darkbid/darkbid.go"
AUDIT_FILE="$ROOT/backend/services/audit-svc/internal/rules/compliance_rules.go"

for f in "$PARSER_FILE" "$AUDIT_FILE"; do
  [[ -f "$f" ]] || { echo "::error::missing $f"; exit 1; }
done

# Extract the quoted strings inside the two lists. We allow either order
# so the lint is order-independent.
extract() {
  python3 - "$1" <<'PY'
import re,sys
src=open(sys.argv[1]).read()
# grab the first []string{ ... } block that contains quoted Chinese
m=re.search(r"\[\]string\{\s*([\s\S]*?)\s*\}", src)
if not m:
    sys.exit("no []string{...} block found")
inner=m.group(1)
phrases=sorted(set(re.findall(r'"([^"]+)"', inner)))
print("\n".join(phrases))
PY
}

parser_set=$(extract "$PARSER_FILE")
audit_set=$(extract  "$AUDIT_FILE")

if [[ "$parser_set" != "$audit_set" ]]; then
  echo "::error::dark-bid vocab drift between parser and audit-svc"
  diff <(printf '%s\n' "$parser_set") <(printf '%s\n' "$audit_set") || true
  echo
  echo "Update both files to match, then re-run this script."
  exit 1
fi

count=$(printf '%s\n' "$parser_set" | wc -l | tr -d ' ')
echo "OK: $count dark-bid phrases in sync across parser + audit-svc"
