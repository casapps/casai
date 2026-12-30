(() => {
  const mount = document.getElementById("swagger-ui");
  if (!mount) return;

  const status = document.querySelector("[data-js-docs-status]");
  const fail = () => {
    mount.setAttribute("aria-busy", "false");
    if (status) status.textContent = status.dataset.error || "";
  };

  if (typeof window.SwaggerUIBundle !== "function" || !window.SwaggerUIStandalonePreset) {
    fail();
    return;
  }

  try {
    window.SwaggerUIBundle({
      url: mount.dataset.specUrl,
      validatorUrl: null,
      dom_id: "#swagger-ui",
      deepLinking: true,
      displayRequestDuration: true,
      filter: true,
      presets: [window.SwaggerUIBundle.presets.apis, window.SwaggerUIStandalonePreset],
      layout: "StandaloneLayout",
      syntaxHighlight: { activated: true, theme: "agate" },
    });
    mount.setAttribute("aria-busy", "false");
    if (status) status.hidden = true;
  } catch {
    fail();
  }
})();
