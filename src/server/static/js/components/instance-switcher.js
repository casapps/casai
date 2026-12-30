(() => {
  const terminal = document.querySelector("[data-js-instance-terminal]");
  const switcher = document.querySelector(".instance-switcher");
  const switches = Array.from(document.querySelectorAll("[data-js-instance-switch]"));
  const disclosures = Array.from(document.querySelectorAll("details[data-js-disclosure]"));
  disclosures.forEach((disclosure) => {
    const trigger = disclosure.querySelector(":scope > summary[data-js-disclosure-trigger]");
    if (!(trigger instanceof HTMLElement)) return;
    const syncExpanded = () => trigger.setAttribute("aria-expanded", String(disclosure.open));
    syncExpanded();
    disclosure.addEventListener("toggle", syncExpanded);
  });
  const isEditing = (target) => target instanceof Element && (
    target.matches("input, textarea, select") || target.isContentEditable ||
    Boolean(target.closest("[data-js-instance-terminal]"))
  );

  document.addEventListener("keydown", (event) => {
    if (event.key === "Escape") {
      const openDisclosure = [...disclosures].reverse().find((disclosure) => disclosure.open);
      if (openDisclosure) {
        const trigger = openDisclosure.querySelector(":scope > summary[data-js-disclosure-trigger]");
        openDisclosure.open = false;
        if (trigger instanceof HTMLElement) trigger.focus();
        event.preventDefault();
      }
      return;
    }
    if (!event.altKey || !event.shiftKey || event.ctrlKey || event.metaKey || isEditing(event.target)) return;
    if (event.key !== "ArrowUp" && event.key !== "ArrowDown") return;
    if (switches.length < 2) return;
    const currentID = terminal?.dataset.instance || switcher?.dataset.currentInstance || "";
    const currentIndex = switches.findIndex((form) => form.elements.instance?.value === currentID);
    const direction = event.key === "ArrowDown" ? 1 : -1;
    const nextIndex = currentIndex < 0 ? 0 : (currentIndex + direction + switches.length) % switches.length;
    const next = switches[nextIndex];
    if (!next) return;
    event.preventDefault();
    next.requestSubmit();
  });

  if (!terminal) return;

  const output = terminal.querySelector("[data-js-terminal-output]");
  const status = terminal.querySelector("[data-js-terminal-status]");
  const form = terminal.querySelector("[data-js-terminal-form]");
  const input = terminal.querySelector("[data-js-terminal-input]");
  const streamField = terminal.querySelector("[data-js-terminal-stream]");
  if (!(output instanceof HTMLElement) || !(status instanceof HTMLElement) ||
      !(form instanceof HTMLFormElement) || !(input instanceof HTMLTextAreaElement) ||
      !(streamField instanceof HTMLInputElement)) return;

  const outputLimit = 65536;
  let eventSource;
  let reconnectTimer;
  let reconnectDelay = 1000;
  let expectedSequence = 1;
  const decoder = new TextDecoder("utf-8");

  const setStatus = (value) => {
    status.textContent = value;
    const connected = value === status.dataset.live;
    status.classList.toggle("status-ok", connected);
    status.classList.toggle("status-warning", !connected);
  };

  const encodeBase64 = (value) => {
    const bytes = new TextEncoder().encode(value);
    let binary = "";
    for (const byte of bytes) binary += String.fromCharCode(byte);
    return btoa(binary);
  };

  const appendOutput = (encoded, eof) => {
    let raw;
    try {
      raw = atob(encoded || "");
    } catch {
      throw new Error("invalid output encoding");
    }
    const bytes = Uint8Array.from(raw, (character) => character.charCodeAt(0));
    let text = decoder.decode(bytes, { stream: !eof });
    if (eof) text += decoder.decode();
    text = text.replace(/\u001b(?:\[[0-?]*[ -/]*[@-~]|\][^\u0007]*(?:\u0007|\u001b\\)|[@-_])/g, "");
    text = text.replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/g, "").replace(/\r\n?/g, "\n");
    output.textContent = (output.textContent + text).slice(-outputLimit);
    output.scrollTop = output.scrollHeight;
  };

  const sendBytes = async (value) => {
    if (!streamField.value) return false;
    const body = new FormData(form);
    body.set("stream_id", streamField.value);
    body.set("data", encodeBase64(value));
    body.delete("input");
    const controller = new AbortController();
    const timeout = window.setTimeout(() => controller.abort(), 30000);
    try {
      const response = await fetch(terminal.dataset.inputUrl, {
        method: "POST",
        body,
        credentials: "same-origin",
        signal: controller.signal,
      });
      if (!response.ok) throw new Error("input request failed");
      return true;
    } catch {
      setStatus(status.dataset.sendFailed || status.dataset.disconnected || "");
      return false;
    } finally {
      window.clearTimeout(timeout);
    }
  };

  const connect = () => {
    if (!terminal.dataset.eventsUrl) return;
    setStatus(status.dataset.connecting || "");
    eventSource = new EventSource(terminal.dataset.eventsUrl, { withCredentials: true });
    eventSource.addEventListener("ready", (event) => {
      let message;
      try { message = JSON.parse(event.data); } catch { return; }
      if (typeof message.stream_id !== "string" || message.stream_id === "") return;
      streamField.value = message.stream_id;
      if (output.textContent === output.dataset.noOutput) output.textContent = "";
      expectedSequence = 1;
      reconnectDelay = 1000;
      setStatus(status.dataset.live || "");
    });
    eventSource.addEventListener("output", (event) => {
      let message;
      try { message = JSON.parse(event.data); } catch { return; }
      if (message.sequence !== expectedSequence || typeof message.data !== "string") {
        eventSource.close();
        streamField.value = "";
        setStatus(status.dataset.disconnected || "");
        scheduleReconnect();
        return;
      }
      expectedSequence += 1;
      try { appendOutput(message.data, message.eof === true); } catch {
        eventSource.close();
        streamField.value = "";
        setStatus(status.dataset.disconnected || "");
        scheduleReconnect();
        return;
      }
      if (message.eof === true) {
        streamField.value = "";
        setStatus(status.dataset.disconnected || "");
      }
    });
    eventSource.onerror = () => {
      eventSource.close();
      streamField.value = "";
      setStatus(status.dataset.disconnected || "");
      scheduleReconnect();
    };
  };

  const scheduleReconnect = () => {
    if (reconnectTimer) return;
    const delay = Math.min(30000, reconnectDelay);
    reconnectDelay = Math.min(30000, reconnectDelay * 2);
    const jitter = Math.random() * Math.min(3000, Math.ceil(delay / 5));
    reconnectTimer = window.setTimeout(() => {
      reconnectTimer = undefined;
      connect();
    }, delay + jitter);
  };

  form.addEventListener("submit", async (event) => {
    if (!streamField.value) return;
    event.preventDefault();
    if (input.value === "") return;
    const sent = await sendBytes(`${input.value}\r`);
    if (sent) input.value = "";
  });

  input.addEventListener("keydown", async (event) => {
    if (!streamField.value) return;
    const sequences = {
      ArrowUp: "\u001b[A",
      ArrowDown: "\u001b[B",
      ArrowRight: "\u001b[C",
      ArrowLeft: "\u001b[D",
      Tab: "\t",
      Escape: "\u001b",
    };
    if (event.ctrlKey && event.key.toLowerCase() === "c") {
      event.preventDefault();
      await sendBytes("\u0003");
      return;
    }
    if (event.key === "Enter" && !event.shiftKey) {
      event.preventDefault();
      if (await sendBytes(`${input.value}\r`)) input.value = "";
      return;
    }
    if (Object.hasOwn(sequences, event.key)) {
      event.preventDefault();
      await sendBytes(sequences[event.key]);
    }
  });

  window.addEventListener("resize", () => {
    if (!streamField.value || !terminal.dataset.resizeUrl) return;
    const style = window.getComputedStyle(output);
    const fontSize = Number.parseFloat(style.fontSize) || 16;
    const lineHeight = Number.parseFloat(style.lineHeight) || fontSize * 1.25;
    const columns = Math.max(1, Math.min(1000, Math.floor(output.clientWidth / (fontSize * 0.62))));
    const rows = Math.max(1, Math.min(1000, Math.floor(window.innerHeight * 0.55 / lineHeight)));
    const body = new FormData(form);
    body.set("stream_id", streamField.value);
    body.set("rows", String(rows));
    body.set("cols", String(columns));
    const controller = new AbortController();
    const timeout = window.setTimeout(() => controller.abort(), 30000);
    fetch(terminal.dataset.resizeUrl, { method: "POST", body, credentials: "same-origin", signal: controller.signal })
      .catch(() => {})
      .finally(() => window.clearTimeout(timeout));
  });

  connect();
})();
