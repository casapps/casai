# Vendored browser tools

These assets are served from the application's own static files. They are
loaded only by the page that uses them and are kept exactly as published in
their upstream npm packages.

| Tool | Version | License | Loaded by | Upstream package page | Archive SHA-1 |
|---|---:|---|---|---|---|
| xterm.js | 6.0.0 | MIT | `/` (authenticated instance terminal) | [@xterm/xterm 6.0.0](https://www.npmjs.com/package/@xterm/xterm/v/6.0.0) | `93637b0f2ee3a70718b5746a27c9c506af16745b` |
| xterm-addon-fit | 0.11.0 | MIT | `/` (authenticated instance terminal) | [@xterm/addon-fit 0.11.0](https://www.npmjs.com/package/@xterm/addon-fit/v/0.11.0) | `ba4778b69fcc9044a060c2176bbe077657d7b37e` |

## Published files used

- xterm.js: `xterm/6.0.0/xterm.js` and `xterm.css`; xterm-addon-fit:
  `xterm-addon-fit/0.11.0/addon-fit.js`. Each package's MIT license is stored
  beside its assets.

The startup files and theme overrides under `static/js/` and `static/css/`
are project code, not vendored files.
