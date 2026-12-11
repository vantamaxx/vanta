#!/bin/sh
# DEMO/VALIDATION AGENT — not a real coding agent.
#
# Demonstrates the external --agent-cmd contract: copies the reference
# solution for ${AGENTBENCH_LANG:-} / the Track-B choice.
#
# Usage (validation only): copy_reference.sh needs to know where the
# committed references live. Point DEMO_REF_ROOT at src/tools/agentbench/tasks:
#   DEMO_REF_ROOT=$PWD/src/tools/agentbench/tasks \
#     agentbench --agent custom --agent-cmd "<this script> {taskdir} {lang} {phase}" ...
#
# Track B choose phase: writes a deterministic language (vanta if a Vanta
# reference exists for the task, else python) into choice.txt.
# Execute phase: copies reference/solution.{vt,py,rs} to the entrypoint.
set -eu
taskdir=$1
lang=$2
phase=$3
root=${DEMO_REF_ROOT:?set DEMO_REF_ROOT to src/tools/agentbench/tasks}
task=${AGENTBENCH_TASK_ID:?AGENTBENCH_TASK_ID not set}

if [ "$phase" = "choose" ]; then
  if [ -f "$root/$task/reference/solution.vt" ]; then
    printf 'vanta\n' > "$taskdir/choice.txt"
  else
    printf 'python\n' > "$taskdir/choice.txt"
  fi
  exit 0
fi

case "$lang" in
  vanta)  src=solution.vt; dst=solution.vt ;;
  python) src=solution.py; dst=solution.py ;;
  rust)   src=solution.rs; dst=solution.rs ;;
  *) echo "unknown lang: $lang" >&2; exit 1 ;;
esac

if [ -f "$root/$task/reference/$src" ]; then
  cp "$root/$task/reference/$src" "$taskdir/$dst"
else
  echo "no reference for $task/$lang" >&2
  exit 1
fi
