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
  const screen = terminal.querySelector("[data-js-terminal-screen]");
  const status = terminal.querySelector("[data-js-terminal-status]");
  const form = terminal.querySelector("[data-js-terminal-form]");
  const input = terminal.querySelector("[data-js-terminal-input]");
  const streamField = terminal.querySelector("[data-js-terminal-stream]");
  if (!(output instanceof HTMLElement) || !(screen instanceof HTMLElement) || !(status instanceof HTMLElement) ||
      !(form instanceof HTMLFormElement) || !(input instanceof HTMLTextAreaElement) ||
      !(streamField instanceof HTMLInputElement)) return;

  status.hidden = false;
  form.hidden = false;

  const outputLimit = 65536;
  let emulator;
  let fitAddon;
  let eventSource;
  let reconnectTimer;
  let reconnectDelay = 1000;
  let expectedSequence = 1;
  let terminalBytes = 0;
  const decoder = new TextDecoder("utf-8");
  let escapeState = "normal";

  const filterTerminalBytes = (bytes, eof) => {
    const safe = [];
    for (const byte of bytes) {
      if (escapeState === "normal") {
        if (byte === 0x1b) escapeState = "escape";
        else if (byte === 0x90 || byte === 0x98 || byte === 0x9d || byte === 0x9e || byte === 0x9f) escapeState = "string";
        else safe.push(byte);
        continue;
      }
      if (escapeState === "escape") {
        if (byte === 0x5d || byte === 0x50 || byte === 0x58 || byte === 0x5e || byte === 0x5f) {
          escapeState = "string";
        } else {
          safe.push(0x1b, byte);
          escapeState = "normal";
        }
        continue;
      }
      if (escapeState === "string") {
        if (byte === 0x07 || byte === 0x9c) escapeState = "normal";
        else if (byte === 0x1b) escapeState = "string-escape";
        continue;
      }
      if (byte === 0x5c) escapeState = "normal";
      else if (byte !== 0x1b) escapeState = "string";
    }
    if (eof) escapeState = "normal";
    return Uint8Array.from(safe);
  };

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
    if (raw.length > outputLimit) throw new Error("terminal output exceeded its limit");
    const bytes = Uint8Array.from(raw, (character) => character.charCodeAt(0));
    const safeBytes = filterTerminalBytes(bytes, eof);
    if (emulator && safeBytes.length) {
      terminalBytes += safeBytes.length;
      if (terminalBytes > outputLimit) {
        emulator.reset();
        terminalBytes = safeBytes.length;
      }
      emulator.write(safeBytes);
    }
    let text = decoder.decode(safeBytes, { stream: !eof });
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

  const resizeTerminal = () => {
    if (!streamField.value || !terminal.dataset.resizeUrl) return;
    if (fitAddon) fitAddon.fit();
    const columns = Math.max(1, Math.min(1000, emulator?.cols || 80));
    const rows = Math.max(1, Math.min(1000, emulator?.rows || 24));
    const body = new FormData(form);
    body.set("stream_id", streamField.value);
    body.set("rows", String(rows));
    body.set("cols", String(columns));
    const controller = new AbortController();
    const timeout = window.setTimeout(() => controller.abort(), 30000);
    fetch(terminal.dataset.resizeUrl, { method: "POST", body, credentials: "same-origin", signal: controller.signal })
      .catch(() => {})
      .finally(() => window.clearTimeout(timeout));
  };

  if (typeof window.Terminal === "function" && window.FitAddon?.FitAddon) {
    const styles = window.getComputedStyle(output);
    emulator = new window.Terminal({
      convertEol: true,
      cursorBlink: false,
      fontFamily: styles.fontFamily,
      fontSize: Number.parseFloat(styles.fontSize) || 14,
      scrollback: 2000,
      theme: {
        background: window.getComputedStyle(document.documentElement).getPropertyValue("--color-bg-secondary").trim(),
        foreground: window.getComputedStyle(document.documentElement).getPropertyValue("--color-text").trim(),
        cursor: window.getComputedStyle(document.documentElement).getPropertyValue("--color-primary").trim(),
      },
    });
    fitAddon = new window.FitAddon.FitAddon();
    emulator.loadAddon(fitAddon);
    emulator.open(screen);
    screen.classList.add("terminal-screen--active");
    output.classList.add("visually-hidden");
    fitAddon.fit();
    emulator.onData((data) => { void sendBytes(data); });
    emulator.attachCustomKeyEventHandler((event) => {
      if (!streamField.value) return false;
      if (event.altKey && event.shiftKey && (event.key === "ArrowUp" || event.key === "ArrowDown")) return false;
      return true;
    });
    if (output.textContent && output.textContent !== output.dataset.noOutput) {
      emulator.write(filterTerminalBytes(new TextEncoder().encode(output.textContent), true));
    }
  } else {
    output.classList.remove("visually-hidden");
  }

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

  if (emulator) {
    const resizeObserver = new ResizeObserver(resizeTerminal);
    resizeObserver.observe(screen);
    window.addEventListener("resize", resizeTerminal);
  }

  connect();
})();
