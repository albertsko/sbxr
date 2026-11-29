# Exit codes

`sbxr` uses stable exit codes so scripts can distinguish failures without parsing error text.

| Code | Name               | Error code           | Meaning                                                                          |
| ---: | ------------------ | -------------------- | -------------------------------------------------------------------------------- |
|    0 | Success            |                      | The command completed successfully.                                              |
|   64 | Usage error        | `usage`              | Arguments, flags, or required non-interactive input were invalid.                |
|   65 | Config invalid     | `config_invalid`     | Configuration did not parse or validate.                                         |
|   66 | Not found          | `not_found`          | A requested host VM or other named resource does not exist.                      |
|   69 | Daemon unreachable | `daemon_unreachable` | The CLI could not connect to or start the daemon.                                |
|   70 | Assertion failure  | `assertion_failure`  | An internal invariant failed. The process wrote a crash report before exiting.   |
|   73 | Conflict           | `conflict`           | The requested state conflicts with an existing resource, such as a name or port. |
|   77 | Policy denied      | `policy_denied`      | A configured security policy denied the request.                                 |

Daemon JSON-RPC errors carry the value from the "Error code" column in `error.data.code`. Local CLI failures use the same categories.

For `sbxr egress allow --last`, no denied event exits 66. A fixed deny, closed config, unclassified denial without a bound name, or credential safety failure exits 77. Missing credential and container trust reports exit 66. Invalid credential or egress syntax exits 64. Config validation and concurrent config edit failures exit 65 and 73.
