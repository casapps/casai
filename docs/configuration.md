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
`/healthz` alias is disabled by default; set `healthz.root_alias: true` in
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
provider request and response payloads and credentials are never logged, even
when `debug.log_bodies` is enabled for other HTTP traffic.

After signing in to the browser, `/server/preferences` reads and writes the
same user's `tui.theme` and `defaults.lang` values through that user's relay.
`auto` maps to `system` for the CLI theme. Browser Save and preference import
write the user's `cli.yml` atomically and preserve unrelated settings. Guest
preferences remain in HttpOnly browser cookies, subject to the per-device
Preferences consent category; the public preferences API only reads and writes
those guest cookies and never uses a browser session to access `cli.yml`.
Reset restores the signed-in user's theme and language defaults, then clears
the app's non-credential browser cookies and site storage.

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
explicitly meaningful empty value. The configuration package defines the
PART 5 defaults and explicit-empty keys, and validates supported enums, ranges,
types, and dynamic branding content.

A malformed YAML file is skipped with a warning. A missing file is allowed.
On a first run, the init-only branding, SMTP, database, and cache
environment variables seed `server.yml` or `secrets.yml`; credentials and
URLs that contain credentials go to `secrets.yml`. Later environment changes
do not overwrite those files. The first server start creates `server.yml` even
when all listener values come from environment variables. A stale installation
is reset at the specification cutoff described below.

Unknown keys in `server.yml` and `server.d/*.yml` are removed when writable,
after a byte-for-byte `.bak` copy, with an atomic rewrite that keeps comments;
unknown keys produce no warning. If a file or directory cannot be rewritten,
the unknown key is ignored in memory and the source stays unchanged. Invalid
known values are ignored with a warning naming the source, line, and dotted
key, leaving the lower-precedence value in effect. A valid environment or flag
override skips validation of the exact file key it replaces. Boolean values accept the
full truthy and falsy vocabulary defined in PART 5.
`${NAME}` and `${NAME:-default}` references in string values are
expanded from the environment during configuration loading; an unset reference
without a default becomes an empty string.

The foreground server runs `WatchFiles` every five seconds for `server.yml`,
`server.d/`, `secrets.yml`, and `{data_dir}/assets/`. Each accepted snapshot
updates the server's configuration state. Invalid reloads keep the last known
good state. Changes to listener, directory, database, and other restart-only
settings are reported as requiring a restart; the active values remain in use
until then. Live reloads reconfigure blocklist sources, URL-learning policy,
and scheduler settings. Only the tasks listed under `scheduler.*` accept
operator schedule or enabled changes; all other built-in tasks keep their
fixed schedules and enabled state. The timezone applies to the running
scheduler. Task deadlines derive from the schedule and cannot be configured
as keys. Retry policy is fixed per task.
Missed occurrences within one hour run sequentially by original scheduled time
with task ID as the tie-breaker; older occurrences are skipped.
turning off `security.blocklists.enabled` removes the blocklist update task from
the live task registry, and turning it back on restores the same task ID and
history.

SMTP is checked at startup and when its live settings change. An explicit
`notify.email.smtp.host` is checked at its configured port. With an empty host,
the server tries `127.0.0.1`, `172.17.0.1`, the detected default gateway, the
FQDN, the global IPv4 address, `mail.{fqdn}`, then `smtp.{fqdn}`; each host is
tried on ports 25, 465, and 587 in that order. The first endpoint that completes
the SMTP greeting and EHLO is kept in memory. A successful detection is logged
as host and port, is not written to configuration, and is repeated at the next
start. A missing or unreachable relay disables e-mail without stopping startup
or queuing messages. Senders and maintenance notification decisions share this
verified runtime state.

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
`secrets.yml`. At startup, writable credentials in `server.yml` or a drop-in
are moved to `secrets.yml`; plaintext DNS credentials are encrypted there.
The source is backed up before its credential is removed. Symlinked or
read-only sources are still read and used, with one warning naming the key
and file. Existing installations below the reset cutoff must be configured
again. Do not put credentials in command history or source control.

## Editing a setting

`WriteConfigValue` updates one dotted key in a YAML file. It preserves comments
and other settings, creates missing parent directories with private
permissions, and replaces the target file atomically with mode `0600`. The
source-aware loaders `LoadFilesWithSources` and `LoadEffectiveWithSources`
return the winning layer and file path for each effective key. Writes target
the winning file, reject environment and flag overrides as read-only, and move
credentials into `secrets.yml`. A refused write names the file that currently
supplies the setting. There is no general-purpose CLI configuration editor or
server settings screen.

## Environment overrides currently implemented

The configuration package maps the listed values into the effective
configuration layer. `DOMAIN` is read directly by runtime hostname resolution
and has no configuration key:

| Variable | Effective key |
| --- | --- |
| `PORT` | `server.port` |
| `LISTEN` | `server.address` |
| `DOMAIN` | Runtime hostname resolution; shown in the environment group |
| `MODE` | `server.mode` for `production`/`prod`, `development`/`dev`/`devel`, or `debug` |
| `DATA_DIR` | `data.dir` |
| `LOG_DIR` | `logging.dir` |
| `CACHE_DIR` | `cache.dir` |
| `BACKUP_DIR` | `backup.dir` |
| `CASAI_PROVIDER_API_KEY` | `provider.api_key` |
| `CASAI_OUTPUT_COLOR` | `terminal.color` |
| `CASAI_OUTPUT_EMOJI` | `terminal.emoji` |

Empty environment values are omitted. Invalid `MODE` values produce one warning
and do not override the lower layer. `MODE` maps to `server.mode` and accepts
`production` (`prod`), `development` (`dev`, `devel`), or `debug`. Server
persona selection comes from `--server {user|system}` or a service manager,
or headless detection; it is not selected through `MODE` or a `server.yml`
setting. Native GUI/TUI preference comes from `display.mode` in `cli.yml`.

`CONFIG_DIR` and `DATABASE_DIR` are not entries in the merged configuration
map: they locate files or data directly. The foreground server accepts
`--config`, `--data`, `--cache`, `--log`, and `--backup`; directory precedence
is flag, environment, matching config key, then the platform default. `--pid`
overrides `PID_FILE`; without either, the server uses its platform-specific PID
path. `server.pid_file: false` disables PID file checking and creation on supported
Unix hosts; containers and Windows always skip the PID file.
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
set. Without an explicit path, `--server user` uses the `server/` subdirectory
inside each user-scope server directory, while the CLI keeps its own files in
the top-level user directories. `--server system` uses the privileged
system-scope resolver. Running as root does not select system scope by itself.

## Runtime integration

The config package owns the PART 5 key schema, built-in defaults, validation,
file layering, first-run seeding, source-aware writes, and file change watcher.
The foreground server consumes runtime mode, listener address and port, the
root health alias, TLS settings, and selected live-reload settings. The watcher
keeps active and desired snapshots, rejects invalid changes, reports
restart-required settings, and refreshes blocklist and URL-learning
configuration. Other merged settings affect behavior only where a server
subsystem consumes them; an unconsumed key does not imply runtime behavior.

`web.cors` is applied by the shared server handler to browser pages and API
routes. The default `*` allows every origin without credentials. An empty
string disables CORS headers. A configured list allows only matching explicit
origins and adds every `DOMAIN` hostname as an HTTPS origin plus origins learned
from trusted reverse proxies; `fqdn` adds the request-resolved public origin.
Credentialed requests are enabled only for a matching origin in list mode.
Preflight methods come from the matched route, and unknown routes return 404
without CORS headers. Invalid or unlisted preflight origins are rejected.

## Complete key reference

PART 5 requires every configuration option to have a documented built-in default. The tables below follow the current PART 5 key reference and IDEA.md provider settings. `Type` describes the accepted value family; enum members and special syntax are stated in `Meaning`. `Default` is the specification default, including generated and platform-resolved values.

`Live` settings take effect through configuration reload. `Restart` settings require a server restart: listener settings, directory settings, database connection settings, TLS listener setup, process-level settings (`server.mode`, `server.daemonize`, and `server.pid_file`), and `logging.audit_log.file` and `logging.audit_log.group`. The database URL is never swapped in a running process.

| Key | Type | Default | Apply | Meaning |
| --- | --- | --- | --- | --- |
| `server.port` | port or dual-port string | `{random}` | Restart | Listen port; empty picks a free port in the 64xxx range at first run, then keeps it; `0:{https}` or `none:{https}` serves HTTPS only |
| `server.address` | string or enum | `"private"` | Restart | Comma-separated `private`, IP addresses and CIDR ranges. The server binds a wildcard socket and accepts only connections whose local destination address is in this scope. A bare `0.0.0.0` is IPv4-only; `::` is dual-stack. |
| `web.enabled` | boolean | `true` | Restart | Run the web UI and its TCP listener; falsey opens no TCP listener, and everything else uses the sockets |
| `server.mode` | string or enum | `production` | Restart | `production`, `development` or `debug` (explicit opt-in) |
| `server.api_version` | string or enum | `v1` | Live | API version prefix of `/api/{api_version}/` routes |
| `server.pid_file` | boolean | `true` | Restart | Create and check the PID file at start (false: none outside containers) |
| `server.daemonize` | boolean | `false` | Restart | Detach from the terminal at start (a service manager is the normal way) |
| `server.base_path` | string or enum | `/` | Live | Path prefix when served below a sub-path; empty or `/` serves from the root |
| `server.operator_token` | string or enum | `(generated)` | Live | Operator token (secret): generated at first run when empty, kept in `secrets.yml` |
| `data.dir` | path string | `{data_dir}` | Restart | Data directory (`--data`, then `DATA_DIR`, then this key) |
| `data.nvd.url` | string or enum | `"https://nvd.nist.gov/feeds/json/cve/2.0"` | Live | Where the CVE database is downloaded from (a mirror for offline sites) |
| `data.trivy.enabled` | boolean | `false` | Live | Aqua Trivy vulnerability database (optional, for container scanning) |
| `data.trivy.url` | string or enum | `"ghcr.io/aquasecurity/trivy-db:2"` | Live | Where the Trivy database is pulled from (OCI layer, schema version 2) |
| `cache.dir` | path string | `{cache_dir}` | Restart | Cache directory (`--cache`, then `CACHE_DIR`, then this key) |
| `db.driver` | string or enum | `sqlite` | Restart | `sqlite` or `libsql`; empty keeps the SQLite default (this template specifies no other driver; a project that adds one defines its schema, dialect and pool rules in IDEA.md `## Business logic`, and MongoDB is never `db.driver`) |
| `db.url` | string or enum | `""` | Restart | Full connection URL; empty uses SQLite at `{db_dir}/server.db`; when set it wins over host, port, name, username and password; `${DATABASE_URL}` ties it to the environment |
| `db.token` | string or enum | `""` | Restart | libSQL auth token (secret, kept in `secrets.yml`; "Secrets File") |
With a remote database, the server always keeps a local SQLite mirror at
`{data_dir}/db/cache.db`; there is no enable or offline switch. The remote
remains authoritative while reachable. Reads check the mirror first, and
writes go to the remote before updating the mirror. If the remote becomes
unreachable, a previously synchronized mirror serves reads and journaled
writes. Those writes replay in order when the remote returns; conflicting
remote rows win and are recorded without secret values. Writes return `503`
with `Retry-After: 5` during full reconciliation. The mirror directory has
mode `0700` and its file has mode `0600`; mirrored application secrets use the
configured `security.encryption_key`. A server with no previously synchronized
mirror stays in maintenance until the remote is available.
| `db.pool.max_open` | integer | `25` | Restart | Max open connections |
| `db.pool.max_idle` | integer | `5` | Restart | Max idle connections |
| `db.pool.max_lifetime` | size string | `5m` | Restart | Max connection lifetime |
| `db.pool.max_idle_time` | size string | `1m` | Restart | Max idle time before close |
| `db.cache.type` | string or enum | `memory` | Live | `memory`, `valkey`, `redis` or `none`; cluster and mixed mode need `valkey` or `redis` |
| `db.cache.url` | string or enum | `""` | Live | Full connection string; when set it wins over the separate fields |
| `db.cache.host` | string or enum | `localhost` | Live | Cache server host |
| `db.cache.port` | integer | `6379` | Live | Cache server port |
| `db.cache.user` | string or enum | `""` | Live | Cache ACL user |
| `db.cache.password` | string or enum | `""` | Live | Cache password (secret) |
| `db.cache.db` | integer | `0` | Live | Numbered database on the cache server |
| `db.cache.tls.mode` | string or enum | `""` | Live | `off`, `require`, `verify-ca` or `verify-full` |
| `db.cache.tls.ca` | string or enum | `""` | Live | CA file to trust for the cache server |
| `db.cache.tls.cert` | string or enum | `""` | Live | Client certificate file for the cache |
| `db.cache.tls.key` | string or enum | `""` | Live | Key file of that client certificate |
| `db.cache.pool_size` | integer | `10` | Live | Most connections to the cache server |
| `db.cache.timeout` | duration string | `5s` | Live | A cache operation is given up after this long |
| `db.cache.key_prefix` | string or enum | `"{project_name}:"` | Live | Text put before every key, so applications can share one cache server |
| `logging.dir` | path string | `{log_dir}` | Restart | Log directory (`--log`, then `LOG_DIR`, then this key) |
| `logging.level` | string or enum | `""` | Live | `debug`, `info`, `warn` or `error`; empty follows `server.mode`; debug output needs the debug flag or mode |
| `logging.rotate` | string or enum | `weekly,50MB` | Live | Rotation rule for live logs: `never`, `daily`, `weekly`, `monthly`, `yearly`, a size, or a time and size joined by a comma |
| `logging.retention` | string or enum | `0` | Live | Rotated files kept: a bare number is a count; a value with a unit is kept by age; `forever` never deletes |
| `logging.compress` | boolean | `true` | Live | Gzip rotated files; live files are never compressed |
| `logging.access_log.file` | string or enum | `access.log` | Live | Access log file name or path; a relative value is inside `logging.dir` |
| `logging.access_log.format` | string or enum | `apache` | Live | `apache` (Combined), `apache_common`, `nginx`, `json` or `custom` |
| `logging.access_log.pattern` | string or enum | `""` | Live | Line pattern used for `custom`; empty falls back to `apache` with one warning |
| `logging.access_log.rotate` | string or enum | `monthly` | Live | Rotation rule of the access log only |
| `logging.server_log.file` | string or enum | `server.log` | Live | Server log file name or path |
| `logging.error_log.file` | string or enum | `error.log` | Live | Error log file name or path |
| `logging.debug_log.file` | string or enum | `debug.log` | Live | Debug log file name or path; written only in debug mode |
| `logging.security_log.file` | string or enum | `security.log` | Live | Security log file name or path |
| `logging.security_log.format` | string or enum | `fail2ban` | Live | `fail2ban`, `syslog`, `cef`, `json` or `text`; generated Fail2ban rules need `fail2ban` |
| `logging.audit_log.file` | string or enum | `audit.log` | Restart | Audit log file name inside `logging.dir`: 1–64 characters of `[A-Za-z0-9._-]`, not ending in `.anchor` and not the name of another log |
| `logging.audit_log.format` | string or enum | `ocsf` | Live | `ocsf` (OCSF events, one JSON object per line) or `cef` (for older tools) |
| `logging.audit_log.rotate` | string or enum | `daily` | Live | Rotation rule of the audit log only |
| `logging.audit_log.retention` | string or enum | `0` | Live | As `logging.retention`, for rotated audit files; a compliance limit sets a minimum age |
| `logging.audit_log.group` | string or enum | `""` | Restart | System installs: existing OS group that may read the audit log |
| `logging.audit_log.include_user_agent` | boolean | `true` | Live | Record the client's user agent with each audit entry that comes from a request |
| `logging.syslog.address` | string or enum | `""` | Live | Syslog server `host`, `host:port` (`[::1]:514`) or absolute Unix socket path; setting it turns syslog on |
| `logging.syslog.transport` | string or enum | `udp` | Live | `udp`, `tcp` or `tls`; a missing port takes UDP and TCP 514, TLS 6514 |
| `logging.syslog.facility` | string or enum | `user` | Live | Syslog facility |
| `logging.syslog.debug` | boolean | `false` | Live | Also send debug lines to syslog, only while debug mode produces them |
| `logging.syslog.tls.verify` | boolean | `true` | Live | Check the syslog server certificate |
| `logging.syslog.tls.ca` | string or enum | `""` | Live | CA file to trust for the syslog server |
| `logging.syslog.tls.cert` | string or enum | `""` | Live | Client certificate file for syslog |
| `logging.syslog.tls.key` | string or enum | `""` | Live | Key file of that certificate |
| `terminal.color` | string or enum | `auto` | Live | Color of the server's console output: `auto`, or a truthy or falsey value; a non-empty `NO_COLOR` wins |
| `terminal.emoji` | string or enum | `unset` | Live | Emoji in console output; unset is automatic; a non-empty `NO_COLOR` wins |
| `metric.loki.url` | string or enum | `""` | Live | Full Loki push URL, which MUST end in `/loki/api/v1/push` ("Loki sink"); empty = no Loki forwarding |
| `metric.loki.push_token` | string or enum | `""` | Live | Bearer token sent to Loki on every push (secret, set by the operator, never generated) |
| `metric.loki.status_token` | string or enum | `""` | Live | Token that protects `/server/metrics/loki` (secret, generated into `secrets.yml` when unset) |
| `metric.loki.debug` | boolean | `false` | Live | true also forwards the debug stream to this sink only |
| `metric.loki.tenant` | string or enum | `""` | Live | Loki tenant ID (`X-Scope-OrgID`) |
| `metric.loki.user` | string or enum | `""` | Live | secret for Basic authentication |
| `metric.loki.password` | string or enum | `""` | Live | secret for Basic authentication |
| `metric.loki.environment` | string or enum | `""` | Live | Value of the `environment` label |
| `metric.enabled` | boolean | `true` | Live | Serve the metrics endpoint |
| `metric.root_alias` | boolean | `true` | Live | Also serve metrics at the root path |
| `metric.allow_unauthenticated` | boolean | `false` | Live | Skip metrics token checks, for firewalled internal networks only |
| `metric.prometheus.token` | string or enum | `""` | Live | Per-service bearer tokens - generated into secrets.yml when unset |
| `metric.grafana.token` | string or enum | `""` | Live | Bearer token for Grafana scrapes (secret) |
| `metric.include_system` | boolean | `true` | Live | Include system metrics (CPU, memory, disk) |
| `metric.include_runtime` | boolean | `true` | Live | Include runtime metrics |

Use the canonical singular `metric.*` keys. Configure credentials directly in
`secrets.yml`; startup does not translate old key names or move existing
values between files.
| `ssl.enabled` | boolean | `false` | Restart | Serve HTTPS directly (false: plain HTTP behind a reverse proxy) |
| `ssl.letsencrypt.enabled` | boolean | `false` | Live | Obtain and renew app-managed certificates from Let's Encrypt |
| `ssl.cert` | path string | `""` | Restart | Manual certificate path (PEM, full chain; user managed, no auto-renewal); when set and loadable the pair is used INSTEAD of auto-detection |
| `ssl.key` | path string | `""` | Restart | Manual private-key path (PEM); empty means the key is in the `ssl.cert` file; a key without `ssl.cert` is ignored with ONE warning; a pair that cannot be loaded is ONE warning and auto-detection applies ("Startup Never Fails") |
| `ssl.min_version` | string or enum | `"TLS1.2"` | Restart | TLS1.2, TLS1.3 |
| `ssl.letsencrypt.email` | string or enum | `""` | Live | ACME account e-mail; empty uses `contact.admin.email` |
| `ssl.letsencrypt.challenge` | string or enum | `http-01` | Live | http-01, tls-alpn-01, dns-01 |
| `ssl.letsencrypt.staging` | boolean | `false` | Live | Use staging server for testing |
| `ssl.letsencrypt.domains` | list | `[]` | Live | Certificate domains |
| `ssl.letsencrypt.dns.provider` | string or enum | `""` | Live | DNS provider ID; used by the `dns-01` challenge only |
| `ssl.letsencrypt.dns.credentials` | map | `{}` | Live | ONE flat map of the provider's lego environment variable names to string values (secrets, kept in `secrets.yml`; the one exception is the key file path `DNSUPDATE_TSIG_FILE`, which stays in `server.yml` or a drop-in), for example `DNSUPDATE_TSIG_KEY: "acme"` |

Let's Encrypt settings reload as one validated snapshot. Invalid challenge,
domain, provider, or encrypted credential values leave the current snapshot and
manager active. Updating app-managed certificate domains keeps the current
certificate in service and forces the next scheduled renewal; successful
renewal replaces it. The manager remains available but dormant when an
app-managed certificate is served with Let's Encrypt disabled, so enabling it
can take effect live. System-managed and user-managed certificates remain
outside app renewal ownership.
| `limit.rate.read.requests` | integer | `120` | Live | Per minute per IP (per token when authenticated) |
| `limit.rate.write.requests` | integer | `10` | Live | Per minute per IP (per token when authenticated) |
| `limit.rate.health.requests` | integer | `120` | Live | Per minute per IP (per token when authenticated) for health/status endpoints |
| `limit.rate.token_ops.requests` | integer | `10` | Live | Token issue, reveal, rotate, primary revoke, and restore attempts per 15 minutes |
| `limit.rate.auth_failures.per_ip` | integer | `5` | Live | Failed authentications per IP before lockout for 15 minutes; success does not reset the sliding window. Fixed companion budgets are 20 failures per existing token prefix and 1,000 failures server-wide per 15 minutes; a valid credential is not blocked by those two budgets. |
| `limit.rate.upload.requests` | integer | `10` | Live | Per hour per IP (per authenticated principal and client IP) |
| `limit.rate.per_client_max` | integer | `240` | Live | Per minute per IP (per token when authenticated), across endpoint classes |
| `limit.max_body_size` | size string | `10MB` | Live | Largest accepted request body |
| `limit.max_active_requests` | integer or CPU-scaled | `CPU-scaled` | Live | Optional override; omitted, it is `max(32, min(4096, logical CPUs × 64))` |
| `limit.timeout.read` | duration string | `30s` | Live | Longest time to receive an ordinary request |
| `limit.timeout.write` | duration string | `30s` | Live | Longest time to send an ordinary response |
| `compression.level` | integer | `5` | Live | Compression level 1-9 |
| `web.cors` | string or enum | `"*"` | Live | `*` (default: every origin allowed, credentials not allowed, no allow-list is built), `fqdn`, `remote`, an origin list or a mix; empty = no CORS |
| `web.hsts.max_age` | duration string | `2y` | Live | HSTS lifetime; `0` disables the header and values under one year cannot be preloaded |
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
| `web.headers.honor_gpc` | boolean | `true` | Live | Treat a `Sec-GPC: 1` request as an opt-out of sale and sharing |
| `web.headers.honor_dnt` | boolean | `false` | Live | DNT is dead in modern browsers — off by default |
| `web.headers.clear_site_data_on_consent_withdrawal` | boolean | `true` | Live | Send `Clear-Site-Data` when consent is withdrawn |
| `web.headers.clear_site_data_execution_contexts` | boolean | `false` | Live | `true`: token-revocation responses also send `executionContexts`, which reloads open SPA tabs (Forget, which revokes nothing, never does) |
| `web.headers.nel_enabled` | boolean | `true` | Live | Send Network Error Logging headers |
| `web.headers.nel_max_age_seconds` | integer | `2592000` | Live | NEL `max_age` in seconds (30 days) |
| `web.headers.nel_include_subdomains` | boolean | `true` | Live | NEL covers subdomains |
| `web.headers.nel_sample_rate` | number | `1.0` | Live | 0.0..1.0 — sample failures to control volume |
| `web.csp.mode` | string or enum | `enforce` | Live | `enforce`, `report-only` or `off` |
| `web.csp.reports_enabled` | boolean | `true` | Live | Accept and store CSP violation reports |
| `web.csp.reports_sample_rate` | number | `1.0` | Live | Share of CSP violation reports that are stored, `0.0` to `1.0` |
| `web.robots.allow` | string or enum | `- / - /api` | Live | `robots.txt` Allow lines |
| `web.robots.deny` | list | `[]` | Live | `robots.txt` Disallow lines |
| `web.security_txt.report_url` | string or enum | `"https://github.com/{project_org}/{project_name}/security/advisories/new"` | Live | Primary contact — GitHub private vulnerability reporting |
| `web.security_txt.keyservers` | string or enum | `- keys.openpgp.org` | Live | PGP keyservers the security key is published to |
| `domains.enabled` | boolean | `true` | Live | Accept any name whose DNS points at the server (PART 8 "Custom Domains (DNS Only)") |
| `domains.max` | integer | `50` | Live | Most accepted names at once; `0` is unlimited |
| `branding.theme` | string or enum | `dark` | Live | Default theme for visitors without a theme cookie |
| `branding.accent` | string | `""` | Live | Brand color `#RRGGBB`; empty = built-in |
| `announcements.messages` | list | `[]` | Live | Ordered messages with `id` (unique 1–64 lowercase letters, digits, or hyphens), `type` (`info`, `warning`, `error`, or `success`), `title`, `message`, optional RFC 3339 `start` and `end`, and `dismissible`; invalid IDs, types, or time windows are skipped with a position-only warning |
| `web.csrf.secure` | string or enum | `auto` | Live | `Secure` flag of the CSRF cookie: `auto` follows the scheme |
| `web.headers.clear_site_data_on_token_revocation` | boolean | `true` | Live | Send `Clear-Site-Data` when a token is revoked |
| `web.security_txt.policy` | string or enum | `""` | Live | Disclosure policy page body (Markdown); empty uses the built-in safe-harbor text |
| `security.encryption_key` | string or enum | `""` | Live | Base64 key (32 bytes) for data at rest; empty = generated at first run (secret) |
| `security.encryption_key_version` | integer | `1` | Live | Version of the at-rest key, raised by each rotation; kept in `secrets.yml` next to the key (not a secret itself) |
| `security.blocklists.enabled` | boolean | `true` | Live | Master enable/disable for all blocklist enforcement |
| `security.blocklists.sources` | list | `[]` | Live | Blocklist sources the operator adds (the built-in firehol_level1 is always on) |
| `security.allowlist` | list | `[]` | Live | A YAML list of IPs and CIDR ranges that bypass blocklists and country blocking. Each entry is an object with a required `cidr` (an IP or a CIDR) and an optional `description`, as in "Allowlist" of PART 12; a bare string entry is accepted as the `cidr` of an entry with no description. An entry whose `cidr` does not parse is invalid and skipped with one warning. The entries of the configuration example are illustrative, never defaults |
| `security.blocklists.auto_update` | boolean | `true` | Live | Auto-update all enabled blocklists on schedule |
| `security.blocklists.action` | string or enum | `reject` | Live | Action when a blocked IP connects reject = return 403 Forbidden drop = close connection silently (no response) |
| `security.blocklists.log_blocked` | boolean | `true` | Live | Log blocked requests |
| `security.blocklists.message` | string | `""` | Live | Custom 403 text; empty uses the translated `errors.forbidden` |
| `security.ip_block.enabled` | boolean | `true` | Live | Block abusive IPs |
| `security.ip_block.escalation` | boolean | `true` | Live | Lengthen the block of a repeat offender |
| `security.ip_block.first_duration` | duration string | `1h` | Live | First block length |
| `security.ip_block.max_duration` | duration string | `7d` | Live | Longest block |
| `security.reports.retention` | duration string | `365d` | Live | How long closed security reports are kept; open reports are never purged |
| `security.ip_block.addresses` | list | `[]` | Live | IP and CIDR ranges that are always blocked |
| `restore.max_archive_size` | size string | `20GB` | Live | Largest disaster-recovery archive file |
| `restore.max_expanded_size` | size string | `50GB` | Live | Largest total size of the expanded base plus incremental |
| `proxy.trusted` | list | `[]` | Live | Additional IPs/CIDRs to trust (the always-trusted ranges are never listed here) |
| `proxy.ip_header` | string or enum | `auto` | Live | Header that carries the client IP |
| `url_detection.learning` | boolean | `true` | Live | Enable smart domain learning |
| `url_detection.min_samples` | integer | `3` | Live | Trusted-proxy requests before a learned host counts (an integer from 1 to 1000; anything else is rejected with `422`) |
| `url_detection.sample_window` | size string | `5m` | Live | Time window for pattern analysis (a duration from `1m` to `24h`; anything else is rejected with `422`) |

Restore size limits accept `B`, `KB`/`K`, `MB`/`M`, `GB`/`G`, and
`TB`/`T` suffixes, case-insensitively. A bare number means bytes for the
restore keys. Zero, negative, fractional, and overflowing values are ignored
with a warning and use the built-in default; restore applies the resolved
limits before extracting a full or incremental archive.
| `url_detection.log_changes` | boolean | `true` | Live | Log domain changes to application log |
| `url_detection.live_reload` | boolean | `true` | Live | Allow live reload without restart |
| `notify.email.smtp.host` | string or enum | `""` | Live | SMTP host; empty autodetects a local server |
| `notify.email.smtp.port` | integer | `587` | Live | SMTP port |
| `notify.email.smtp.user` | string or enum | `""` | Live | SMTP user |
| `notify.email.smtp.password` | string or enum | `""` | Live | SMTP password (secret) |
| `notify.email.smtp.tls.mode` | string or enum | `auto` | Live | `auto`, `starttls`, `tls` or `none` |
| `notify.email.from.name` | string or enum | `""` | Live | Sender name; empty = the application title |
| `notify.email.from.address` | string or enum | `""` | Live | Sender address; empty = `no-reply@{fqdn}` |
| `notify.email.reply_to` | string or enum | `""` | Live | Reply-To address of outgoing e-mail; empty = none |
| `notify.email.events` | list | `[backup_failed, ssl_expiring, ssl_renewal_failed, security_alert, scheduler_error, update_installed, update_failed, update_staged, maintenance_entered, maintenance_recovered]` | Live | E-mail selected operator events; listable events also include `startup`, `shutdown`, `backup_complete`, `ssl_renewed`, `update_available`, and `ip_blocked`; required security alerts are always sent |
| `notify.disk_low.threshold` | integer | `85` | Live | Used-space percent that triggers it; `0` disables the warning |

Maintenance messages use the server's default language. Recovery messages use
the durable episode cause (`self_healing` or `operator_restart`) and localized
health status labels; the recovery event is audited even when its e-mail is
disabled or unavailable.

Scheduled task failure mail allows one send attempt per task name per 24 hours.
The window starts when SMTP is available and an attempt begins, even if the
delivery fails. A successful task run resets its limit. This state is held in
memory, so a server restart can permit one additional attempt. Scheduled
backup failure notices use the same limit; manual backup notices are not
throttled by the scheduled-task limit.

| `contact.admin.email` | string or enum | `"webmaster@{fqdn}"` | Live | Server-internal recipient (RFC 2142 role mailbox, never public); empty is the same as unset. |
| `contact.admin.webhooks.telegram` | string or enum | `""` | Live | Telegram webhook URL for admin contact messages |
| `contact.admin.webhooks.discord` | string or enum | `""` | Live | Discord webhook URL for admin contact messages |
| `contact.admin.webhooks.slack` | string or enum | `""` | Live | Slack webhook URL for admin contact messages |
| `contact.admin.webhooks.generic` | string or enum | `""` | Live | Generic webhook URL for admin contact messages |
| `contact.security.email` | string or enum | `"security@{fqdn}"` | Live | RFC 2142 standard role mailbox |
| `contact.security.webhooks.telegram` | string or enum | `""` | Live | Telegram webhook URL for security contact messages |
| `contact.security.webhooks.discord` | string or enum | `""` | Live | Discord webhook URL for security contact messages |
| `contact.security.webhooks.slack` | string or enum | `""` | Live | Slack webhook URL for security contact messages |
| `contact.security.webhooks.generic` | string or enum | `""` | Live | Generic webhook URL for security contact messages |
| `contact.abuse.email` | string or enum | `""` | Live | RFC 2142 standard role mailbox is abuse@{fqdn} — opt in explicitly |
| `contact.abuse.webhooks.telegram` | string or enum | `""` | Live | Telegram webhook URL for abuse contact messages |
| `contact.abuse.webhooks.discord` | string or enum | `""` | Live | Discord webhook URL for abuse contact messages |
| `contact.abuse.webhooks.slack` | string or enum | `""` | Live | Slack webhook URL for abuse contact messages |
| `contact.abuse.webhooks.generic` | string or enum | `""` | Live | Generic webhook URL for abuse contact messages |
| `contact.dpo.name` | string or enum | `""` | Live | Data protection officer name |
| `contact.dpo.email` | string or enum | `""` | Live | Data protection officer e-mail |
| `contact.general.email` | string or enum | `""` | Live | General contact e-mail; empty means there is no PUBLIC general address (`{api_contact}` is omitted and the privacy page's DPO fallback shows no address) while delivery to the `general` recipient still goes to `contact.admin.email` ("Resolution Order Per Role") |
| `contact.general.webhooks.telegram` | string or enum | `""` | Live | Telegram webhook URL for general contact messages |
| `contact.general.webhooks.discord` | string or enum | `""` | Live | Discord webhook URL for general contact messages |
| `contact.general.webhooks.slack` | string or enum | `""` | Live | Slack webhook URL for general contact messages |
| `contact.general.webhooks.generic` | string or enum | `""` | Live | Generic webhook URL for general contact messages |

Each configured transport gets a generated 32-byte signing secret in
`secrets.yml` at `contact.{role}.webhooks.{transport}_secret`. The value is
private, never returned by an API or printed in logs, and can be replaced by
the operator before first startup.

Webhook URLs must use HTTPS. Telegram URLs include a `chat_id` query
parameter; casai removes the query from the request URL and sends `chat_id` and
the message in a JSON body. Discord receives `content` and the configured app
name as `username`; Slack receives `text`; generic endpoints receive the
structured event payload. Every adapter signs the exact request body with
HMAC-SHA-256 and sends `X-Webhook-Signature`, `X-Webhook-Timestamp`,
`X-Webhook-ID`, `X-Webhook-Event`, and the casai `User-Agent`. Retries keep the
event ID and delivery ID while refreshing the delivery timestamp and signature.

| `scheduler.geoip_update.enabled` | boolean | `true` | Live | Run the geoip update task |
| `scheduler.geoip_update.schedule` | schedule string | `random minute on Sunday from 03:00 to 05:59, saved at first run ("Randomized start time")` | Live | Cron expression or `@every {duration}` |
| `scheduler.blocklist_update.enabled` | boolean | `true` | Live | Run the blocklist update task |
| `scheduler.blocklist_update.schedule` | schedule string | `random minute from 03:00 to 05:59, saved at first run ("Randomized start time")` | Live | Cron expression or `@every {duration}` |
| `scheduler.cve_update.enabled` | boolean | `true` | Live | Run the cve update task |
| `scheduler.cve_update.schedule` | schedule string | `random minute from 03:00 to 05:59, saved at first run ("Randomized start time")` | Live | Cron expression or `@every {duration}` |
| `scheduler.backup_daily.enabled` | boolean | `true` | Live | Run the backup daily task |
| `scheduler.backup_daily.schedule` | schedule string | `"0 2 * * *"` | Live | Cron expression or `@every {duration}` |
| `scheduler.timezone` | string or enum | `America/New_York` | Live | Timezone of scheduled tasks |
| `scheduler.update_check.schedule` | schedule string | `random minute from 03:00 to 05:59, saved at first run ("Randomized start time")` | Live | Cron expression or `@every {duration}` |
| `scheduler.update_check.enabled` | boolean | `true` | Live | Run the update check task |
| `scheduler.public_ip_refresh.enabled` | boolean | `true` | Live | Run the public ip refresh task |
| `scheduler.backup_hourly.schedule` | schedule string | `"@hourly"` | Live | Cron expression or `@every {duration}` |
| `scheduler.backup_hourly.enabled` | boolean | `false` | Live | Run the backup hourly task |

Each task deadline is fixed by the scheduler: the smaller of one hour and half the gap between occurrences, with a ten-second minimum. The run context is cancelled at the deadline. Every call also keeps that context and has a shorter operation timeout: health probes cap each check at 2 seconds, `database_check` at 10 seconds, the self-health request at 10 seconds, public-address requests at 3 seconds each, GeoIP requests at 30 seconds, blocklist/CVE data requests at 5 minutes, ACME renewal at 60 seconds, PGP keyserver requests at 30 seconds, and release metadata/download requests at 15 seconds/5 minutes. Those limits do not extend the task deadline.

Retries are fixed per task and are not configuration keys: GeoIP and blocklist updates retry transient failures three times at one-hour intervals; CVE updates retry at 5, 10, and 20 minutes. Cancellation and permanent HTTP errors are not retried.

Each NVD and Trivy HTTP `GET` also makes at most three in-call retries for network errors and HTTP 408, 429, 502, 503, or 504. Exponential waits include jitter and honor a valid `Retry-After` value; a wait beyond the request deadline ends the call. Cancellation, local request errors, and other HTTP statuses are final.

Remote Loki log delivery retries only connection-establishment failures, because its `POST` has no receiver-supported idempotency key. HTTP responses and failures after sending the request are not retried; the retry waits share the one-second exponential schedule and stay within a 10-second call deadline.

| `maintenance.self_healing.retry_interval` | duration string | `30s` | Live | Time between recovery attempts |
| `maintenance.self_healing.max_attempts` | integer | `0` | Live | Attempts before giving up; 0 = unlimited |
| `maintenance.cleanup.disk_threshold` | integer | `90` | Live | Start cleanup above this used-disk percent |
| `maintenance.cleanup.log_retention_days` | integer | `7` | Live | Days of logs kept by cleanup |
| `backup.dir` | path string | `{backup_dir}` | Restart | Backup directory (`--backup`, then `BACKUP_DIR`, then this key) |
| `backup.retention.daily` | integer | `1` | Live | Most backups kept (1-365) |
| `backup.retention.weekly` | integer | `0` | Live | Weekly backups kept (0-52) |
| `backup.retention.monthly` | integer | `0` | Live | Monthly backups kept (0-12) |
| `backup.retention.yearly` | integer | `0` | Live | Yearly backups kept (0-10) |
| `backup.retention.max_size` | string or enum | `"10%"` | Live | Hard cap on the total size of all backups |
| `backup.encryption.password` | string or enum | `""` | Live | Backup encryption password (secret); setting it turns encryption on |

Retention classifies each full archive into one enabled yearly, monthly,
weekly, or daily slot. Daily and hourly incrementals each keep one rolling
file, and neither incremental nor either referenced full base is pruned while
that restore pair exists. Manual deletion of a referenced base fails with
`BACKUP_BASE_IN_USE`. Backup failures are audited before the operator email is
sent; if the audit append fails, the email is suppressed. Restore verifies and
expands the archive under cache staging before touching live files. A serving
restore enters maintenance, stops writers, applies the staged restore, records
`backup.restored`, and restarts the service. Service discovery/status and stop
operations have 30-second limits; restart has a 90-second limit. A synced
rollback journal is written before live targets change. Startup restores the saved targets if a
process exits before the journal's commit marker; committed restores survive
startup cleanup.

With a remote database, restore leaves existing application rows untouched and
seeds an empty remote from a SQLite archive only when it has no application
data. Archived `app_secrets` seed independently and only when the remote
`app_secrets` table is empty; existing remote secrets remain authoritative.
Each remote seed is committed in its own database transaction. If the remote
seed succeeds but a later restore step or the final restore audit fails, the
remote rows remain committed while local files roll back from the restore
journal; inspect remote state before retrying that restore.

| `cli.binary_download.require_auth` | boolean | `false` | Live | `true`: the CLI binary download needs an `Authorization: Bearer` token; `false`: it is public |
| `update.branch` | string or enum | `stable` | Live | Release channel |
| `update.auto_install` | boolean | `false` | Live | Install updates the update check finds (false: notify only) |
| `update.defer` | duration | `0` | Live | Scheduled update checks consider stable and beta releases only after this much time (up to 365 days; a bare number is days); manual checks ignore it |

An update is not announced as installed before the readiness marker. Rollback
audit records are synced before a failure notice is published. The notice is
consumed after one email attempt, even when delivery fails; a failed rollback
keeps the pending record and previous binary and fails startup closed. A
missing, foreign-owned, or hash-mismatched previous binary records
`update.rollback_failed`, keeps available recovery inputs, and alerts the
operator for manual recovery. A malformed pending journal uses the running
version, `previous_version=unknown`, and the `pending_record` failure stage in
its rollback audit and failure notice; a failed restore keeps a durable
rollback record for manual recovery. A pending record that fails ownership,
permission, or size checks is preserved byte-for-byte and fails closed; the
failure audit and notice use a sanitized `pending_record_untrusted` reason.
The candidate handoff marker is a private, version-matched one-shot file. Its
contents and owner are checked before an atomic rename to `.attempt.consumed`;
the candidate version and binary hash must also match the pending journal.
An active systemd user unit or macOS LaunchAgent is restarted by the updater,
which waits up to 90 seconds for readiness and then finalizes or rolls back.
Without an active user service, the marker and pending record remain for the
next server start. Windows writes and syncs the marker before the Service
Control Manager starts the candidate. On rollback, the durable failure notice
is written before the service is restarted so the restarted service can
consume it.

| `geoip.deny_countries` | list | `[]` | Live | Block these ISO country codes |
| `geoip.allow_countries` | list | `[]` | Live | Allow only these ISO country codes (wins over deny) |
| `geoip.unknown` | string or enum | `allow` | Live | `allow` or `block` for a request whose successful lookup finds no country (`UNKNOWN`); independent of the country allowlist, so `allow` keeps those requests unrestricted even when an allowlist is set |
| `geoip.content_restrictions` | map | `{}` | Live | Map of ISO country code to restricted content IDs |
| `geoip.presets` | map | `{}` | Live | Named country lists reused in allow and deny |
| `privacy.data.sold` | boolean | `false` | Live | Declare that user data is sold (true selects the sale notice) |
| `privacy.data.stored_on_server` | boolean | `true` | Live | Where is user data stored? All data on this server (not third-party cloud) |
| `privacy.data.sharing` | list | `[{condition: analytics, when: "Tracking configured (analytics.provider set) AND user consents", data: "Page views, browser type, country; the provider also receives the visitor's IP address, because the visitor's browser contacts it"}, {condition: email, when: "SMTP configured for sending emails", data: "Email address, message content"}, {condition: user_initiated, when: "User explicitly shares content (social buttons, exports)", data: "Whatever user chooses to share"}]` | Live | When data MAY be shared with third parties |
| `privacy.retention.period` | string or enum | `"Account data is retained while your account is active. Upon account deletion, all personal data is permanently deleted within 30 days. Anonymized analytics data may be retained for up to 12 months."` | Live | How long user data is kept (shown on privacy page) |
| `privacy.retention.export_available` | boolean | `true` | Live | Can users export their data? |
| `privacy.retention.deletion_available` | boolean | `true` | Live | Can users delete their account? |
| `privacy.consent.show_until_acknowledged` | boolean | `true` | Live | Show the banner until the visitor acts |
| `privacy.consent.message` | string or enum | `"In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data is stored on our servers and is never sold."` | Live | Non-essential cookies and tracking are OPT-IN |
| `privacy.consent.message_sold` | string or enum | `"In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data may be shared with or sold to third parties as described in our Privacy Policy."` | Live | Banner message when `privacy.data.sold` is `true` (dynamic) |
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
| `compliance.standards` | list | `[]` | Live | Standards to enforce: `gdpr`, `ccpa`, `hipaa`, `soc2`, `pci_dss`, `iso27001`, `fedramp`, `lgpd`, `pipeda`, `appi`, `pdpa_th`, `pdpa_sg` |
| `analytics.provider` | string or enum | `""` | Live | `google`, `matomo`, `piwik`, `owa`, `fathom`, `plausible`, `umami`, `simple`, `cloudflare` or `none` |
| `analytics.id` | string or enum | `""` | Live | Tracking/Site ID (format depends on type) |
| `analytics.url` | string or enum | `""` | Live | Self-hosted analytics URL (required for matomo, piwik, owa, umami) |
| `branding.title` | string or enum | `{app_name}` | Live | The application name shown everywhere (brand, page titles, About, email `{app_name}`): the IDEA.md project variable `app_name` (the display name, for example `Jokes API`; `project_name` when `app_name` is absent), never the lowercase slug unless that is the display name; setting the key overrides it |
| `branding.tagline` | string or enum | `""` | Live | Short slogan: one string, or a map of language tag to string |
| `branding.description` | string or enum | `""` | Live | Longer description for page metadata (meta and OpenGraph description, manifest, `llms.txt`, health); it never replaces the visible About content, which comes from IDEA.md |
| `branding.favicon` | string or enum | `""` | Live | https URL, data |
| `branding.logo` | string or enum | `""` | Live | https URL, data |
| `branding.content.{name}.format` | string or enum | `md` | Live | `md` (default), `html` or `txt`; `header` and `footer` are `html` only. `{name}` is `header`, `about`, `privacy`, `terms` or `footer` ("Page Content") |
| `branding.content.{name}.body` | string or enum | `(empty)` | Live | One string for every language, or a map from language code to string with an optional `default` key (`{ default: ..., fr: ... }`); empty or absent means no entry: the built-in content alone |
| `seo.keywords` | list | `[]` | Live | Meta keywords (list) |
| `seo.author` | string or enum | `""` | Live | Author/organization name |
| `seo.opengraph.image` | string or enum | `""` | Live | OpenGraph image URL for social sharing |
| `seo.twitter.site` | string or enum | `""` | Live | Twitter @handle for cards |
| `seo.title_separator` | string or enum | `" - "` | Live | Separator between the title and the tagline in the `<title>` element |
| `seo.meta_tags` | map | `{}` | Live | Extra `<meta name="..." content="...">` tags |
| `seo.canonical_url` | string or enum | `""` | Live | Absolute https URL that replaces the request origin in canonical and og:url links |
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
| `page.contact.captcha.provider` | string or enum | `simple` | Live | Captcha type: `simple`, `recaptcha` or `hcaptcha` |
| `page.contact.captcha.site_key` | string or enum | `""` | Live | Provider keys, required only for recaptcha and hcaptcha (ignored for simple) |
| `page.contact.captcha.secret_key` | string or enum | `""` | Live | Captcha secret (secret) |
| `page.contact.success_message` | string or enum | `"Thank you for your message. We'll respond soon."` | Live | Success message after form submission |
| `page.help.content` | string or enum | `""` | Live | Help page content (markdown supported) Project-specific - must be defined per application |
| `i18n.default_language` | string or enum | `en` | Live | Language used when the visitor has no preference |
| `i18n.available_languages` | list | `[en, es, fr, ar, de, it]` | Live | Languages offered in the language picker (enabled languages); the default comes from the shared locale registry, and operators may narrow it without removing a required minimum language |
| `debug.log_bodies` | boolean | `false` | Live | Log eligible non-provider request and response bodies in debug mode; configured AI provider payloads are never logged |
| `debug.max_body_log_size` | size string | `10KB` | Live | Largest body logged |
| `healthz.root_alias` | boolean | `false` | Live | Also mount `/healthz` on the same handler as `/server/healthz` |

## Public discovery files

`/robots.txt`, `/sitemap.xml`, `/feed.xml`, `/rss.xml`, `/favicon.ico`,
`/llms.txt`, and `/.well-known/llms.txt` are always served. Sitemap inclusion
follows `web.robots.allow` and `web.robots.deny`. Sitemap and feed limits,
feed title, and optional image entries use the `seo.sitemap.*` and
`seo.feed.*` settings above. This project has no per-item public resource, so
the Atom and RSS feeds are valid and empty. Generated absolute URLs use the
trusted request-origin resolution rules.

### TLS certificate ownership and renewal

The server checks certificates in this order: `/etc/letsencrypt/live/domain/`,
`/etc/letsencrypt/live/{fqdn}/`, `{config_dir}/ssl/letsencrypt/{fqdn}/`, then
`{config_dir}/ssl/local/{fqdn}/`. System-managed certificates and local
user-managed certificates are not renewed by casai. The automatically
selected certificate under `{config_dir}/ssl/letsencrypt/{fqdn}/` is renewed
by the scheduled `ssl_renewal` task when 30 days or fewer remain. A valid
explicit `ssl.cert` override is user-managed and is not auto-renewed.

HTTP-01 uses the server's HTTP listener and requires the dual-port
`server.port` form; without an HTTP listener it falls back to TLS-ALPN-01 with
one warning. TLS-ALPN-01 uses the HTTPS listener. DNS-01 does not need an
inbound challenge listener and supports lego DNS providers through
`ssl.letsencrypt.dns.provider` and `ssl.letsencrypt.dns.credentials`. Invalid
development names, IP literals, and missing usable host configuration are not
sent to Let's Encrypt. Startup warns; if no other usable certificate was
selected, HTTPS remains unavailable. A valid explicit manual certificate is
still served and remains user managed.

### IDEA provider keys

These five server settings are specified in IDEA.md and are stored in `server.yml` except `provider.api_key`, which is secret data in `secrets.yml`. `CASAI_PROVIDER_API_KEY` is the every-start environment override.

| Key | Type | Default | Apply | Meaning |
| --- | --- | --- | --- | --- |
| `provider.type` | string or enum | `openai-compatible` | Live | Selects the OpenAI-compatible or Anthropic-compatible request protocol. |
| `provider.base_url` | URL string | `empty` | Live | Custom provider endpoint; empty selects the protocol public endpoint. |
| `provider.model` | string | `empty` | Live | Model identifier; a session requires a configured model. |
| `provider.timeout` | duration string | `2m` | Live | Request timeout; greater than zero and no more than 10m. |
| `provider.api_key` | secret string | `empty` | Live | Server credential from secrets.yml; CASAI_PROVIDER_API_KEY overrides it at every start. |

## Browser coding session

The authenticated `/server/agent` page uses the server's `provider.*` settings,
not the signed-in user's native `cli.yml`. The user selects one of their live
TUI instances and a workspace directory. The server keeps prompts and
conversation state in memory and sends submitted prompts plus requested
workspace context to the configured provider. File changes remain proposals
until the user approves them in the page; apply succeeds only if the file's
content still matches the version shown for review. Provider failures return a
generic page error and do not apply a proposal.

### Runtime log delivery

The server writes process records to `server.log` and HTTP request records to
the configured `logging.access_log.file` (default `access.log`). Access entries include
the request ID in every supported format. `apache`, `apache_common`, and
`nginx` use their documented line layouts; `json` writes one JSON object per
line; `custom` accepts the access placeholders listed in the key description.
Invalid custom layouts and unsafe file names fall back with a warning.

Remote delivery is disabled by default. When enabled, syslog and Loki each use
their own asynchronous bounded queue. Queue overflow drops the newest event,
increments `casai_remote_log_dropped_events_total{sink=...}`, and emits a
rate-limited local warning. The sinks forward access, server, error, audit, and
security streams by default. Debug forwarding requires the independent
`logging.syslog.debug` or `metric.loki.debug` switch and active debug
logging.

Syslog sends RFC 5424 records over UDP, octet-counted TCP, or TLS over TCP.
UDP and TCP default to port 514; TLS defaults to 6514. An absolute Unix socket
path is supported with UDP or TCP. TLS uses TLS 1.2 or newer and verifies the
server by default. Optional CA and mutual TLS files are resolved within
`{config_dir}/ssl/`; the client private key must have mode `0600`.

When `metric.loki.url` is set, configure a full push URL ending in
`/loki/api/v1/push`; an empty URL disables Loki forwarding. Bearer and Basic
credentials belong in `secrets.yml`, never in the URL. HTTPS is recommended;
HTTP is accepted only for loopback, private, or carrier-grade NAT addresses.
The status endpoint reports only local delivery state and never probes Loki.

## Complete environment variable classes

The following lists are closed for configuration overrides. Every-start values override files and are not written back. Directory variables locate files or directories on every startup. Init-only values seed configuration on the first run only. `${NAME}` references inside a saved string are separately resolved on every configuration load. `DISPLAY`, `WAYLAND_DISPLAY`, `container`, service-manager markers, remote-session markers, shell detection, platform base-directory variables, `LANG`, and `LC_ALL` are operational inputs and do not override configuration keys.

| Class | Variables | Behavior |
| --- | --- | --- |
| Every start | `NO_COLOR`, `TERM`, `DOMAIN`, `HOSTNAME`, `PORT`, `LISTEN`, `MODE`, `DEBUG`, `PID_FILE`, `TZ`, `CASAI_OUTPUT_COLOR`, `CASAI_OUTPUT_EMOJI`, `CASAI_PROVIDER_API_KEY` | CLI/runtime flags and deployment values. `DOMAIN` resolves the public hostname without a config key and appears as `environment.DOMAIN` in maintenance config output; entries are normalized and validated for the active mode. `NO_COLOR` disables color; `TERM=dumb` forces CLI behavior; `HOSTNAME` is the OS hostname fallback; `MODE` selects production/development/debug while `DEBUG` is an independent debug flag. `--pid` overrides `PID_FILE`; the PID path is operational and is not stored in config. |
| Directory, every start | `CONFIG_DIR`, `DATA_DIR`, `LOG_DIR`, `DATABASE_DIR`, `BACKUP_DIR`, `CACHE_DIR` | Flags win where available, then the environment variable, then the matching directory key and platform default. `CONFIG_DIR` and `DATABASE_DIR` have no config key; maintenance output lists their effective values in the `environment` group. |
| Command-scoped | `CASAI_BACKUP_PASSWORD`, `CASAI_BACKUP_PASSWORD_NEW`, `CASAI_UPDATE_ATTEMPT` | Read only by the named restore/backup-test command or the internally re-executed update candidate. They are never stored or logged. |
| Init-only: branding | `APPLICATION_NAME`, `APPLICATION_TAGLINE` | Seed `branding.title` and `branding.tagline` on first run. |
| Init-only: database | `DB_TYPE`, `DB_HOST`, `DB_TOKEN`, `DATABASE_URL` | Seed the connection on first run. `DATABASE_URL` wins over separate `DB_*` fields. Credentials are stored in secrets.yml. |
| Init-only: cache | `CACHE_URL`, `CACHE_TYPE`, `CACHE_HOST`, `CACHE_PORT`, `CACHE_DB`, `CACHE_USER`, `CACHE_PASSWORD` | Seed the cache connection on first run. `CACHE_URL` wins over separate values; a credential is stored in secrets.yml. |
| Init-only: SMTP | `SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_PASSWORD`, `SMTP_TLS`, `SMTP_FROM_NAME`, `SMTP_FROM_EMAIL` | Seed mail settings on first run. `SMTP_PASSWORD` is stored in secrets.yml. |

The aliases `{PROJECT_NAME}_OUTPUT_COLOR` and `{PROJECT_NAME}_OUTPUT_EMOJI` are concretely `CASAI_OUTPUT_COLOR` and `CASAI_OUTPUT_EMOJI`. The only undeclared environment lookup allowed for configuration is a name explicitly referenced by `${NAME}` or `${NAME:-default}` in a saved string; unset references without a default resolve to an empty string.

## Specification version and reset cutoff

The server records the title specification version (`202701010244`) in
`server.spec_version` in `server.yml` and the `spec_version` key in
the `server_state` table of `server.db`. This is recorded state, not an
operator setting.

This project enables the reset at cutoff `202701010229` in `SPEC.md`. When an
installation is older than the cutoff, the operator configures the current
settings again; old keys, paths, and schema layouts are not converted. Startup
preserves only saved `db.*` and `db.cache.*` connection settings in
`secrets.yml` and `server.yml`, including literal `${NAME}` references, then
drops the application's tables and wipes application-owned config, data,
database, cache, log, and backup directories. It keeps `server.yml`,
`secrets.yml`, config `ssl/`, config and data `tor/` and `i2p/`, and the audit
log, its `.anchor`, and the log `audit/` directory. External configured paths
are left untouched and named in one warning. The remote database itself and
unrelated tables stay. If a configured remote database cannot be inspected or
reset, local files remain untouched and startup enters maintenance mode. A
current installation is not reset. The reset does not create a backup to
restore afterward.
