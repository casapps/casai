(() => {
  const root = document.documentElement;
  const targets = [document.getElementById("swagger-ui"), document.getElementById("graphiql")].filter(Boolean);

  if (targets.length === 0) return;

  const sync = () => {
    const theme = ["theme-dark", "theme-light", "theme-auto"].find((name) => root.classList.contains(name)) || "theme-dark";
    for (const target of targets) {
      target.classList.remove("theme-dark", "theme-light", "theme-auto");
      target.classList.add(theme);
    }
  };

  sync();
  new MutationObserver(sync).observe(root, { attributes: true, attributeFilter: ["class"] });
})();
