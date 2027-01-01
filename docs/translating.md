# Translation guide

Locale catalogs are JSON files under `src/common/i18n/locales/`. English in
`en.json` is the source catalog. The current catalogs are Arabic, German,
English, Spanish, French, and Italian.

| Code | Language | Direction | Plural categories |
|---|---|---|---|
| `en` | English | `ltr` | `one`, `other` |
| `es` | Spanish | `ltr` | `one`, `other` |
| `fr` | French | `ltr` | `one`, `other` |
| `ar` | Arabic | `rtl` | `zero`, `one`, `two`, `few`, `many`, `other` |
| `de` | German | `ltr` | `one`, `other` |
| `it` | Italian | `ltr` | `one`, `many`, `other` |

## Updating a translation

1. Copy the English key and message structure into the target locale.
2. Translate the visitor-facing text while preserving placeholders such as
   `{name}`, HTML entities, URLs, and configuration key names.
3. Keep JSON valid and preserve the locale's `meta.direction` value.
4. Run `make test` to validate catalogs and the application in Docker.

Do not translate product names, code, route paths, configuration keys, or
literal values users enter. Keep translations concise enough to fit the
responsive layouts. Right-to-left locales must retain their declared `rtl`
direction.
