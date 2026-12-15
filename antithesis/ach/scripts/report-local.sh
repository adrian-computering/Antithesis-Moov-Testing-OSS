#!/bin/sh
# usage: report.sh sdk.jsonl...
jq -c 'select(.antithesis_assert and .antithesis_assert.hit and (.antithesis_assert.condition|not) and .antithesis_assert.assert_type!="sometimes") | {m:.antithesis_assert.message, d:.antithesis_assert.details}' "$@" | cut -c1-900
echo "--- unmet sometimes/reachable:"
jq -rs '[.[].antithesis_assert // empty] | group_by(.message)[] | select((.[0].assert_type=="sometimes" and (any(.hit and .condition)|not)) or (.[0].assert_type=="reachability" and .[0].must_hit and (any(.hit)|not))) | .[0].message' "$@"
