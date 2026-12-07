# Exit codes

| Code | Meaning                                                                                                                 |
| ---: | ----------------------------------------------------------------------------------------------------------------------- |
|    0 | The command completed successfully.                                                                                     |
|    1 | A command failed, including invalid arguments, unavailable resources, or a failed `doctor` check.                       |
|   70 | An internal assertion failed. The process writes the assertion and stack to stderr and its crash report when available. |

`sbxr vm exec` and `sbxr vm shell` pass through the guest command's exit code. A failure to connect or
execute uses code `1`. A guest command can return the same numeric code as a CLI error or assertion.

See the [CLI entry point](../cmd/sbxr/main.go), [guest command handling](../cmd/sbxr/exec.go),
and [assertion implementation](../internal/assert/assert.go).
