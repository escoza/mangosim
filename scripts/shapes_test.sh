# shapes_test.sh: the one shared input-shape spec for the repin/pingate test
# suites (test-only; sourced, never run, by repin_test.sh and
# scripts/pingate_test.sh). Two drivers:
#  - shapes_rows <kind: hex|num> <valid value>: the classic shape rows (exact;
#    length -1/+1 where the length is fixed; prefix and suffix junk; a letter
#    inside; an uppercase letter inside, only when it changes the value; a
#    newline at either end; empty).
#  - shapes_alphabet_rows <filler> <alphabet> <first-class> and
#    shapes_length_rows <filler> <minlen> <maxlen|-> <empty-mode>: the alphabet
#    property. A validator's class is declared ONCE here, as its alphabet and
#    its first-position class, and the driver substitutes every sweep byte
#    (tab, LF, CR, then printable ASCII 0x20-0x7e) at the first, middle and
#    last position of a valid filler, expecting acceptance exactly when the
#    byte is in the alphabet (at the first position: in the first class), and
#    refusal otherwise. The driver REFUSES a filler shorter than 3 chars
#    (review r5: a 2-char filler has no middle position, so the table covered
#    only first and last and a class widened in the middle survived); every
#    call therefore probes 3 distinct positions. The rows never depend on the
#    filler's own bytes, so a
#    probe cannot be silently dropped the way the old conditional
#    uppercase-inside row was (a want whose middle byte was a digit lost the
#    whole row). Lengths are the same property one dimension over: minlen-1
#    and maxlen+1 refused, minlen and maxlen accepted. A validator whose empty
#    value is a documented default (REASON falls back to "trace moved") passes
#    empty-mode skip; its default is asserted where the fallback is tested.
# The five validators that exist today (repin.sh's check_sha, check_seed and
# REASON check; pingate.sh's <seed> and <want>) are all driven from these two
# drivers. Nothing forces a NEW validator to call them; a new validator adds
# one shapes_*_rows call per suite that consumes it, and the drivers refuse a
# filler outside the declared class so a vacuous call fails loudly.
# Rows land in the parallel arrays SHAPES_L (labels), SHAPES_V (values) and,
# for the property drivers, SHAPES_E (accept|reject).
shapes_rows() { # <kind: hex|num> <valid value>: fills SHAPES_L/SHAPES_V;
  # returns 1 if the table is vacuous
  local kind=$1 v=$2 nl=$'\n' i m l
  i=$((${#v} / 2))
  m=${v:$i:1}
  SHAPES_L=(exact)
  SHAPES_V=("$v")
  if [ "$kind" = hex ]; then
    SHAPES_L+=(len-minus-1 len-plus-1)
    SHAPES_V+=("${v%?}" "${v}c")
  fi
  SHAPES_L+=(prefix-junk suffix-junk letter-inside)
  SHAPES_V+=("x$v" "${v}x" "${v:0:$i}z${v:$((i + 1))}")
  if [ "$m" != "${m^}" ]; then
    SHAPES_L+=(uppercase-inside)
    SHAPES_V+=("${v:0:$i}${m^}${v:$((i + 1))}")
  fi
  SHAPES_L+=(nl-before nl-after empty)
  SHAPES_V+=("$nl$v" "$v$nl" "")
  # every non-exact row must differ from the valid value (else it is vacuous)
  for l in "${!SHAPES_L[@]}"; do
    if [ "${SHAPES_L[$l]}" != exact ] && [ "${SHAPES_V[$l]}" = "$v" ]; then
      echo "shapes_test: row ${SHAPES_L[$l]} does not change the value; the table is vacuous" >&2
      return 1
    fi
  done
  # and the table must not shrink: hex has the two length rows (and usually the
  # uppercase one) on top of the 7 every kind gets
  if [ "$kind" = hex ]; then [ "${#SHAPES_L[@]}" -ge 9 ]; else [ "${#SHAPES_L[@]}" -ge 7 ]; fi
}

shapes_sweep_codepoints() { # the sweep bytes as codepoints, one per line:
  # tab, LF, CR, then every printable ASCII byte 0x20-0x7e
  printf '%s\n' 9 10 13
  seq 32 126
}

shapes_in_class() { # <byte> <class-string>: the byte is in the class
  # (case pattern with the byte quoted: literal, no metacharacters)
  case $2 in *"$1"*) return 0 ;; *) return 1 ;; esac
}

shapes_alphabet_rows() { # <filler> <alphabet> <first-class>: fill
  # SHAPES_L/V/E with a row per sweep byte per position; returns 1 if the
  # filler is outside the declared class or the table comes out vacuous
  local filler=$1 alpha=$2 firstc=$3
  local n c v exp idx lab pos nacc=0 nrej=0 nskip=0
  local -a idxs=()
  local last=$(( ${#filler} - 1 )) mid=$(( ${#filler} / 2 ))
  [ "${#filler}" -ge 3 ] ||
    { echo "shapes_test: filler '$filler' is shorter than 3 chars: no middle position, the table would cover first and last only; the driver is vacuous" >&2; return 1; }
  idxs=(0)
  [ "$mid" -ne 0 ] && [ "$mid" -ne "$last" ] && idxs+=("$mid")
  [ "$last" -ne 0 ] && idxs+=("$last")
  # the filler must itself be in the declared class (first byte in the first
  # class), else every accept row would be vacuous
  for ((n = 0; n < ${#filler}; n++)); do
    v=${filler:n:1}
    if ! shapes_in_class "$v" "$alpha" || { [ "$n" -eq 0 ] && ! shapes_in_class "$v" "$firstc"; }; then
      echo "shapes_test: filler byte '$v' is outside the declared class; the driver is vacuous" >&2
      return 1
    fi
  done
  SHAPES_L=() SHAPES_V=() SHAPES_E=()
  while IFS= read -r n; do
    # generate the byte without losing a trailing newline to $()
    v=$(printf '%b' "\\$(printf '%03o' "$n").")
    c=${v%.}
    [ "${#c}" -eq 1 ] || { echo "shapes_test: codepoint $n did not make one byte" >&2; return 1; }
    for idx in "${idxs[@]}"; do
      if [ "$idx" -eq 0 ]; then pos=first
      elif [ "$idx" -eq "$last" ]; then pos=last
      else pos=middle
      fi
      v=${filler:0:idx}$c${filler:idx+1}
      if [ "$idx" -eq 0 ]; then
        if shapes_in_class "$c" "$firstc"; then exp=accept; else exp=reject; fi
      else
        if shapes_in_class "$c" "$alpha"; then exp=accept; else exp=reject; fi
      fi
      if [ "$exp" = accept ] && [ "$v" = "$filler" ]; then
        nskip=$((nskip + 1)) # substituting the byte the filler already has: vacuous
        continue
      fi
      SHAPES_L+=("byte-$(printf '%02x' "$n")-at-$pos")
      SHAPES_V+=("$v")
      SHAPES_E+=("$exp")
      if [ "$exp" = accept ]; then nacc=$((nacc + 1)); else nrej=$((nrej + 1)); fi
    done
  done < <(shapes_sweep_codepoints)
  # a class property with no rejects pins nothing; with no accepts a narrowed
  # class would pass. Hex/num classes need >= 24 rejects and >= 6 accepts;
  # anything less means the sweep or the class string is broken.
  [ "$nrej" -ge 24 ] && [ "$nacc" -ge 6 ] ||
    { echo "shapes_test: alphabet table too weak (accepts=$nacc rejects=$nrej)" >&2; return 1; }
}

shapes_length_rows() { # <filler> <minlen> <maxlen|-> <empty-mode: reject|skip>:
  # fill SHAPES_L/V/E with the length-bound rows: minlen-1 refused (an empty
  # value only when empty-mode=reject), minlen accepted, and for a numeric
  # maxlen both maxlen accepted and maxlen+1 refused. Values stay in the
  # filler's class otherwise (truncated filler, or filler + filler's first
  # byte), so the only defect is the length.
  local filler=$1 minlen=$2 maxlen=$3 emode=$4
  local ext=${filler:0:1}
  SHAPES_L=() SHAPES_V=() SHAPES_E=()
  if [ "$((minlen - 1))" -ge 1 ] || [ "$emode" = reject ]; then
    SHAPES_L+=("len-$((minlen - 1))")
    SHAPES_V+=("${filler:0:$((minlen - 1))}")
    SHAPES_E+=(reject)
  fi
  SHAPES_L+=("len-$minlen")
  SHAPES_V+=("${filler:0:$minlen}")
  SHAPES_E+=(accept)
  if [ "$maxlen" != - ]; then
    # a fixed-length class (minlen == maxlen) would emit the same accept value
    # twice; keep one row, not a duplicate that tests nothing more
    if [ "${filler:0:$maxlen}" != "${filler:0:$minlen}" ]; then
      SHAPES_L+=("len-$maxlen")
      SHAPES_V+=("${filler:0:$maxlen}")
      SHAPES_E+=(accept)
    fi
    SHAPES_L+=("len-$((maxlen + 1))")
    SHAPES_V+=("${filler:0:$maxlen}$ext")
    SHAPES_E+=(reject)
  fi
  [ "${#SHAPES_L[@]}" -ge 2 ] ||
    { echo "shapes_test: length table has ${#SHAPES_L[@]} rows" >&2; return 1; }
}
