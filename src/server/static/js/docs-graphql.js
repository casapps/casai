(() => {
  const mount = document.getElementById("graphiql");
  if (!mount) return;

  const status = document.querySelector("[data-js-docs-status]");
  const fail = () => {
    mount.setAttribute("aria-busy", "false");
    if (status) status.textContent = status.dataset.error || "";
  };

  if (!window.React || !window.ReactDOM || !window.GraphiQL || typeof window.GraphiQL.createFetcher !== "function") {
    fail();
    return;
  }

  try {
    const fetcher = window.GraphiQL.createFetcher({ url: mount.dataset.endpoint });
    const explorer = window.React.createElement(window.GraphiQL, {
      fetcher,
      defaultQuery: mount.dataset.query,
      headerEditorEnabled: false,
      shouldPersistHeaders: false,
    });
    window.ReactDOM.render(explorer, mount);
    mount.setAttribute("aria-busy", "false");
    if (status) status.hidden = true;
  } catch {
    fail();
  }
})();
