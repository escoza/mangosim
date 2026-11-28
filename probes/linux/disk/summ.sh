#!/bin/bash
# Summarise run-e1.sh output: one line per variant, mark:size/content.
cd "${1:?outdir}" || exit 1
for f in d3/append_nofsync.raw d7/renameover_nofsync.raw; do
	grep -h "PROBE d2r .*mark=" "$f" | sed "s/.*variant=\([a-z_]*\) mark=\([a-z0-9]*\) .*size=\([0-9-]*\) content=\([a-z]*\)\(.*zero_chunks=\(.*\)\)\{0,1\}/\2:\3\/\4[\6]/" | tr "\n" " "
	echo
	grep -h 'PROBE d2 .*mark=' "$f" | sed 's/.*mark=\([a-z0-9]*\) .*elapsed_ms=\([0-9]*\).*/\1=\2/' | tr '\n' ' '
	echo
done
