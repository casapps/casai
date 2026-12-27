# Configuration

This guide covers native provider preferences and the server's file-backed
configuration. Native preferences are stored in the user's `cli.yml`; server
settings are stored in `server.yml`, ordered drop-ins, and `secrets.yml`.

## Configuration files

The application posture is `server.mode` (`production`, `development`, or
`debug`). `MODE` overrides that value at every start. The top-level `mode` key
does not select a runtime persona; the server persona is selected by an
explicit `--server` argument, service-manager launch, or headless detection.

The server exposes `/server/healthz` and `/api/v1/server/healthz`. The root
`/healthz` alias is disabled by default; set `healthz.root.enabled: true` in
`server.yml` or a drop-in to enable it.

## Native provider settings

The user's `cli.yml` accepts `provider.type`, `provider.base_url`,
`provider.model`, and `provider.timeout`. The first-run file comments every
setting out, so built-in defaults remain active until a user edits a value.
Provider type defaults to `openai-compatible` and also accepts
`anthropic-compatible`. An empty base URL uses that protocol's public endpoint.
The model must be set before starting a native interactive session or running
`casai ask <prompt>`. Timeout defaults to `2m` and must be greater than zero
and no more than `10m`.

Native surfaces read the API key from `CASAI_PROVIDER_API_KEY`; it is never
written to `cli.yml` or a project being worked on. The server configuration
accepts `provider.api_key` in `secrets.yml`, with the same environment variable
as a higher-precedence override. A configured provider receives submitted
prompts and conversation context. Provider failures return a generic error;
response bodies and credentials are not logged.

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
On a first run, the init-only branding, SMTP, database, and cache
environment variables seed `server.yml` or `secrets.yml`; credentials and
URLs that contain credentials go to `secrets.yml`. Later environment changes
do not overwrite those files. The first server start creates `server.yml` even
when all listener values come from environment variables. When `yaml.d/`
exists without `server.d/`,
the loader renames the old directory to `server.d/`; when both exist, it uses
`server.d/` and warns once.

Unknown keys and invalid values are ignored with a warning naming the source,
line, and dotted key, leaving the lower-precedence value in effect. Boolean
values accept the full truthy and falsy vocabulary defined in PART 5.
`${NAME}` and `${NAME:-default}` references in string values are
expanded from the environment during configuration loading; an unset reference
without a default becomes an empty string.

`WatchFiles` in the configuration package polls `server.yml`, `server.d/`,
`secrets.yml`, and `{data_dir}/assets/`, then supplies a newly merged file
snapshot and changed paths to its callback. The foreground server does not yet
connect that callback to live application settings; listener, directory,
database, and process-level settings require restart as defined by PART 5.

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
`secrets.yml`. Credentials found in `server.yml` or a drop-in are moved to
`secrets.yml` during an explicit source-aware write. Do not put credentials in
command history or source control.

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
| `CASAI_PROVIDER_API_KEY` | `provider.api_key` |
| `CASAI_OUTPUT_COLOR` | `output.color` |
| `CASAI_OUTPUT_EMOJI` | `output.emoji` |

Empty environment values are omitted. Invalid `MODE` values produce one warning
and do not override the lower layer. `MODE` maps to `server.mode` and accepts
`production` (`prod`), `development` (`dev`, `devel`), or `debug`. Server
persona selection comes from `--server {user|system|agent}`, a service manager,
or headless detection; it is not selected through `MODE` or a `server.yml`
setting. Native GUI/TUI preference comes from `display.mode` in `cli.yml`.

`CONFIG_DIR` and `DATABASE_DIR` are not entries in the merged configuration
map: they locate files or data directly. The foreground server accepts
`--config`, `--data`, `--cache`, `--log`, and `--backup`; directory precedence
is flag, environment, matching config key, then the platform default.
`DATABASE_DIR` overrides the SQLite directory, with `{data_dir}/db` as its
default. Relative directory overrides resolve against the startup working
directory. Directory values are resolved into startup settings, although the
current server subsystems do not all consume those settings yet.

## Path helpers

The configuration package provides validators for URL-style identifiers,
resource paths, filesystem directory overrides, and file paths constrained to
a base directory. It also has a platform directory resolver for Linux, BSD,
macOS, Windows, and containers. Server startup validates an explicit `--config`
or `CONFIG_DIR` path and uses the user-scope directory resolver when neither is
set. This remains user scope when the process runs as root; the privileged
system-scope resolver is not yet connected to a `--server system` mode.

## Runtime integration

The config package owns the PART 5 key schema, built-in defaults, validation,
file layering, first-run seeding, source-aware writes, and file change watcher.
The current foreground server consumes runtime mode, listener address and
port, the root health alias, and TLS settings. It does not yet apply the rest
of the merged settings to server subsystems or connect file watcher events to
live subsystem reloads. Do not assume an unconsumed key changes server
behavior until the relevant subsystem is wired to the effective snapshot.
