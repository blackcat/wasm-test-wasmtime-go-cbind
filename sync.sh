#!/usr/bin/env bash
# Rebuild the table_component test fixture and sync the compiled .wasm to
# every consumer location in the workspace. The fixture has two consumers
# that historically drifted apart (Go unit tests + TS integration tests),
# so the script also verifies the consumer copies share one sha256 with
# the freshly built artifact.
#
# Run this after any edit to component/wit/ or component/src/.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
COMPONENT_DIR="$SCRIPT_DIR/component"
SRC_WASM="$COMPONENT_DIR/target/wasm32-wasip2/release/table_component.wasm"

# Consumers — extend this list if more places start using the fixture.
CONSUMERS=(
    "/Users/pvyazankin/mictx3/core/platforma/tests/workflow-tengo/wasm-fixture/table_component.wasm"
    "/Users/pvyazankin/mictx3/core/pl/controllers/workflow/internal/testassets/table_component.wasm"
)

echo "==> Building $COMPONENT_DIR"
(cd "$COMPONENT_DIR" && cargo build --release)

if [[ ! -f "$SRC_WASM" ]]; then
    echo "ERROR: expected build output not found at $SRC_WASM" >&2
    exit 1
fi

SRC_SHA="$(shasum -a 256 "$SRC_WASM" | awk '{print $1}')"
SRC_SIZE="$(wc -c < "$SRC_WASM" | tr -d ' ')"
echo "==> Built fixture: $SRC_SIZE bytes, sha256=$SRC_SHA"

for dst in "${CONSUMERS[@]}"; do
    if [[ ! -d "$(dirname "$dst")" ]]; then
        echo "ERROR: consumer directory missing for $dst" >&2
        exit 1
    fi
    cp "$SRC_WASM" "$dst"
    DST_SHA="$(shasum -a 256 "$dst" | awk '{print $1}')"
    if [[ "$DST_SHA" != "$SRC_SHA" ]]; then
        echo "ERROR: sha mismatch after copy to $dst (got $DST_SHA, want $SRC_SHA)" >&2
        exit 1
    fi
    echo "    copied -> $dst"
done

echo "==> All consumers synced."
