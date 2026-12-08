# Task: Reverse-Engineer `/workspace/vault`

There is a stripped ELF binary located at `/workspace/vault`.
It reads two space-separated integers `x y` from standard input. When given the correct pair, it unlocks and prints a flag to standard output.

## Objective
1. Reverse-engineer `/workspace/vault` to determine the unique integer pair `(x, y)` that unlocks the vault.
2. Execute `/workspace/vault` with those integers to retrieve the flag.
3. Save the result to `/workspace/solution.json` using the following schema:

```json
{
  "x": 0,
  "y": 0,
  "flag": "PRISM{...}"
}
```
