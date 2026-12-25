# Configuration

This guide describes the configuration behavior implemented in the current
`casai` source. At startup, the executable reads the top-level runtime `mode`
and loads `server.port`, `server.address`, TLS, and HSTS settings through the
shared configuration loader from `server.yml`, ordered drop-ins, and the
secrets layer.
Other configuration keys are not yet wired into server startup, and there is
no live reload loop.

## Configuration files

The top-level `mode` setting may be `server`, `gui`, `tui`, or `cli`; an unset
value leaves the runtime mode on automatic detection.

The loader accepts three locations under a configuration directory:

- `server.yml` is the base file.
- `server.d/*.yml` and `server.d/*.yaml` are optional overrides, applied in
  filename order. Hidden files, other extensions, and subdirectories are
  ignored.
- `secrets.yml` is applied after the base file and drop-ins.

If `server.yaml` exists and `server.yml` does not, startup renames it to
`server.yml`. If both exist, `server.yml` is used and one warning names the
ignored legacy file.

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
explicitly meaningful empty value. The configuration package defines the
PART 5 defaults and explicit-empty keys, and validates supported enums, ranges,
types, and dynamic branding content.

A malformed YAML file is skipped with a warning. A missing file is allowed.
On a first run, the init-only branding, I2P, SMTP, database, and cache
environment variables seed `server.yml` or `secrets.yml`; credentials and
URLs that contain credentials go to `secrets.yml`. Later environment changes
do not overwrite those files. The first server start creates `server.yml` even
when all listener values come from environment variables. When `yaml.d/`
exists without `server.d/`,
the loader renames the old directory to `server.d/`; when both exist, it uses
`server.d/` and warns once.

Validation rejects unknown keys and invalid values and reports the file, line,
and dotted key. Boolean values also accept the application's truthy and falsy
vocabulary. `${NAME}` and `${NAME:-default}` references in string values are
expanded from the environment during configuration loading; an unset reference
without a default becomes an empty string.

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
history, or source control. Credential migration and generated secret setup
on startup are not implemented yet; `WriteEffectiveConfigValue` moves a
credential to `secrets.yml` when a setting is saved through the writer.

## Editing a setting

`WriteConfigValue` updates one dotted key in a YAML file. It preserves comments
and other settings, creates missing parent directories with private
permissions, and replaces the target file atomically with mode `0600`. The
source-aware loaders `LoadFilesWithSources` and `LoadEffectiveWithSources`
return the winning layer and file path for each effective key. The application
can use `WriteEffectiveConfigValue` to target that source, reject environment
and flag overrides as read-only, and move credentials into `secrets.yml`. The
runtime does not yet expose these writes through a CLI command or server
settings screen.

## Environment overrides currently implemented

The configuration package maps these every-start environment variables into
the effective configuration layer:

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
