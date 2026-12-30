# Configuration

This guide covers native provider preferences and the server's file-backed
configuration. Native preferences are stored in the user's `cli.yml`; server
settings are stored in `server.yml`, ordered drop-ins, and `secrets.yml`.

## Configuration files

The application posture is `server.mode` (`production`, `development`, or
`debug`). `MODE` overrides that value at every start. The top-level `mode` key
does not select a runtime persona. The `casai` binary selects native CLI, TUI,
or GUI mode when invoked interactively and selects the server persona in
headless mode or when started with `--server`.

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

The foreground server runs `WatchFiles` every five seconds for `server.yml`,
`server.d/`, `secrets.yml`, and `{data_dir}/assets/`. Each accepted snapshot
updates the server's configuration state. Invalid reloads keep the last known
good state. Changes to listener, directory, database, and other restart-only
settings are reported as requiring a restart; the active values remain in use
until then. Live reloads reconfigure blocklist sources and URL-learning policy
where those values changed.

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
return the winning layer and file path for each effective key. Writes target
the winning file, reject environment and flag overrides as read-only, and move
credentials into `secrets.yml`. There is no general-purpose CLI configuration
editor or server settings screen.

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
persona selection comes from `--server {user|system}` or a service manager,
or headless detection; it is not selected through `MODE` or a `server.yml`
setting. Native GUI/TUI preference comes from `display.mode` in `cli.yml`.

`CONFIG_DIR` and `DATABASE_DIR` are not entries in the merged configuration
map: they locate files or data directly. The foreground server accepts
`--config`, `--data`, `--cache`, `--log`, and `--backup`; directory precedence
is flag, environment, matching config key, then the platform default.
`DATABASE_DIR` overrides the SQLite directory, with `{data_dir}/db` as its
default. Relative directory overrides resolve against the startup working
directory. The server resolves these directory settings during startup;
subsystem consumption is described under Runtime integration.

## Path helpers

The configuration package provides validators for URL-style identifiers,
resource paths, filesystem directory overrides, and file paths constrained to
a base directory. It also has a platform directory resolver for Linux, BSD,
macOS, Windows, and containers. Server startup validates an explicit `--config`
or `CONFIG_DIR` path and uses the user-scope directory resolver when neither is
set. Without an explicit path, `--server user` uses the user-scope resolver and
`--server system` uses the privileged system-scope resolver. Running as root
does not select system scope by itself.

## Runtime integration

The config package owns the PART 5 key schema, built-in defaults, validation,
file layering, first-run seeding, source-aware writes, and file change watcher.
The foreground server consumes runtime mode, listener address and port, the
root health alias, TLS settings, and selected live-reload settings. The watcher
keeps active and desired snapshots, rejects invalid changes, reports
restart-required settings, and refreshes blocklist and URL-learning
configuration. Other merged settings affect behavior only where a server
subsystem consumes them; an unconsumed key does not imply runtime behavior.

## Complete key reference

PART 5 requires every configuration option to have a documented built-in default. The tables below follow the current PART 5 key reference and IDEA.md provider settings. `Type` describes the accepted value family; enum members and special syntax are stated in `Meaning`. `Default` is the specification default, including generated and platform-resolved values.

`Live` settings take effect through configuration reload. `Restart` settings require a server restart: listener settings, directories, database connection settings, TLS listener setup, and process-level settings (`server.mode`, `server.daemonize`, `server.pid`, `log.audit.file`, and `log.audit.group`). The database URL is never swapped in a running process.

| Key | Type | Default | Apply | Meaning |
| --- | --- | --- | --- | --- |
| `server.port` | port or dual-port string | `{random}` | Restart | Listen port; empty picks a free port in the 64xxx range at first run, then keeps it; `0:{https}` or `none:{https}` serves HTTPS only |
| `server.address` | string or enum | `"private"` | Restart | Comma-separated `private`, IP addresses and CIDR ranges. The server binds a wildcard socket and accepts only connections whose local destination address is in this scope. A bare `0.0.0.0` is IPv4-only; `::` is dual-stack. |
| `web.enabled` | boolean | `true` | Restart | Run the web UI and its TCP listener; falsey opens no TCP listener, and everything else uses the sockets |
| `server.mode` | string or enum | `production` | Restart | `production`, `development` or `debug` (explicit opt-in) |
| `server.fqdn` | string or enum | `{hostname}` | Live | Host name detected at first run, informational: `DOMAIN` fixes the public host |
| `server.admin_path` | string or enum | `administration` | Live | Reserved path for the optional PART 28 panel; no admin routes are registered by this project |
| `server.api_version` | string or enum | `v1` | Live | API version prefix of `/api/{api_version}/` routes |
| `server.pid` | boolean | `true` | Restart | Create and check the PID file at start (false: none outside containers) |
| `server.daemonize` | boolean | `false` | Restart | Detach from the terminal at start (a service manager is the normal way) |
| `server.baseurl` | string or enum | `/` | Live | Path prefix when served below a sub-path; empty or `/` serves from the root |
| `server.token` | string or enum | `(generated)` | Live | Operator token (secret): generated at first run when empty, kept in `secrets.yml` |
| `config.dir` | path string | `{config_dir}` | Restart | Configuration directory (`--config`, then `CONFIG_DIR`, then the platform default; the file locates itself through these, so the app never writes this key to the file, and a value an operator writes here is accepted but informational and never used to find the file) |
| `data.dir` | path string | `{data_dir}` | Restart | Data directory (`--data`, then `DATA_DIR`, then this key) |
| `data.cve.source` | string or enum | `"https://nvd.nist.gov/feeds/json/cve/2.0"` | Live | Base URL of the NVD (NIST National Vulnerability Database) JSON 2.0 data feeds |
| `data.trivy.enabled` | boolean | `false` | Live | Aqua Trivy vulnerability database (optional, for container scanning) |
| `data.trivy.source` | string or enum | `"ghcr.io/aquasecurity/trivy-db:2"` | Live | Trivy database source (OCI layer, schema version 2) |
| `cache.dir` | path string | `{cache_dir}` | Restart | Cache directory (`--cache`, then `CACHE_DIR`, then this key) |
| `cache.type` | string or enum | `memory` | Live | `none`, `memory`, `valkey` or `redis` (valkey or redis for an external cache) |
| `cache.url` | string or enum | `""` | Live | Connection URL; when set it wins over host, port, password and db |
| `cache.host` | string or enum | `localhost` | Live | Individual connection settings (alternative to url) |
| `cache.port` | integer | `6379` | Live | Cache port |
| `cache.username` | string or enum | `""` | Live | ACL username (Redis 6+) |
| `cache.password` | string or enum | `""` | Live | Cache password (secret) |
| `cache.db` | integer | `0` | Live | Cache database number |
| `cache.tls` | boolean | `false` | Live | TLS settings (for secure connections) |
| `cache.tls_skip_verify` | boolean | `true` | Live | true = accept any certificate (self-signed); a set `cache.tls_ca` with no mode stated verifies the certificate instead ("TLS", `verify-full`) |
| `cache.tls_ca` | string or enum | `""` | Live | Private CA and client certificate |
| `cache.tls_cert` | string or enum | `""` | Live | Client certificate for TLS |
| `cache.tls_key` | string or enum | `""` | Live | Client key for TLS |
| `cache.pool_size` | integer | `10` | Live | Connection pool |
| `cache.min_idle` | integer | `2` | Live | Minimum idle connections |
| `cache.timeout` | duration string | `5s` | Live | Operation timeout |
| `cache.prefix` | string or enum | `"{project_name}:"` | Live | Key prefix to avoid collisions (use unique prefix per app) |
| `cache.ttl` | duration string | `1h` | Live | TTL of an entry a project writes without naming its own; every content type of "Cache TTL Defaults" keeps its own fixed TTL, which this key never changes |
| `db.driver` | string or enum | `sqlite` | Restart | `sqlite` or `libsql`; empty keeps the SQLite default (this template specifies no other driver; a project that adds one defines its schema, dialect and pool rules in IDEA.md `## Business logic`, and MongoDB is never `db.driver`) |
| `db.url` | string or enum | `""` | Restart | Full connection URL; empty uses SQLite at `{db_dir}/server.db`; when set it wins over host, port, name, username and password; `${DATABASE_URL}` ties it to the environment |
| `db.token` | string or enum | `""` | Restart | libSQL auth token (secret, kept in `secrets.yml`; "Secrets File") |
| `db.cache.path` | path string | `{data_dir}/db/cache.db` | Restart | Local SQLite mirror file kept beside a remote primary database |
| `db.cache.sync_interval` | duration string | `30s` | Restart | How often the mirror pulls changes from the remote |
| `db.cache.max_age` | duration string | `1h` | Restart | Mirror age after which a read goes to the remote while it is reachable |
| `db.pool.max_open` | integer | `25` | Restart | Max open connections |
| `db.pool.max_idle` | integer | `5` | Restart | Max idle connections |
| `db.pool.max_lifetime` | size string | `5m` | Restart | Max connection lifetime |
| `db.pool.max_idle_time` | size string | `1m` | Restart | Max idle time before close |
| `log.dir` | path string | `{log_dir}` | Restart | Log directory (`--log`, then `LOG_DIR`, then this key) |
| `log.level` | string or enum | `""` | Live | `debug`, `info`, `warn` or `error`; empty follows the mode |
| `log.access.type` | string or enum | `apache` | Live | Access log layout: `apache`, `nginx`, `json` or `custom` |
| `log.access.file` | string or enum | `access.log` | Live | Access log file name inside `log.dir` |
| `log.error.file` | string or enum | `error.log` | Live | Error log file name inside `log.dir` |
| `log.custom` | string or enum | `""` | Live | Format string of the ACCESS log when `log.access.type` is `custom` (`custom` is accepted for the access log only; every other kind keeps the formats of its own row in "Log Files", and a `type: custom` set on another kind is invalid and ignored with one warning, the kind keeping its default). `log.access.custom` wins over this key. When the type is `custom` and both are empty, the access log uses its default layout, `apache`, with ONE warning; a configuration is never rejected for it ("Startup Never Fails") |
| `log.access.custom` | string or enum | `""` | Live | The access log's own format string, used when `log.access.type` is `custom`; it wins over `log.custom`; an empty value falls back to `log.custom`, and when both are empty the access log uses `apache` with ONE warning |
| `log.rotate` | string or enum | `weekly,50MB` | Live | Rotation policy for every log: any combination the "Rotation Options" table lists (`never`, `daily`, `weekly`, `monthly`, `yearly`, a size alone such as `50MB` or `1GB`, or a time and a size joined by a comma, whichever comes first) |
| `log.keep` | string or enum | `none` | Live | Rotated files kept: `none` deletes each file right after rotation, `N` keeps N files, `Nd`, `Nw` and `Nm` keep files for N days, weeks or months, `forever` never deletes ("Retention Options") |
| `log.compress` | boolean | `false` | Live | Compress rotated files of every log kind with gzip (only useful when `log.keep` is not `none`); `log.audit.compress` is the only per-kind override (when it is `true` or `false` it wins for the audit log; the other kinds always follow `log.compress`) |
| `log.access.rotate` | string or enum | `monthly` | Live | Rotation policy of the access log, overriding `log.rotate` |
| `log.server.type` | string or enum | `text` | Live | Server log format |
| `log.error.type` | string or enum | `nginx` | Live | Error log format: `nginx`, `text` or `json` |
| `log.audit.enabled` | boolean | `true` | Live | Write the audit log |
| `log.audit.type` | string or enum | `json` | Live | Audit log format |
| `log.audit.rotate` | string or enum | `daily` | Live | Rotation policy of the audit log |
| `log.audit.compress` | string or enum | `""` | Live | `true` or `false` for the audit log; empty follows `log.compress` (only useful when `log.audit.keep` is not `none`) |
| `log.security.type` | string or enum | `fail2ban` | Live | Security log format |
| `log.debug.enabled` | boolean | `false` | Live | Debug log has an enabled flag since it's for troubleshooting only |
| `log.debug.type` | string or enum | `text` | Live | Debug log format |
| `log.syslog.enabled` | boolean | `false` | Live | requires a valid address when enabled |
| `log.syslog.forward_debug` | boolean | `false` | Live | true also forwards the debug stream to this sink only |
| `log.syslog.address` | string or enum | `""` | Live | Syslog target: `host`, `host:port` (an IPv6 literal in brackets, `[::1]:514`) or an absolute Unix socket path; a missing port takes the default of `log.syslog.transport` (UDP and TCP 514, TLS 6514); empty = no syslog |
| `log.syslog.transport` | string or enum | `udp` | Live | `udp`, `tcp` or `tls` |
| `log.syslog.app_name` | string or enum | `"{project_name}"` | Live | Syslog APP-NAME |
| `log.syslog.facility` | string or enum | `user` | Live | Syslog facility |
| `log.syslog.tls_verify_peer` | boolean | `true` | Live | Verify the syslog server certificate (TLS only) |
| `log.syslog.tls_ca_file` | string or enum | `""` | Live | CA bundle for the syslog server |
| `log.syslog.tls_client_cert_file` | string or enum | `""` | Live | Client certificate for mutual TLS to syslog |
| `log.syslog.tls_client_key_file` | string or enum | `""` | Live | Client key for mutual TLS to syslog |
| `log.audit.file` | string or enum | `audit.log` | Restart | Audit log file name inside `log.dir`: 1–64 characters of `[A-Za-z0-9._-]`; a name that ends in `.anchor` or equals another log file of the server (`server.log`, `access.log`, `error.log`, `security.log`, `debug.log`) is invalid, because the anchor `{stem}.anchor` or the other stream would share the file |
| `log.audit.keep` | string or enum | `none` | Live | none, N, Nd, Nw, Nm, or `forever` (never deleted) ("Audit Log Retention") |
| `log.audit.group` | string or enum | `""` | Restart | System mode: an existing group that may read the audit log; empty = none |
| `log.audit.include_user_agent` | boolean | `true` | Live | Add `actor.user_agent` to audit entries that come from a request ("Audit Log Format") |
| `output.color` | string or enum | `auto` | Live | Color of the server's own terminal output: `auto`, or any truthy or falsey value (`--color`, `{PROJECT_NAME}_OUTPUT_COLOR`); a non-empty `NO_COLOR` overrides it (PART 8) |
| `output.emoji` | string or enum | `unset` | Live | Truthy or falsey forces emojis on or off; unset is automatic (`{PROJECT_NAME}_OUTPUT_EMOJI`); a non-empty `NO_COLOR` overrides it (PART 8) |
| `metrics.loki.url` | string or enum | `""` | Live | Full Loki push URL, which MUST end in `/loki/api/v1/push` ("Loki sink"); empty = no Loki forwarding |
| `metrics.loki.token.push` | string or enum | `""` | Live | Bearer token sent to Loki on every push (secret, set by the operator, never generated) |
| `metrics.loki.token.pull` | string or enum | `""` | Live | Token that protects `/server/metrics/loki` (secret, generated into `secrets.yml` when unset) |
| `metrics.loki.enabled` | boolean | `false` | Live | Forward logs to Loki; requires a valid `metrics.loki.url` |
| `metrics.loki.debug` | boolean | `false` | Live | true also forwards the debug stream to this sink only |
| `metrics.loki.tenant` | string or enum | `""` | Live | Loki tenant ID (`X-Scope-OrgID`) |
| `metrics.loki.username` | string or enum | `""` | Live | secret for Basic authentication |
| `metrics.loki.password` | string or enum | `""` | Live | secret for Basic authentication |
| `metrics.loki.environment` | string or enum | `""` | Live | Value of the `environment` label |
| `metrics.enabled` | boolean | `true` | Live | Serve the metrics endpoint |
| `metrics.root.enabled` | boolean | `true` | Live | Also serve metrics at the root path |
| `metrics.allow_unauthenticated` | boolean | `false` | Live | Skip metrics token checks, for firewalled internal networks only |
| `metrics.prometheus.token` | string or enum | `""` | Live | Per-service bearer tokens - generated into secrets.yml when unset |
| `metrics.grafana.token` | string or enum | `""` | Live | Bearer token for Grafana scrapes (secret) |
| `metrics.include_system` | boolean | `true` | Live | Include system metrics (CPU, memory, disk) |
| `metrics.include_runtime` | boolean | `true` | Live | Include runtime metrics |
| `metrics.duration_buckets` | list | `[0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10]` | Live | Histogram buckets for request duration (seconds) |
| `metrics.size_buckets` | list | `[100, 1000, 10000, 100000, 1000000, 10000000]` | Live | Histogram buckets for request size (bytes) |
| `ssl.enabled` | boolean | `false` | Restart | Serve HTTPS directly (false: plain HTTP behind a reverse proxy) |
| `ssl.letsencrypt.enabled` | boolean | `false` | Restart | Obtain and renew certificates from Let's Encrypt |
| `ssl.cert` | path string | `""` | Restart | Manual certificate path (PEM, full chain; user managed, no auto-renewal); when set and loadable the pair is used INSTEAD of auto-detection |
| `ssl.key` | path string | `""` | Restart | Manual private-key path (PEM); empty means the key is in the `ssl.cert` file; a key without `ssl.cert` is ignored with ONE warning; a pair that cannot be loaded is ONE warning and auto-detection applies ("Startup Never Fails") |
| `ssl.min_version` | string or enum | `"TLS1.2"` | Restart | TLS1.2, TLS1.3 |
| `ssl.letsencrypt.email` | string or enum | `""` | Restart | ACME account e-mail; empty uses `contact.admin.email` |
| `ssl.letsencrypt.challenge` | string or enum | `http-01` | Restart | http-01, tls-alpn-01, dns-01 |
| `ssl.letsencrypt.staging` | boolean | `false` | Restart | Use staging server for testing |
| `ssl.letsencrypt.domains` | list | `[]` | Restart | Certificate domains |
| `ssl.letsencrypt.dns_provider` | string or enum | `""` | Restart | DNS provider ID; used by the `dns-01` challenge only |
| `ssl.letsencrypt.dns_credentials` | map | `{}` | Restart | ONE flat map of the provider's lego environment variable names to string values (secrets, kept in `secrets.yml`; the one exception is the key file path `DNSUPDATE_TSIG_FILE`, which stays in `server.yml` or a drop-in), for example `DNSUPDATE_TSIG_KEY: "acme"` |
| `limit.read.requests` | integer | `120` | Live | per minute per IP (per token when authenticated) |
| `limit.read.window` | integer | `60` | Live | Window in seconds of the `read` class |
| `limit.write.requests` | integer | `10` | Live | per minute per IP (per token when authenticated) |
| `limit.write.window` | integer | `60` | Live | Window in seconds of the `write` class |
| `limit.health.requests` | integer | `120` | Live | per minute per IP (per token when authenticated) (health/status endpoints) |
| `limit.health.window` | integer | `60` | Live | Window in seconds of the `health` class |
| `limit.strict.requests` | integer | `10` | Live | Token issue, reveal, rotate and revoke: requests per window |
| `limit.strict.window` | integer | `900` | Live | Window in seconds of the `strict` class |
| `limit.auth_failures.requests` | integer | `5` | Live | Failed authentications per IP before lockout |
| `limit.auth_failures.window` | integer | `900` | Live | Window in seconds of the `auth_failures` class |
| `limit.auth_failures.prefix_requests` | integer | `20` | Live | Failed comparisons against one token prefix, all IPs together |
| `limit.auth_failures.global_requests` | integer | `1000` | Live | failed attempts server-wide |
| `limit.file_upload.requests` | integer | `10` | Live | per hour per IP (per authenticated principal and client IP) |
| `limit.file_upload.window` | integer | `3600` | Live | Window in seconds of the `file_upload` class |
| `limit.global_burst` | integer | `240` | Live | per minute per IP (per token when authenticated) (absolute ceiling across all endpoint types) |
| `limit.max_body_size` | size string | `10MB` | Live | Largest accepted request body |
| `limit.max_active_requests` | integer or CPU-scaled | `CPU-scaled` | Live | Optional override; omitted, it is `max(32, min(4096, logical CPUs × 64))` |
| `limit.read_timeout` | duration string | `30s` | Live | HTTP read timeout |
| `limit.write_timeout` | duration string | `30s` | Live | HTTP write timeout |
| `limit.idle_timeout` | duration string | `120s` | Live | HTTP keep-alive idle timeout |
| `compression.enabled` | boolean | `true` | Live | Compress responses (gzip, brotli) when the client accepts it |
| `compression.level` | integer | `5` | Live | Compression level 1-9 |
| `compression.types` | list | `[text/html, text/css, text/javascript, application/json, application/xml]` | Live | MIME types to compress |
| `web.cors` | string or enum | `"*"` | Live | `*` (default: every origin allowed, credentials not allowed, no allow-list is built), `fqdn`, `remote`, an origin list or a mix; empty = no CORS |
| `web.hsts.enabled` | boolean | `true` | Live | Send the `Strict-Transport-Security` header |
| `web.hsts.max_age_seconds` | integer | `63072000` | Live | HSTS lifetime in seconds (2 years, preload-list eligible) |
| `web.hsts.include_subdomains` | boolean | `true` | Live | Add `includeSubDomains` to the HSTS header |
| `web.hsts.preload` | boolean | `true` | Live | Add `preload` to the HSTS header |
| `web.reports.rate_limit_per_minute` | integer | `60` | Live | Public reports endpoints: refill rate per IP |
| `web.reports.rate_limit_per_ip_burst` | integer | `10` | Live | Token-bucket capacity per IP |
| `web.headers.coop` | string or enum | `"unsafe-none"` | Live | Modern / privacy / cross-origin headers — see subsections below |
| `web.headers.coep` | string or enum | `"unsafe-none"` | Live | Cross-Origin-Embedder-Policy |
| `web.headers.corp` | string or enum | `"cross-origin"` | Live | Cross-Origin-Resource-Policy |
| `web.headers.origin_agent_cluster` | boolean | `true` | Fixed | `Origin-Agent-Cluster: ?1` is always emitted; the stored value does not disable this mandatory header |
| `web.headers.cross_domain_policies` | string or enum | `"none"` | Live | X-Permitted-Cross-Domain-Policies |
| `web.headers.dns_prefetch_control` | string or enum | `""` | Live | "" = omit (browser default) |
| `web.headers.honor_sec_gpc` | boolean | `true` | Live | Treat a `Sec-GPC: 1` request as an opt-out of sale and sharing |
| `web.headers.honor_dnt` | boolean | `false` | Live | DNT is dead in modern browsers — off by default |
| `web.headers.sec_fetch_validation` | boolean | `true` | Live | Reject cross-site state-changing requests on frontend routes only (a CSRF defense layer) |
| `web.headers.server_timing_in_debug_only` | boolean | `true` | Live | `true`: Server-Timing is emitted in debug mode only; `false`: it is never emitted, not even in debug mode. The production prohibition is absolute and no value of this key lifts it ("Server-Timing (Debug Mode Only)") |
| `web.headers.clear_site_data_on_consent_withdrawal` | boolean | `true` | Live | Send `Clear-Site-Data` when consent is withdrawn |
| `web.headers.clear_site_data_execution_contexts` | boolean | `false` | Live | `true`: token-revocation responses also send `executionContexts`, which reloads open SPA tabs (Forget, which revokes nothing, never does) |
| `web.headers.nel_enabled` | boolean | `true` | Live | Send Network Error Logging headers |
| `web.headers.nel_max_age_seconds` | integer | `2592000` | Live | NEL `max_age` in seconds (30 days) |
| `web.headers.nel_include_subdomains` | boolean | `true` | Live | NEL covers subdomains |
| `web.headers.nel_sample_rate` | number | `1.0` | Live | 0.0..1.0 — sample failures to control volume |
| `web.csp.enabled` | boolean | `true` | Live | Send the `Content-Security-Policy` header |
| `web.csp.mode` | string or enum | `enforce` | Live | enforce \&#124; report-only |
| `web.csp.reports_enabled` | boolean | `true` | Live | Accept and store CSP violation reports |
| `web.csp.reports_sample_rate` | number | `1.0` | Live | Share of CSP violation reports that are stored, `0.0` to `1.0` |
| `web.robots.allow` | string or enum | `- / - /api` | Live | `robots.txt` Allow lines |
| `web.robots.deny` | list | `[]` | Live | `robots.txt` Disallow lines |
| `web.security.report_url` | string or enum | `"https://github.com/{project_org}/{project_name}/security/advisories/new"` | Live | Primary contact — GitHub private vulnerability reporting |
| `web.security.keyservers` | string or enum | `- keys.openpgp.org` | Live | PGP keyservers the security key is published to |
| `web.security.expires` | string or enum | `"{1year}"` | Live | Auto-calculated 1 year from generation |
| `web.llms.include_endpoints` | boolean | `true` | Live | Auto-generate endpoint list from routes |
| `web.llms.include_schemas` | boolean | `false` | Live | Include request/response schemas (verbose) |
| `web.llms.custom_sections` | list | `[]` | Live | Sections appended after the generated ones, in this order |
| `web.custom_domains.enabled` | boolean | `true` | Live | Accept any name whose DNS points at the server (PART 8 "Custom Domains (DNS Only)") |
| `web.custom_domains.max` | integer | `50` | Live | Most accepted names at once; `0` is unlimited |
| `web.ui.theme` | string or enum | `dark` | Live | Default theme for visitors without a theme cookie |
| `web.ui.accent` | string | `""` | Live | Brand color `#RRGGBB`; empty = built-in |
| `web.announcements.enabled` | boolean | `true` | Live | Show announcement banners |
| `web.announcements.messages` | list | `[]` | Live | List of announcement messages |
| `web.csrf.enabled` | boolean | `true` | Live | CSRF protection; disable only for an API-only deployment with no browser forms |
| `web.csrf.secure` | string or enum | `auto` | Live | `Secure` flag of the CSRF cookie: `auto` follows the scheme |
| `web.csrf.exempt_paths` | list | `[]` | Live | Frontend paths exempt from CSRF (globs); `/api/**` never needs one |
| `web.headers.clear_site_data_on_token_revocation` | boolean | `true` | Live | Send `Clear-Site-Data` when a token is revoked |
| `web.security.policy` | string or enum | `""` | Live | Disclosure policy page body (Markdown); empty uses the built-in safe-harbor text |
| `session.admin.idle_timeout` | duration string | `24h` | Live | Admin session idle expiry |
| `session.user.idle_timeout` | duration string | `24h` | Live | User session idle expiry |
| `session.extend_on_activity` | boolean | `true` | Live | Reset the idle timeout on each request |
| `security.encryption_key` | string or enum | `""` | Live | Base64 key (32 bytes) for data at rest; empty = generated at first run (secret) |
| `security.encryption_key_version` | integer | `1` | Live | Version of the at-rest key, raised by each rotation; kept in `secrets.yml` next to the key (not a secret itself) |
| `security.blocklists.enabled` | boolean | `true` | Live | Master enable/disable for all blocklist enforcement |
| `security.blocklists.extra_sources` | list | `[]` | Live | Blocklist sources the operator adds (the built-in firehol_level1 is always on) |
| `security.allowlist` | list | `[]` | Live | A YAML list of IPs and CIDR ranges that bypass blocklists and country blocking. Each entry is an object with a required `cidr` (an IP or a CIDR) and an optional `description`, as in "Allowlist" of PART 12; a bare string entry is accepted as the `cidr` of an entry with no description. An entry whose `cidr` does not parse is invalid and skipped with one warning. The entries of the configuration example are illustrative, never defaults |
| `security.blocklists.auto_update` | boolean | `true` | Live | Auto-update all enabled blocklists on schedule |
| `security.blocklists.action` | string or enum | `reject` | Live | Action when a blocked IP connects reject = return 403 Forbidden drop = close connection silently (no response) |
| `security.blocklists.log_blocked` | boolean | `true` | Live | Log blocked requests |
| `security.blocklists.reject_message` | string or enum | `""` | Live | Custom 403 text; empty uses the translated `errors.forbidden` |
| `security.ip_block.enabled` | boolean | `true` | Live | Block abusive IPs |
| `security.ip_block.escalation` | boolean | `true` | Live | Lengthen the block of a repeat offender |
| `security.ip_block.first_duration` | duration string | `1h` | Live | First block length |
| `security.ip_block.max_duration` | duration string | `7d` | Live | Longest block |
| `security.reports.retention_days` | integer | `365` | Live | Days closed security reports are kept |
| `security.mfa.enabled` | boolean | `false` | Live | Require two-factor authentication for administrators |
| `security.mfa.methods` | list | `[totp, passkey]` | Live | Allowed two-factor methods: a YAML list (a JSON array in the API) of `totp` and `passkey`, at least one; only a listed method can be enrolled and counts toward the requirement of `security.mfa.enabled`; an empty list or another value is invalid |
| `security.blocked_ips` | list | `[]` | Live | IPs and CIDR ranges blocked at start (list) |
| `import.max_archive_size` | size string | `1G` | Live | Largest archive accepted by a user-facing import (only when IDEA.md declares one) |
| `import.max_expanded_size` | size string | `4G` | Live | Largest total expanded size of an import |
| `import.max_files` | integer | `10000` | Live | Most files in an import archive |
| `import.max_file_size` | size string | `512M` | Live | Largest single extracted file |
| `import.max_ratio` | integer | `100` | Live | Largest expanded-to-compressed ratio (100 = 100:1) |
| `restore.max_archive_size` | size string | `20GB` | Live | Largest disaster-recovery archive file |
| `restore.max_expanded_size` | size string | `50GB` | Live | Largest total size of the expanded base plus incremental |
| `restore.max_files` | integer | `1000000` | Live | Most entries in the expansion |
| `restore.max_path_length` | integer | `4096` | Live | Longest entry path in bytes |
| `proxy.trusted` | list | `[]` | Live | Additional IPs/CIDRs to trust (the always-trusted ranges are never listed here) |
| `proxy.ip_header` | string or enum | `auto` | Live | Header that carries the client IP |
| `url_detection.learning` | boolean | `true` | Live | Enable smart domain learning |
| `url_detection.min_samples` | integer | `3` | Live | Trusted-proxy requests before a learned host counts (an integer from 1 to 1000; anything else is rejected with `422`) |
| `url_detection.sample_window` | size string | `5m` | Live | Time window for pattern analysis (a duration from `1m` to `24h`; anything else is rejected with `422`) |
| `url_detection.log_changes` | boolean | `true` | Live | Log domain changes to application log |
| `url_detection.live_reload` | boolean | `true` | Live | Allow live reload without restart |
| `token.max_linked` | integer | `25` | Live | Most active linked tokens per owner |
| `notify.email.smtp_host` | string or enum | `""` | Live | SMTP host; empty autodetects a local server |
| `notify.email.smtp_port` | integer | `587` | Live | SMTP port |
| `notify.email.smtp_username` | string or enum | `""` | Live | SMTP user |
| `notify.email.smtp_password` | string or enum | `""` | Live | SMTP password (secret) |
| `notify.email.smtp_tls` | string or enum | `auto` | Live | `auto`, `starttls`, `tls` or `none` |
| `notify.email.from_name` | string or enum | `""` | Live | Sender name; empty = the application title |
| `notify.email.from_email` | string or enum | `""` | Live | Sender address; empty = `no-reply@{fqdn}` |
| `notify.email.reply_to` | string or enum | `""` | Live | Reply-To address of outgoing e-mail; empty = none |
| `notify.database_error.enabled` | boolean | `true` | Live | Notify on repeated database errors |
| `notify.database_error.failures` | integer | `3` | Live | Failures before notifying |
| `notify.database_error.repeat` | duration string | `24h` | Live | Minimum time between repeats |
| `notify.disk_low.enabled` | boolean | `true` | Live | Notify when free disk space is low |
| `notify.disk_low.threshold_percent` | integer | `85` | Live | Used-space percent that triggers it |
| `notify.disk_low.repeat` | duration string | `24h` | Live | Minimum time between repeats |
| `notify.webui.position` | string or enum | `top-right` | Live | Toast position |
| `notify.webui.duration` | integer | `3` | Live | Success and info toast seconds (0 = manual) |
| `notify.webui.warning_duration` | integer | `5` | Live | Warning toast seconds (0 = manual) |
| `notify.email.events_startup` | boolean | `false` | Live | E-mail on startup |
| `notify.email.events_shutdown` | boolean | `false` | Live | E-mail on shutdown |
| `notify.email.events_backup_complete` | boolean | `false` | Live | E-mail on backup complete |
| `notify.email.events_backup_failed` | boolean | `true` | Live | E-mail on backup failed |
| `notify.email.events_ssl_expiring` | boolean | `true` | Live | E-mail on ssl expiring |
| `notify.email.events_ssl_renewed` | boolean | `false` | Live | E-mail on ssl renewed |
| `notify.email.events_ssl_renewal_failed` | boolean | `true` | Live | E-mail on ssl renewal failed |
| `notify.email.events_security_alert` | boolean | `true` | Live | E-mail on security alert |
| `notify.email.events_scheduler_error` | boolean | `true` | Live | E-mail on scheduler error |
| `notify.email.events_update_available` | boolean | `false` | Live | E-mail on update available |
| `notify.email.events_update_installed` | boolean | `true` | Live | E-mail on update installed |
| `notify.email.events_update_failed` | boolean | `true` | Live | E-mail on update failed |
| `notify.email.events_update_staged` | boolean | `true` | Live | E-mail on update staged |
| `notify.email.ssl_expiring_days` | integer | `7` | Live | Largest urgent rung that is e-mailed: 7, 3 or 1 |
| `notify.email.events_ip_blocked` | boolean | `false` | Live | E-mail on an IP block other than the abuse-detection block, which always emails (through the `security_alert` template) |
| `contact.admin.email` | string or enum | `"webmaster@{fqdn}"` | Live | Server-internal recipient (RFC 2142 role mailbox, never public); empty is the same as unset. |
| `contact.admin.webhooks_telegram` | string or enum | `""` | Live | Telegram webhook URL for admin contact messages |
| `contact.admin.webhooks_discord` | string or enum | `""` | Live | Discord webhook URL for admin contact messages |
| `contact.admin.webhooks_slack` | string or enum | `""` | Live | Slack webhook URL for admin contact messages |
| `contact.admin.webhooks_generic` | string or enum | `""` | Live | Generic webhook URL for admin contact messages |
| `contact.security.email` | string or enum | `"security@{fqdn}"` | Live | RFC 2142 standard role mailbox |
| `contact.security.webhooks_telegram` | string or enum | `""` | Live | Telegram webhook URL for security contact messages |
| `contact.security.webhooks_discord` | string or enum | `""` | Live | Discord webhook URL for security contact messages |
| `contact.security.webhooks_slack` | string or enum | `""` | Live | Slack webhook URL for security contact messages |
| `contact.security.webhooks_generic` | string or enum | `""` | Live | Generic webhook URL for security contact messages |
| `contact.abuse.email` | string or enum | `""` | Live | RFC 2142 standard role mailbox is abuse@{fqdn} — opt in explicitly |
| `contact.abuse.webhooks_telegram` | string or enum | `""` | Live | Telegram webhook URL for abuse contact messages |
| `contact.abuse.webhooks_discord` | string or enum | `""` | Live | Discord webhook URL for abuse contact messages |
| `contact.abuse.webhooks_slack` | string or enum | `""` | Live | Slack webhook URL for abuse contact messages |
| `contact.abuse.webhooks_generic` | string or enum | `""` | Live | Generic webhook URL for abuse contact messages |
| `contact.dpo.name` | string or enum | `""` | Live | Data protection officer name |
| `contact.dpo.email` | string or enum | `""` | Live | Data protection officer e-mail |
| `contact.general.email` | string or enum | `""` | Live | General contact e-mail; empty means there is no PUBLIC general address (`{api_contact}` is omitted and the privacy page's DPO fallback shows no address) while delivery to the `general` recipient still goes to `contact.admin.email` ("Resolution Order Per Role") |
| `contact.general.webhooks_telegram` | string or enum | `""` | Live | Telegram webhook URL for general contact messages |
| `contact.general.webhooks_discord` | string or enum | `""` | Live | Discord webhook URL for general contact messages |
| `contact.general.webhooks_slack` | string or enum | `""` | Live | Slack webhook URL for general contact messages |
| `contact.general.webhooks_generic` | string or enum | `""` | Live | Generic webhook URL for general contact messages |
| `scheduler.geoip_update.enabled` | boolean | `true` | Live | Run the geoip update task |
| `scheduler.geoip_update.schedule` | schedule string | `random minute on Sunday from 03:00 to 05:59, saved at first run ("Randomized start time")` | Live | Cron expression or `@every {duration}` |
| `scheduler.geoip_update.retry_on_fail` | boolean | `true` | Live | Retry the geoip update task after a failure |
| `scheduler.geoip_update.retry_delay` | duration string | `1h` | Live | Wait before the retry |
| `scheduler.blocklist_update.enabled` | boolean | `true` | Live | Run the blocklist update task |
| `scheduler.blocklist_update.schedule` | schedule string | `random minute from 03:00 to 05:59, saved at first run ("Randomized start time")` | Live | Cron expression or `@every {duration}` |
| `scheduler.blocklist_update.retry_on_fail` | boolean | `true` | Live | Retry the blocklist update task after a failure |
| `scheduler.blocklist_update.retry_delay` | duration string | `1h` | Live | Wait before the retry |
| `scheduler.cve_update.enabled` | boolean | `true` | Live | Run the cve update task |
| `scheduler.cve_update.schedule` | schedule string | `random minute from 03:00 to 05:59, saved at first run ("Randomized start time")` | Live | Cron expression or `@every {duration}` |
| `scheduler.cve_update.retry_on_fail` | boolean | `true` | Live | Retry the cve update task after a failure |
| `scheduler.cve_update.retry_delay` | size string | `5m` | Live | Wait before the retry |
| `scheduler.log_rotation.enabled` | boolean | `true` | Live | Run the log rotation task |
| `scheduler.log_rotation.schedule` | schedule string | `"0 0 * * *"` | Live | Cron expression or `@every {duration}` |
| `scheduler.token_cleanup.enabled` | boolean | `true` | Live | Run the token cleanup task |
| `scheduler.token_cleanup.schedule` | schedule string | `"@every 15m"` | Live | Cron expression or `@every {duration}` |
| `scheduler.backup_daily.enabled` | boolean | `true` | Live | Run the backup daily task |
| `scheduler.backup_daily.schedule` | schedule string | `"0 2 * * *"` | Live | Cron expression or `@every {duration}` |
| `scheduler.ssl_renewal.enabled` | boolean | `true` | Live | Run the ssl renewal task |
| `scheduler.ssl_renewal.schedule` | schedule string | `"0 3 * * *"` | Live | Cron expression or `@every {duration}` |
| `scheduler.healthcheck_self.enabled` | boolean | `true` | Live | Run the healthcheck self task |
| `scheduler.healthcheck_self.schedule` | schedule string | `"@every 5m"` | Live | Cron expression or `@every {duration}` |
| `scheduler.timezone` | string or enum | `America/New_York` | Live | Timezone of scheduled tasks |
| `scheduler.catch_up_window` | duration string | `1h` | Live | Catch-up window |
| `scheduler.cookie_key_rotation.schedule` | schedule string | `"20 3 * * *"` | Live | Cron expression or `@every {duration}` |
| `scheduler.update_check.schedule` | schedule string | `random minute from 03:00 to 05:59, saved at first run ("Randomized start time")` | Live | Cron expression or `@every {duration}` |
| `scheduler.update_check.enabled` | boolean | `true` | Live | Run the update check task |
| `scheduler.public_ip_refresh.schedule` | schedule string | `"@every 12h"` | Live | Cron expression or `@every {duration}` |
| `scheduler.public_ip_refresh.enabled` | boolean | `true` | Live | Run the public ip refresh task |
| `scheduler.keyserver_retry.schedule` | schedule string | `"@every 15m"` | Live | Cron expression or `@every {duration}` |
| `scheduler.keyserver_retry.enabled` | boolean | `true` | Live | Run the keyserver retry task |
| `scheduler.backup_hourly.schedule` | schedule string | `"@hourly"` | Live | Cron expression or `@every {duration}` |
| `scheduler.backup_hourly.enabled` | boolean | `false` | Live | Run the backup hourly task |
| `scheduler.database_check.schedule` | schedule string | `"@every 1m"` | Live | Cron expression or `@every {duration}` |
| `scheduler.disk_check.schedule` | schedule string | `"@every 5m"` | Live | Cron expression or `@every {duration}` |
| `scheduler.security_cleanup.enabled` | boolean | `true` | Live | Run the security cleanup task |
| `scheduler.security_cleanup.schedule` | schedule string | `"30 3 * * *"` | Live | Cron expression or `@every {duration}` |
| `scheduler.ip_block_cleanup.enabled` | boolean | `true` | Live | Run the ip block cleanup task |
| `scheduler.ip_block_cleanup.schedule` | schedule string | `"@every 1m"` | Live | Cron expression or `@every {duration}` |
| `scheduler.health_probe.enabled` | boolean | `true` | Live | Run the health probe task |
| `scheduler.health_probe.schedule` | schedule string | `"@every 30s"` | Live | Cron expression or `@every {duration}` |
| `scheduler.disk_check.enabled` | boolean | `true` | Live | Run the disk check task |
| `scheduler.database_check.enabled` | boolean | `true` | Live | Run the database check task |
| `maintenance.self_healing.retry_interval` | duration string | `30s` | Live | Time between recovery attempts |
| `maintenance.self_healing.max_attempts` | integer | `0` | Live | Attempts before giving up; 0 = unlimited |
| `maintenance.cleanup.disk_threshold` | integer | `90` | Live | Start cleanup above this used-disk percent |
| `maintenance.cleanup.log_retention_days` | integer | `7` | Live | Days of logs kept by cleanup |
| `maintenance.notify.on_enter` | boolean | `true` | Live | Email when maintenance mode starts (the `maintenance_entered` template, to `contact.admin.email`; needs email configured) |
| `maintenance.notify.on_exit` | boolean | `true` | Live | The one switch of the `maintenance_recovered` email, sent to `contact.admin.email` when the server leaves maintenance mode (needs email configured); it gates no other notification, and the `server.maintenance_exited` audit event is written either way |
| `backup.dir` | path string | `{backup_dir}` | Restart | Backup directory (`--backup`, then `BACKUP_DIR`, then this key) |
| `backup.encryption.enabled` | boolean | `false` | Live | Derived and read-only: `true` exactly when a backup password is set, so it is `false` until the operator sets one (the password is optional) |
| `backup.retention.max_backups` | integer | `1` | Live | Most backups kept (1-365) |
| `backup.retention.keep_weekly` | integer | `0` | Live | Weekly backups kept (0-52) |
| `backup.retention.keep_monthly` | integer | `0` | Live | Monthly backups kept (0-12) |
| `backup.retention.keep_yearly` | integer | `0` | Live | Yearly backups kept (0-10) |
| `backup.retention.max_total_size` | string or enum | `"10%"` | Live | Hard cap on the total size of all backups |
| `backup.encryption.password` | string or enum | `""` | Live | Backup encryption password (secret); setting it turns encryption on |
| `cli.binary_download.dir` | path string | `{data_dir}/cli` | Live | Directory holding the release files the server distributes (a directory: a change needs a restart) |
| `cli.binary_download.require_auth` | boolean | `false` | Live | `true`: the CLI binary download needs an `Authorization: Bearer` token; `false`: it is public |
| `update.branch` | string or enum | `stable` | Live | Release channel |
| `update.auto_install` | boolean | `false` | Live | Install updates the update check finds (false: notify only) |
| `update.defer_days` | integer | `0` | Live | Adopt a release only after it is this many days old (0-365) |
| `geoip.deny_countries` | list | `[]` | Live | Block these ISO country codes |
| `geoip.allow_countries` | list | `[]` | Live | Allow only these ISO country codes (wins over deny) |
| `geoip.unknown_behavior` | string or enum | `allow` | Live | `allow` or `block` for a request whose successful lookup finds no country (`UNKNOWN`); independent of the country allowlist, so `allow` keeps those requests unrestricted even when an allowlist is set |
| `geoip.content_restrictions` | map | `{}` | Live | Map of ISO country code to restricted content IDs |
| `geoip.presets` | map | `{}` | Live | Named country lists reused in allow and deny |
| `privacy.data.sold` | boolean | `false` | Live | Declare that user data is sold (true selects the sale notice) |
| `privacy.data.stored_on_server` | boolean | `true` | Live | Where is user data stored? All data on this server (not third-party cloud) |
| `privacy.data.sharing` | list | `[{condition: analytics, when: "Tracking configured (tracking.type set) AND user consents", data: "Page views, browser type, country; the provider also receives the visitor's IP address, because the visitor's browser contacts it"}, {condition: email, when: "SMTP configured for sending emails", data: "Email address, message content"}, {condition: user_initiated, when: "User explicitly shares content (social buttons, exports)", data: "Whatever user chooses to share"}]` | Live | When data MAY be shared with third parties |
| `privacy.retention.period` | string or enum | `"Account data is retained while your account is active. Upon account deletion, all personal data is permanently deleted within 30 days. Anonymized analytics data may be retained for up to 12 months."` | Live | How long user data is kept (shown on privacy page) |
| `privacy.retention.export_available` | boolean | `true` | Live | Can users export their data? |
| `privacy.retention.deletion_available` | boolean | `true` | Live | Can users delete their account? |
| `privacy.consent.show_until_acknowledged` | boolean | `true` | Live | Show the banner until the visitor acts |
| `privacy.consent.message` | string or enum | `"In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data is stored on our servers and is never sold."` | Live | Non-essential cookies and tracking are OPT-IN |
| `privacy.consent.message_if_sold` | string or enum | `"In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data may be shared with or sold to third parties as described in our Privacy Policy."` | Live | Banner message when `privacy.data.sold` is `true` (dynamic) |
| `privacy.consent.policy_text` | string or enum | `"Privacy Policy"` | Live | Privacy policy link |
| `privacy.consent.policy_url` | string or enum | `"/server/privacy"` | Live | Privacy policy URL |
| `privacy.consent.policy_version` | string or enum | `"1"` | Live | Policy version recorded with every consent event |
| `privacy.consent.buttons_decline` | string or enum | `"Decline"` | Live | Decline button text |
| `privacy.consent.buttons_accept` | string or enum | `"I Agree"` | Live | Accept button text |
| `privacy.consent.show_preferences` | boolean | `true` | Live | Show "Manage Preferences" link for granular control |
| `privacy.consent.preferences_text` | string or enum | `"Manage Preferences"` | Live | Preferences link text |
| `privacy.cookies.preferences_enabled` | boolean | `true` | Live | Offer the preferences cookie category |
| `privacy.cookies.analytics_enabled` | boolean | `true` | Live | Offer the analytics cookie category |
| `privacy.third_party.services` | list | `[]` | Live | Third-party services declared to visitors (list) |
| `compliance.gdpr` | boolean | `false` | Live | All disabled by default - enable individually |
| `compliance.ccpa` | boolean | `false` | Live | Declare CCPA compliance |
| `compliance.hipaa` | boolean | `false` | Live | Declare HIPAA compliance |
| `compliance.soc2` | boolean | `false` | Live | Declare SOC2 compliance |
| `compliance.pci_dss` | boolean | `false` | Live | Declare PCI_DSS compliance |
| `compliance.iso27001` | boolean | `false` | Live | Declare ISO27001 compliance |
| `compliance.fedramp` | boolean | `false` | Live | Declare FEDRAMP compliance |
| `compliance.lgpd` | boolean | `false` | Live | Declare LGPD compliance |
| `compliance.pipeda` | boolean | `false` | Live | Declare PIPEDA compliance |
| `compliance.appi` | boolean | `false` | Live | Declare APPI compliance |
| `compliance.pdpa` | boolean | `false` | Live | Declare PDPA compliance |
| `tracking.type` | string or enum | `""` | Live | `google`, `matomo`, `piwik`, `owa`, `fathom`, `plausible`, `umami`, `simple`, `cloudflare` or `none` |
| `tracking.id` | string or enum | `""` | Live | Tracking/Site ID (format depends on type) |
| `tracking.url` | string or enum | `""` | Live | Self-hosted analytics URL (required for matomo, piwik, owa, umami) |
| `third_party.maps.enabled` | boolean | `false` | Live | The project's source sets the default |
| `third_party.maps.provider` | string or enum | `openstreetmap` | Live | openstreetmap or custom |
| `third_party.maps.tile_url` | string or enum | `"https://tile.openstreetmap.org/{z}/{x}/{y}.png"` | Live | Map tile URL template |
| `third_party.maps.attribution` | string or enum | `"© OpenStreetMap contributors"` | Live | Map attribution text |
| `third_party.maps.proxy` | boolean | `false` | Live | `true`: the server fetches the tiles and no browser contacts the provider |
| `third_party.maps.geocoder_url` | string or enum | `"https://nominatim.openstreetmap.org"` | Live | Geocoder URL |
| `branding.title` | string or enum | `{app_name}` | Live | The application name shown everywhere (brand, page titles, About, email `{app_name}`): the IDEA.md project variable `app_name` (the display name, for example `Jokes API`; `project_name` when `app_name` is absent), never the lowercase slug unless that is the display name; setting the key overrides it |
| `branding.tagline` | string or enum | `""` | Live | Short slogan: one string, or a map of language tag to string |
| `branding.description` | string or enum | `""` | Live | Longer description for page metadata (meta and OpenGraph description, manifest, `llms.txt`, health); it never replaces the visible About content, which comes from IDEA.md |
| `branding.favicon` | string or enum | `""` | Live | https URL, data |
| `branding.logo` | string or enum | `""` | Live | https URL, data |
| `branding.content.{name}.format` | string or enum | `md` | Live | `md` (default), `html` or `txt`; `header` and `footer` are `html` only. `{name}` is `header`, `about`, `privacy`, `terms` or `footer` ("Page Content") |
| `branding.content.{name}.body` | string or enum | `(empty)` | Live | One string for every language, or a map from language code to string with an optional `default` key (`{ default: ..., fr: ... }`); empty or absent means no entry: the built-in content alone |
| `seo.keywords` | list | `[]` | Live | Meta keywords (list) |
| `seo.author` | string or enum | `""` | Live | Author/organization name |
| `seo.og_image` | string or enum | `""` | Live | OpenGraph image URL for social sharing |
| `seo.twitter_handle` | string or enum | `""` | Live | Twitter @handle for cards |
| `seo.title_separator` | string or enum | `" - "` | Live | Separator between the title and the tagline in the `<title>` element |
| `seo.meta_tags` | map | `{}` | Live | Extra `<meta name="..." content="...">` tags |
| `seo.canonical` | string or enum | `""` | Live | Absolute https URL that replaces the request origin in canonical and og:url links |
| `seo.noindex` | boolean | `false` | Live | true = every page is marked noindex,nofollow (a private instance) |
| `seo.opengraph.enabled` | boolean | `true` | Live | false = no og:* tags |
| `seo.opengraph.type` | string or enum | `website` | Live | og:type |
| `seo.opengraph.site_name` | string or enum | `""` | Live | og:site_name |
| `seo.twitter.enabled` | boolean | `true` | Live | false = no twitter:* tags |
| `seo.twitter.card` | string or enum | `summary_large_image` | Live | summary or summary_large_image |
| `seo.twitter.creator` | string or enum | `""` | Live | @handle of the content creator |
| `seo.verification.google` | string or enum | `""` | Live | Google Search Console verification code |
| `seo.verification.bing` | string or enum | `""` | Live | Bing Webmaster Tools |
| `seo.verification.yandex` | string or enum | `""` | Live | Yandex Webmaster |
| `seo.verification.baidu` | string or enum | `""` | Live | Baidu Webmaster |
| `seo.verification.pinterest` | string or enum | `""` | Live | Pinterest verification |
| `seo.verification.facebook` | string or enum | `""` | Live | Facebook domain verification |
| `seo.verification.custom` | list | `[]` | Live | Custom meta tags (see below) |
| `seo.sitemap.max_urls` | integer | `50000` | Live | Sitemap protocol limit |
| `seo.sitemap.include_images` | boolean | `false` | Live | Add <image:image> entries for each page's images (see "Sitemap images") |
| `seo.feed.max_items` | integer | `50` | Live | Entries per feed |
| `seo.feed.title` | string or enum | `""` | Live | Channel/feed title |
| `page.contact.enabled` | boolean | `true` | Live | Enable the report form (security, abuse, DMCA, privacy) |
| `page.contact.captcha` | string or enum | `simple` | Live | Captcha type: `simple`, `recaptcha` or `hcaptcha` |
| `page.contact.captcha_site_key` | string or enum | `""` | Live | Provider keys, required only for recaptcha and hcaptcha (ignored for simple) |
| `page.contact.captcha_secret_key` | string or enum | `""` | Live | Captcha secret (secret) |
| `page.contact.success_message` | string or enum | `"Thank you for your message. We'll respond soon."` | Live | Success message after form submission |
| `page.help.content` | string or enum | `""` | Live | Help page content (markdown supported) Project-specific - must be defined per application |
| `page.help.mcp` | string or enum | `""` | Live | MCP help section (#project), appended after the base MCP help sections |
| `i18n.default_language` | string or enum | `en` | Live | Language used when the visitor has no preference |
| `i18n.available_languages` | list | `[en, es, fr, de, it, ar]` | Live | Languages offered in the language picker (enabled languages); the shown default is the required minimum, and every extra locale the project embeds and registers is added to it |
| `debug.pprof` | boolean | `true` | Live | Serve pprof under `/debug/pprof/` in debug mode |
| `debug.log_queries` | boolean | `true` | Live | Log SQL queries in debug mode |
| `debug.log_cache` | boolean | `true` | Live | Log cache operations in debug mode |
| `debug.log_bodies` | boolean | `false` | Live | Log request and response bodies in debug mode |
| `debug.max_body_log_size` | size string | `10KB` | Live | Largest body logged |
| `debug.block_profile_rate` | integer | `1` | Live | Block profile rate (0 = off) |
| `debug.mutex_profile_fraction` | integer | `1` | Live | Mutex profile fraction (0 = off) |
| `debug.runtime_endpoints` | boolean | `true` | Live | Serve runtime endpoints in debug mode |
| `healthz.root.enabled` | boolean | `false` | Live | Also mount `/healthz` on the same handler as `/server/healthz` |

### IDEA provider keys

These five server settings are specified in IDEA.md and are stored in `server.yml` except `provider.api_key`, which is secret data in `secrets.yml`. `CASAI_PROVIDER_API_KEY` is the every-start environment override.

| Key | Type | Default | Apply | Meaning |
| --- | --- | --- | --- | --- |
| `provider.type` | string or enum | `openai-compatible` | Live | Selects the OpenAI-compatible or Anthropic-compatible request protocol. |
| `provider.base_url` | URL string | `empty` | Live | Custom provider endpoint; empty selects the protocol public endpoint. |
| `provider.model` | string | `empty` | Live | Model identifier; a session requires a configured model. |
| `provider.timeout` | duration string | `2m` | Live | Request timeout; greater than zero and no more than 10m. |
| `provider.api_key` | secret string | `empty` | Live | Server credential from secrets.yml; CASAI_PROVIDER_API_KEY overrides it at every start. |

### Runtime log delivery

The server writes process records to `server.log` and HTTP request records to
the configured `log.access.file` (default `access.log`). Access entries include
the request ID in every supported format. `apache`, `apache_common`, and
`nginx` use their documented line layouts; `json` writes one JSON object per
line; `custom` accepts the access placeholders listed in the key description.
Invalid custom layouts and unsafe file names fall back with a warning.

Remote delivery is disabled by default. When enabled, syslog and Loki each use
their own asynchronous bounded queue. Queue overflow drops the newest event,
increments `casai_remote_log_dropped_events_total{sink=...}`, and emits a
rate-limited local warning. The sinks forward access, server, error, audit, and
security streams by default. Debug forwarding requires the independent
`log.syslog.forward_debug` or `metrics.loki.debug` switch and active debug
logging.

Syslog sends RFC 5424 records over UDP, octet-counted TCP, or TLS over TCP.
UDP and TCP default to port 514; TLS defaults to 6514. An absolute Unix socket
path is supported with UDP or TCP. TLS uses TLS 1.2 or newer and verifies the
server by default. Optional CA and mutual TLS files are resolved within
`{config_dir}/ssl/`; the client private key must have mode `0600`.

When `metrics.loki.enabled` is `true`, configure a full push URL ending in
`/loki/api/v1/push`; an empty URL is a startup error. Bearer and Basic
credentials belong in `secrets.yml`, never in the URL. HTTPS is recommended;
HTTP is accepted only for loopback, private, or carrier-grade NAT addresses.
The status endpoint reports only local delivery state and never probes Loki.

## Complete environment variable classes

The following lists are closed for configuration overrides. Every-start values override files and are not written back. Directory variables locate files or directories on every startup. Init-only values seed configuration on the first run only. `${NAME}` references inside a saved string are separately resolved on every configuration load. `DISPLAY`, `WAYLAND_DISPLAY`, `container`, service-manager markers, remote-session markers, shell detection, platform base-directory variables, `LANG`, and `LC_ALL` are operational inputs and do not override configuration keys.

| Class | Variables | Behavior |
| --- | --- | --- |
| Every start | `NO_COLOR`, `TERM`, `DOMAIN`, `HOSTNAME`, `PORT`, `LISTEN`, `MODE`, `DEBUG`, `PID_FILE`, `TZ`, `CASAI_OUTPUT_COLOR`, `CASAI_OUTPUT_EMOJI`, `CASAI_PROVIDER_API_KEY` | CLI/runtime flags and deployment values. `NO_COLOR` disables color; `TERM=dumb` forces CLI behavior; `HOSTNAME` is the OS hostname fallback; `MODE` selects production/development/debug while `DEBUG` is an independent debug flag. `PID_FILE` is an operational path and `DEBUG` is not stored in config. |
| Directory, every start | `CONFIG_DIR`, `DATA_DIR`, `LOG_DIR`, `DATABASE_DIR`, `BACKUP_DIR`, `CACHE_DIR` | Flags win where available, then the environment variable, then its matching config directory key and platform default. `CONFIG_DIR` locates config files and has no effective `config.dir` override. `DATABASE_DIR` has no config key and locates SQLite files. |
| Command-scoped | `CASAI_BACKUP_PASSWORD`, `CASAI_BACKUP_PASSWORD_NEW`, `CASAI_UPDATE_ATTEMPT` | Read only by the named restore/backup-test command or the internally re-executed update candidate. They are never stored or logged. |
| Init-only: branding | `APPLICATION_NAME`, `APPLICATION_TAGLINE` | Seed `branding.title` and `branding.tagline` on first run. |
| Init-only: database | `DB_TYPE`, `DB_HOST`, `DB_TOKEN`, `DATABASE_URL` | Seed the connection on first run. `DATABASE_URL` wins over separate `DB_*` fields; `DATABASE_DRIVER` is a deprecated alias for `DB_TYPE`. Credentials are stored in secrets.yml. |
| Init-only: cache | `CACHE_URL`, `CACHE_TYPE`, `CACHE_HOST`, `CACHE_PORT`, `CACHE_DB`, `CACHE_USER`, `CACHE_PASSWORD` | Seed the cache connection on first run. `CACHE_URL` wins over separate values; a credential is stored in secrets.yml. |
| Init-only: SMTP | `SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_PASSWORD`, `SMTP_TLS`, `SMTP_FROM_NAME`, `SMTP_FROM_EMAIL` | Seed mail settings on first run. `SMTP_PASSWORD` is stored in secrets.yml. |

The aliases `{PROJECT_NAME}_OUTPUT_COLOR` and `{PROJECT_NAME}_OUTPUT_EMOJI` are concretely `CASAI_OUTPUT_COLOR` and `CASAI_OUTPUT_EMOJI`. The only undeclared environment lookup allowed for configuration is a name explicitly referenced by `${NAME}` or `${NAME:-default}` in a saved string; unset references without a default resolve to an empty string.

## Upgrade behavior

At startup, `server.yaml` is renamed to `server.yml` only when the canonical file is absent; otherwise the canonical file wins and the legacy file is ignored with one warning. The old `yaml.d/` directory is renamed to `server.d/` only when `server.d/` is absent. Legacy setting names are migrated in place in the file that supplied them, after a byte-for-byte `.bak` copy; canonical values win unless a specific conflict rule says otherwise. Secrets found in ordinary config files move to `secrets.yml` under the secret migration rules. The server does not move ordinary settings between base files and drop-ins.

| Legacy name or family | Upgrade behavior |
| --- | --- |
| `ssl.letsencrypt.dns_credentials_{NAME}` (one flat key per credential) | the entry `NAME` of the `ssl.letsencrypt.dns_credentials` map; when both define the same `NAME` the map entry wins and the flat key is dropped with one warning that names it |
| `server.{section}.…` (every key of the previous layout) | the new key: `{section}.…` for every section except the process identity keys, which stay `server.{key}`; renamed sections `logs` → `log`, `database` → `db`, `rate_limit` and `limits` → `limit`, `notifications` → `notify`, `users` → `user`, `orgs` → `org`, `pages` → `page`, `tokens` → `token`, `trusted_proxies` → `proxy`; `{kind}.format` → `{kind}.type` and `{kind}.filename` → `{kind}.file` under `log`; `logs.loki.*` → `metrics.loki.*` (`push_url` → `url`, `tenant_id` → `tenant`, `auth_bearer_token` → `token.push`); `metrics.auth.tokens.{service}` → `metrics.{service}.token` (`metrics.loki.token.pull` for `loki`); `server.pidfile` → `server.pid`; `server.cors` → `web.cors`; `server.csrf.*` → `web.csrf.*`; **precedence and the tail rule:** a more specific row of this table always wins over this general row (the specific row is applied alone); otherwise the `server.` prefix is dropped, the renamed section is applied, and a key that is then deeper than FOUR levels keeps its first three levels and joins the rest with `_` as the fourth (a key with no row of its own, such as `server.web.cache.static.max.age`, becomes `web.cache.static.max_age`); a key of four levels or fewer is unchanged apart from the rename; **language-map keys are exempt from the tail rule**: below `branding.content.{name}.body`, `branding.tagline` and `branding.description` the last level is a language tag (or `default`), data and not a key word, so `server.branding.content.about.body.default` becomes `branding.content.about.body.default` and keeps its map form, never `body_default` |
| `server.email.smtp.host`, `.port`, `.username`, `.tls` and `server.notifications.email.smtp.host`, `.port`, `.username`, `.tls` (these SMTP rows win over the general `server.{section}` row above, which would give a wrong key) | `notify.email.smtp_host`, `notify.email.smtp_port`, `notify.email.smtp_username`, `notify.email.smtp_tls` (the value is kept; a canonical destination value wins) |
| `server.email.smtp.password`, `server.notifications.email.smtp.password` | `notify.email.smtp_password`, renamed in the file where it was found; the secret rule ("Operator-set values") then moves it to `secrets.yml` at the same start |
| `server.email.from_name`, `.from_email` and `server.notifications.email.from_name`, `.from_email` | `notify.email.from_name`, `notify.email.from_email` (the value is kept; a canonical destination value wins) |
| `metrics.loki.token` (the earlier single token) | `metrics.loki.token.push`, renamed IN PLACE first like every row; because the push token is a credential, the credential rule of "Secrets File" then moves it to `secrets.yml` in the same start (the one move the server makes between files). On a directory that cannot be written both steps are skipped and the key is READ as `metrics.loki.token.push` for that run with the one warning. A `metrics.loki.token.pull` is generated when none is set |
| `server.logging.*` | `log.*` (`access_format` becomes `log.access.type`, `level` becomes `log.level`; the per-kind `filename` becomes `file` and `format` becomes `type`, as in the `{kind}` row above, while `rotate` and `keep` keep their names) |
| `server.schedule.{id}` scalar schedule | `scheduler.{id}.schedule`; preserve the exact schedule value and all other task fields. A canonical destination value wins; otherwise copy the legacy value. Unknown IDs or malformed values remain in the `.bak` of their file, are not silently discarded, and produce one warning. |
| `scheduler.log_rotation.compress` (the task-wide switch of earlier versions) | `log.compress` (it applied to every log, so it becomes the global default and never only the audit key; a canonical `log.compress` or `log.audit.compress` value wins) |
| `server.web.*` | `web.*` |
| `server.web.cookie_consent.message`, `.policy_url` | `privacy.consent.message`, `privacy.consent.policy_url` (`cookie_consent.enabled` is removed) |
| `server.security_headers.hsts`, `.hsts_max_age` | `web.hsts.enabled`, `web.hsts.max_age_seconds` (the other `security_headers.*` keys are removed: the spec fixes them) |
| `server.security.hsts.*` | `web.hsts.*` |
| `server.security.nel.*` | `web.headers.nel_*` |
| `server.security.headers.clear_site_data.*` | `web.headers.clear_site_data_*`; this retained compatibility alias is normalized to the canonical path before hot-reload classification (the other `server.security.headers.*` keys are removed) |
| `server.security.csrf.*`, `web.csrf.*` | `web.csrf.*` |
| `server.title`, `server.description` | `branding.title`, `branding.description` |
| `server.seo.default_title`, `.default_description` | `branding.title`, `branding.description` (only when that key is unset or empty) |
| `server.seo.opengraph.image`, `.opengraph.description` | `seo.og_image` (when unset), the description is removed |
| `server.seo.twitter.site` | `seo.twitter_handle` (when unset) |
| `server.seo.enabled`, `.sitemap.enabled`, `.feed.enabled` | removed (the tags, the sitemap and the feeds are always on) |
| `server.branding.logo_url`, `.favicon_url`, `.primary_color` | `branding.logo`, `branding.favicon`, `web.ui.accent` |
| `server.branding.footer_text` | `branding.content.footer` (format `html`, body: the text HTML-escaped inside a `<p>`) |
| `server.branding.theme_color`, `.source_code_url` | removed |
| `web.favicon_url`, `web.ui.favicon`, `web.ui.logo` | `branding.favicon`, `branding.favicon`, `branding.logo` |
| `web.footer.custom_html` | `branding.content.footer` (format `html`, body: the old value) |
| `server.pages.about.content`, `.privacy.content`, `.terms.content` | `branding.content.about`, `.privacy`, `.terms` (format `md`, body: the old value) |
| `server.admin.email`, `server.admin.path` (legacy keys; `server.admin_path` is the canonical path key) | `contact.admin.email`, `server.admin_path` |
| `server.https_port` | when `server.port` is a single number and `https_port` is greater than 0, folded into `server.port` as the quoted string `"{port},{https_port}"` ("Dual Port Support"); otherwise removed. An already-dual `server.port` is kept as written, and `ssl.enabled` is never changed by the migration |
| `server.ssl.dns01.provider`, `server.ssl.letsencrypt.provider` | `ssl.letsencrypt.dns_provider` (canonical provider ID); if both aliases are present and differ while the canonical key is absent, preserve both and skip their migration with degraded configuration health; equal aliases migrate once. An existing canonical value wins and both aliases are removed. |
| `server.ssl.dns01.credentials_encrypted`, `server.ssl.letsencrypt.credentials_encrypted` | decrypt `enc:v1:` using the existing `security.encryption_key`, parse a JSON object whose keys are lego environment-variable names and values are strings, then merge them into the single flat `ssl.letsencrypt.dns_credentials` map. Store the provider separately in `dns_provider`; never nest credentials under a provider key. Reject collisions with existing credential names. Never write plaintext to disk or logs. If provider, decryption, JSON validation, or merge validation fails, preserve the legacy value in the original source file and its `.bak`, leave that path unmigrated, log an error, and mark configuration health degraded with the reason `config_migration_failed`; never write plaintext or silently delete the value. |
| `server.security.webhook_secret` (the earlier single secret shared by every inbound webhook) | copied to `webhooks.{provider}.secret` of EVERY provider that IDEA.md names for a one-per-provider receiver and that has no such key yet (a present per-provider key wins), so every sender that was configured with the shared value keeps working; the credential rule of "Secrets File" then stores the keys in `secrets.yml` and the legacy key is removed from the file it was found in in the same start (`.bak` copy first, as for every row; audited as `config.secret_migrated` with key names only, never values). A shared value that is empty is discarded and each provider's secret is generated as usual. The step is idempotent, and a backup taken before it carries the legacy key and is migrated again at the next start after a restore |
| `contact.{role}.webhooks.{transport}` and `contact.{role}.webhooks.{transport}_secret` (a nested `webhooks` map, also under `server.`) | `contact.{role}.webhooks_{transport}` and `contact.{role}.webhooks_{transport}_secret`, renamed in the file where each was found; the secret rule ("Operator-set values") then moves them to `secrets.yml` at the same start; a canonical destination value wins |
| `server.security.installation_secret`, `.installation_secret_previous`, `.installation_secret_previous_expires`, `.encryption_key_previous`, `.encryption_key_previous_expires` | imported into the database `app_secrets` row of the same name when that row is missing (the legacy `..._previous_expires` keys become the canonical `{name}_previous_until` rows), then removed from the file (PART 11 → "Rotation contract") |
