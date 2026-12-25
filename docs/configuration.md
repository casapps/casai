# Configuration

This guide describes the configuration behavior implemented in the current
`casai` source. At startup, the executable reads the top-level runtime `mode`
and the `server.port` and `server.address` settings from `server.yml` and
ordered drop-ins, plus the TLS settings used to configure HTTPS listeners.
Other configuration keys are not yet wired into server startup, and there is
no live reload loop.

## Configuration files

The loader accepts three locations under a configuration directory:

- `server.yml` is the base file.
- `server.d/*.yml` and `server.d/*.yaml` are optional overrides, applied in
  filename order. Hidden files, other extensions, and subdirectories are
  ignored.
- `secrets.yml` is applied after the base file and drop-ins.

Built-in defaults are the lowest layer. File layers merge maps recursively.
A scalar or list replaces the lower layer's value; lists are never appended.
The effective order is:

1. Built-in defaults
2. `server.yml`
3. Sorted `server.d/` drop-ins
4. `secrets.yml`
5. Every-start environment overrides
6. Command-line overrides

A missing or `null` value does not replace a lower value. Empty strings, lists,
and maps are also ignored unless the caller marks that dotted key as an
explicitly meaningful empty value. The application has not yet defined the
complete key schema or the full set of keys that may use an explicit empty
value.

A malformed YAML file is skipped with a warning. A missing file is allowed.
The loader does not yet create the initial configuration files or seed
init-only environment variables.

Validation uses the schema map supplied by the caller. It rejects unknown
keys and values whose YAML type does not match that map, and reports the file,
line, and dotted key. Boolean values also accept the application's truthy and
falsy vocabulary. The application does not yet supply the complete PART 5 key
schema or its enum and range rules, so this validation is not yet a complete
configuration validator.

## File permissions and secrets

When the loader reads an existing configuration file, it attempts to set its
permissions to `0600`. It applies `0700` to an existing `server.d/` directory.
If a file cannot be changed but is already private, it is read with a warning;
a non-private path that cannot be made private is an error. Configuration
file targets must be regular files and `server.d/` must be a directory. The
loader follows symlinks to configuration files and drop-in directories;
permissions are checked on their targets.

Keep credentials in `secrets.yml`, using the same YAML key structure as
`server.yml`. The loader reads this file after drop-ins, filters non-credential
keys, and checks its permissions like other configuration files. The
`DNSUPDATE_TSIG_FILE` path is not a credential and does not belong in
`secrets.yml`. Do not put credentials in `server.yml`, drop-ins, command
history, or source control. The current configuration package does not yet
implement credential migration or generated secret setup.

## Editing a setting

`WriteConfigValue` updates one dotted key in a YAML file. It preserves comments
and other settings, creates missing parent directories with private
permissions, and replaces the target file atomically with mode `0600`. The
application does not yet select the file that supplies an effective value or
connect this writer to a CLI command or server settings screen.

## Environment overrides currently implemented

The configuration package currently maps these environment variables into the
effective configuration layer:

| Variable | Effective key |
| --- | --- |
| `PORT` | `server.port` |
| `LISTEN` | `server.address` |
| `DOMAIN` | `server.fqdn` |
| `MODE` | `server.mode` for `production`/`prod`, `development`/`dev`/`devel`, or `debug` |
| `DATA_DIR` | `data.dir` |
| `LOG_DIR` | `log.dir` |
| `CACHE_DIR` | `cache.dir` |
| `BACKUP_DIR` | `backup.dir` |
| `CASAI_OUTPUT_COLOR` | `output.color` |
| `CASAI_OUTPUT_EMOJI` | `output.emoji` |

Empty environment values are omitted. Invalid `MODE` values produce one warning
and do not override the lower layer. `MODE=server` is a runtime selection
input and is not stored as `server.mode`. The top-level `mode` setting accepts
`server`, `gui`, `tui`, or `cli`; the effective config file setting takes
precedence over `MODE`. `server.mode` is a separate
production/development/debug setting.

The closed environment-variable lists, init-only variables, config-directory
selection, and command-line directory overrides are not yet fully wired into
the application. `CONFIG_DIR` and `DATABASE_DIR` are not entries in the merged
configuration map: they locate files or data directly. The runtime does not
yet expose the complete environment-variable behavior specified for casai.

## Path helpers

The configuration package provides validators for URL-style identifiers,
resource paths, filesystem directory overrides, and file paths constrained to
a base directory. It also has a platform directory resolver for Linux, BSD,
macOS, Windows, and containers. These helpers are not yet connected to the
runtime's directory selection.

## Not yet supported

The configuration implementation is incomplete. In particular, the running
application does not yet provide the full PART 5 configuration behavior:

- The complete key schema, defaults, type checks, ranges, and per-key
  validation rules.
- The complete PART 5 key schema, enum/range checks, and application wiring for
  unknown-key handling and file-and-line diagnostics.
- First-run file creation, generated values, and init-only environment
  seeding.
- The complete every-start and command-scoped environment-variable lists.
- Runtime config-directory and database-directory resolution with the full
  flag/environment/file/default precedence.
- File watching, live reload, and restart-required setting handling.
- Integration of the effective configuration and atomic writer into the full
  server and CLI settings lifecycle. Server startup currently consumes only
  the runtime mode, listener address/port, and TLS settings.

Until those items are implemented, only the runtime mode, listener, and TLS
settings described above affect startup behavior; do not rely on other keys to
change the running application.
