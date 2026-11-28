<!-- doccheck: start=scratch -->
# Fixture chapter

This page proves the glob picks a guide page up.

```sh doccheck
echo hello > out.txt
test "$(cat out.txt)" = hello
```

<!-- doccheck: not run: needs a network -->
```sh
curl https://example.invalid
```

```text
hello
```
