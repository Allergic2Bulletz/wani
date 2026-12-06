(function () {
  const token = new URLSearchParams(location.hash.slice(1)).get("token");
  if (!token) {
    document.getElementById("status").textContent =
      "No token in URL — reopen this page from the wani-client output.";
    return;
  }

  function api(path, body) {
    return fetch(path, {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Wani-Token": token },
      body: JSON.stringify(body),
    });
  }

  const statusEl = document.getElementById("status");
  const progressWrap = document.getElementById("progress-wrap");
  const progressLabel = document.getElementById("progress-label");
  const progressBar = document.getElementById("progress-bar");
  const sendCodeEl = document.getElementById("send-code");

  function setStatus(msg) {
    statusEl.textContent = msg;
  }

  function onEvent(ev) {
    switch (ev.type) {
      case "code":
        sendCodeEl.textContent = "Pairing code: " + ev.code;
        sendCodeEl.classList.remove("hidden");
        break;
      case "status":
        setStatus(ev.message);
        break;
      case "manifest":
        setStatus(`${ev.files} file(s), ${ev.bytes} bytes total`);
        break;
      case "destination":
        setStatus("Destination: " + ev.dir);
        break;
      case "progress": {
        progressWrap.classList.remove("hidden");
        const pct = ev.all_total > 0 ? Math.round((100 * ev.all_done) / ev.all_total) : 0;
        progressBar.value = pct;
        progressLabel.textContent = `${ev.file} — ${pct}% overall`;
        break;
      }
      case "done":
        setStatus("Done.");
        progressBar.value = 100;
        break;
      case "error":
        setStatus("Error: " + ev.message);
        break;
    }
  }

  // EventSource can't attach custom headers, so the token (required on every
  // API call, including this one) is sent via a streamed fetch() instead.
  async function connectEvents() {
    const resp = await fetch("/api/events", { headers: { "X-Wani-Token": token } });
    const reader = resp.body.getReader();
    const decoder = new TextDecoder();
    let buf = "";
    for (;;) {
      const { done, value } = await reader.read();
      if (done) return;
      buf += decoder.decode(value, { stream: true });
      let idx;
      while ((idx = buf.indexOf("\n\n")) >= 0) {
        const chunk = buf.slice(0, idx);
        buf = buf.slice(idx + 2);
        const line = chunk.split("\n").find((l) => l.startsWith("data: "));
        if (line) onEvent(JSON.parse(line.slice(6)));
      }
    }
  }

  // The event stream can drop for reasons that have nothing to do with the
  // transfer itself (e.g. an idle connection getting reset) — reconnect
  // instead of leaving the page looking permanently broken.
  async function connectEventsForever() {
    for (;;) {
      try {
        await connectEvents();
      } catch (err) {
        console.warn("event stream error, reconnecting:", err);
      }
      await new Promise((r) => setTimeout(r, 2000));
    }
  }
  connectEventsForever();

  document.querySelectorAll(".tab-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      document.querySelectorAll(".tab-btn").forEach((b) => b.classList.remove("active"));
      document.querySelectorAll(".tab").forEach((t) => t.classList.remove("active"));
      btn.classList.add("active");
      document.getElementById("tab-" + btn.dataset.tab).classList.add("active");
    });
  });

  document.getElementById("send-btn").addEventListener("click", async () => {
    const path = document.getElementById("send-path").value.trim();
    if (!path) return;
    sendCodeEl.classList.add("hidden");
    setStatus("Starting...");
    const resp = await api("/api/send", { path });
    if (!resp.ok) setStatus("Error: " + (await resp.text()));
  });

  document.getElementById("recv-btn").addEventListener("click", async () => {
    const code = document.getElementById("recv-code").value.trim();
    if (!code) return;
    const outDir = document.getElementById("recv-outdir").value.trim();
    setStatus("Starting...");
    const resp = await api("/api/receive", { code, out_dir: outDir });
    if (!resp.ok) setStatus("Error: " + (await resp.text()));
  });

  async function browseInto(apiPath, inputId) {
    const resp = await api(apiPath, {});
    if (!resp.ok) {
      setStatus("Error: " + (await resp.text()));
      return;
    }
    const result = await resp.json();
    if (!result.canceled) document.getElementById(inputId).value = result.path;
  }

  document.getElementById("browse-file-btn").addEventListener("click", () =>
    browseInto("/api/browse-file", "send-path")
  );
  document.getElementById("browse-folder-btn").addEventListener("click", () =>
    browseInto("/api/browse-folder", "send-path")
  );
  document.getElementById("browse-outdir-btn").addEventListener("click", () =>
    browseInto("/api/browse-folder", "recv-outdir")
  );
})();
