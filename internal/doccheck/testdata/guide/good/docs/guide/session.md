<!-- doccheck: start=scratch -->
# Fixture: one shell session

The second block reads what the first one exported.

```sh doccheck
export DOCCHECK_SESSION_PROBE=set-by-the-first-block
```

```sh doccheck
printf '%s\n' "$DOCCHECK_SESSION_PROBE" > out.txt
```
