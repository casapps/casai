# CLI reference

## Global flags

| Flag | Description |
| --- | --- |
| `-h`, `--help` | Show command help. |
| `-v`, `--version` | Show version and build metadata. |
| `--licenses`, `--credits` | Print the embedded source license, binary license, and third-party attributions with version, commit, and build date, without loading preferences. |
| `--debug` | Enable debug logging. |
| `--mode production\|development\|debug` | Select application mode for this start; it does not select the server or native UI persona. |
| `--color auto\|on\|off` | Select terminal color behavior. |
| `--format table\|json\|plain` | Select command output format. |
| `--lang LANG` | Select output language. |
| `--shell ACTION [SHELL]` | Print shell completions or an initialization command. |

## Commands

| Command | Description |
| --- | --- |
| `casai ask <prompt>` | Send a one-shot prompt to the configured model. |
| `casai token rotate` | Rotate this OS user's system token through the local peer-credential-verified broker; the replacement remains in the private `user.token` file and is not printed. |
| `casai config set <key> <yaml-value> [--server user\|system] [--config DIR]` | Update a server setting in the file that currently supplies it. |
| `casai completion <shell>` | Generate completions for bash, zsh, fish, or PowerShell. |
| `casai --server {user\|system}` | Start the server persona. |
| `casai --server {user\|system} --status` | Query the local status broker. The JSON includes health and a local-only `update` object whose `status` is `available`, `current`, or `unknown`; persisted versions and `checked_at` are included when present, and `task_status`/`task_failed` report the latest scheduled update-check state. Update freshness is limited to 48 hours and this query never contacts the release service. Exit `0` only when health is healthy; exit `1` when the broker does not answer or health is degraded or unhealthy. Update, PID, and service state do not change the health exit code. |
| `casai --server {user\|system} --daemon` | On Unix, detach a manual server start and continue in the background; this flag overrides `server.daemonize`. Service-manager starts and containers stay in the foreground. Without the flag, manual starts follow `server.daemonize` (default `false`). On Windows, print a warning and remain in the foreground; use `--service --install` to install, enable, and start the Windows service. |
| `casai --server {user\|system} --pid FILE` | Override the server PID file path; takes precedence over `PID_FILE`. |
| `casai --server {user\|system} --baseurl PATH` | Set the server URL path prefix for this start; overrides `server.base_path`. |
| `casai --server {user\|system} --service --install` | Install, enable, and start the service. System installs create or verify the restricted service account before starting the manager. |
| `casai --server {user\|system} --service {start\|stop\|restart\|reload\|status}` | Manage or inspect the installed service. |
| `casai --server {user\|system} --service --disable` | Stop and disable the service while keeping its data. |
| `casai --server {user\|system} --service --uninstall` | Remove the service and its data after confirmation. |
| `casai --update [check\|yes\|branch NAME]` | Check/install a release or set the server update channel. |
| `casai --maintenance email test [--to ADDRESS] [--dry-run]` | Verify the configured synchronous mail path; `--dry-run` checks recipient/configuration without sending. |
| `casai --maintenance backup [file] [--include-ssl] [--include-data]` | Create a backup; optional flags include the SSL directory or data directory. |
| `casai --maintenance backup test [file]` | Verify the default backup set or one named archive without changing live data. |
| `casai --maintenance restore [file]` | Restore a verified archive while the server is stopped. |
| `casai --maintenance config show` | Print effective server configuration with each key's winning source; secret values are masked. |
| `casai --maintenance mode <production\|development\|debug>` | Set the configured server mode for the next restart. |
| `casai --maintenance token list` | List token metadata without revealing token values or hashes. |
| `casai --maintenance token revoke <prefix> [--yes]` | Revoke one token; revoking a primary token deletes its owner and linked tokens. |
| `casai --maintenance data export --user <username> [--output FILE\|-]` | Export one system user's server records as JSON; the default file is mode 0600, and hashes and session credentials are excluded. |
| `casai --maintenance data export --owner <owner-id-or-primary-prefix> [--output FILE\|-]` | Export an owner's metadata and token metadata as JSON; the default file is mode 0600, and token values and hashes are excluded. |
| `casai --maintenance data delete (--user <username>\|--owner <owner-id-or-primary-prefix>) [--yes]` | Delete one subject's server records after typed confirmation; `--yes` is for authorized scripts. |
| `casai --maintenance compliance report` | Print enabled standards and aggregate user, token, report, and retention information. |
| `casai --maintenance scheduler list` | List task state, schedule, and last and next run times. |
| `casai --maintenance scheduler show <id>` | Show one task's configuration and run counts. |
| `casai --maintenance scheduler history <id>` | Show the latest 20 task runs. |
| `casai --maintenance scheduler run <id>` | Run a task in the CLI process using the scheduler lock and history. |
| `casai --maintenance scheduler enable <id>` | Enable a task in its winning configuration file. |
| `casai --maintenance scheduler disable <id>` | Disable a task that supports being skipped. |
| `casai --maintenance security list [--status STATUS]` | List security reports, optionally filtered by status. |
| `casai --maintenance security show <tracking-id>` | Show report metadata without exporting its encrypted report body. |
| `casai --maintenance security export <tracking-id> [--output PATH\|-]` | Export the stored report body through the protected CLI maintenance path. |
| `casai --maintenance security update <tracking-id> [--status STATUS] [--comment TEXT] [--disclosure-date YYYY-MM-DD] [--severity SEVERITY] [--cve CVE-ID]` | Update report triage metadata. |
| `casai --maintenance pgp generate` | Generate the project's encrypted security-report keypair. |
| `casai --maintenance pgp rotate` | Rotate the keypair and re-encrypt stored PGP reports in one database transaction. |
| `casai --maintenance pgp publish` | Publish the public key to configured keyservers. |
| `casai --maintenance pgp export public [path]` | Print or write the public key. |
| `casai --maintenance pgp export private <path>` | Export the decrypted private key after fresh authentication, typed confirmation, and a reason. |
| `casai --maintenance pgp import <file>` | Import a private key after fresh authentication, typed confirmation, and a reason. |
| `casai --maintenance pgp delete` | Delete the keypair after fresh authentication, typed confirmation, and a reason. |

Run `casai --service --help` for service-manager availability and exit codes.
System service operations require root or Administrator privileges. User
service operations use the current account's service manager.
For `--update yes`, an active systemd user unit or macOS LaunchAgent is
restarted and supervised for readiness for up to 90 seconds. If no active user
service is available, the command leaves the verified update pending for the
next server start. Use `casai --update --help` for branch and current-version
details.
Each server start prints one responsive startup banner after initialization.
It shows the resolved mode, process identity, listener address, server URL,
and start time in the configured `TZ` zone (default `America/New_York`). Only
the start that generates `server.operator_token` includes that value in the banner,
once. CLI, TUI, and GUI starts do not print a startup banner.
`--maintenance config show` reads user server configuration by default; use
`--server system` to inspect system configuration as root or Administrator.
The selected configuration directory follows `--config`, then `CONFIG_DIR`,
then the platform default. The command does not change configuration files.
Scheduler maintenance commands require root or the server operator token.
Manual runs use the task's scheduler implementation, shared database lock,
and run history. Enable and disable update the winning configuration file;
the running server applies the change on configuration reload. These actions
are recorded in the scheduler audit log.
On server startup, a `cli:{pid}` lock is preserved while its local process is
alive and marked interrupted when that process is gone or its lease expired.
`casai config set` updates the winning `server.yml`, `server.d/*.yml`, or
`secrets.yml` source. Settings supplied by environment variables cannot be
written through the command. Values use YAML scalar or collection syntax.

Encrypted backup tests and restores read `CASAI_BACKUP_PASSWORD` or prompt in
an interactive terminal. Encrypted restores also require the new scheduled
backup password through `CASAI_BACKUP_PASSWORD_NEW` or a confirmed prompt.
Restore requires the word `RESTORE` as a typed confirmation and an empty
database, root or Administrator privileges, or the operator token.

PGP maintenance requires root or the operator token. Private-key export,
import, and deletion also require fresh authentication, a typed confirmation,
and a reason. Keyserver hosts are configured in `web.security_txt.keyservers`.

With no command, `casai` starts the built-in GUI on supported desktop
targets or the TUI when a suitable terminal is available. A headless start runs the server;
commands such as `ask` use the CLI surface. `display.mode` in `cli.yml` can
select `auto`, `gui`, or `tui`.

Shell integration examples:

```sh
casai --shell completions bash
casai --shell init zsh
```

See [configuration](configuration.md) for output preferences and provider
settings.
