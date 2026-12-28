# Vendored browser tools

These assets are served from the application's own static files. They are
loaded only by the page that uses them and are kept exactly as published in
their upstream npm packages.

| Tool | Version | License | Loaded by | Upstream package page | Archive SHA-1 |
|---|---:|---|---|---|---|
| Swagger UI distribution | 5.36.0 | Apache-2.0 | `/server/docs/swagger` | [swagger-ui-dist 5.36.0](https://www.npmjs.com/package/swagger-ui-dist/v/5.36.0) | `d5805b115efd5406d8d3987096fcf6b31519f590` |
| GraphiQL browser distribution | 1.4.7 | MIT | `/server/docs/graphql` | [graphiql 1.4.7](https://www.npmjs.com/package/graphiql/v/1.4.7) | `6a35acf0786d7518fbb986b75bf0a3d752c19c1a` |
| React | 18.3.1 | MIT | `/server/docs/graphql` | [react 18.3.1](https://www.npmjs.com/package/react/v/18.3.1) | `49ab892009c53933625bd16b2533fc754cab2891` |
| ReactDOM | 18.3.1 | MIT | `/server/docs/graphql` | [react-dom 18.3.1](https://www.npmjs.com/package/react-dom/v/18.3.1) | `c2265d79511b57d479b3dd3fdfa51536494c5cb4` |

## Published files used

- Swagger UI: `swagger-ui/5.36.0/swagger-ui.css`,
  `swagger-ui-bundle.js`, and `swagger-ui-standalone-preset.js`.
- GraphiQL: `graphiql/1.4.7/graphiql.min.css` and `graphiql.min.js`, with
  React and ReactDOM 18.3.1 browser builds.
- Each package's upstream license is stored beside its assets. Swagger UI's
  upstream `NOTICE` is also stored beside its assets.

The startup files and theme overrides under `static/js/` and `static/css/`
are project code, not vendored files.
