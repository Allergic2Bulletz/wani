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

  function apiGet(path) {
    return fetch(path, { headers: { "X-Wani-Token": token } });
  }

  async function apiJSON(path, body) {
    const resp = body === undefined ? await apiGet(path) : await api(path, body);
    if (!resp.ok) throw new Error(await resp.text());
    if (resp.status === 204 || resp.headers.get("content-length") === "0") return null;
    return resp.json();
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
      case "pond_inbox":
        showToast(`New file "${ev.name}" from ${ev.from}`);
        if (ev.pond_id === currentPondID) refreshPondInbox();
        else refreshPondsList();
        break;
    }
  }

  function showToast(msg, isError) {
    const el = document.createElement("div");
    el.className = isError ? "toast toast-error" : "toast";
    el.textContent = msg;
    document.getElementById("toasts").appendChild(el);
    setTimeout(() => el.remove(), 6000);
  }

  // notify is the standard way to report the result of a pond action — the
  // status line alone was easy to miss (several testers reported "nothing
  // seemed to happen"), so every pond action also pops a toast.
  function notify(msg, isError) {
    setStatus(msg);
    showToast(msg, isError);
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
      setStatus("");
      if (btn.dataset.tab === "ponds") refreshPondsList();
      if (btn.dataset.tab === "host") refreshHostStatus();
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

  // browsePath opens a native file picker and returns the chosen path, or
  // null if the dialog was canceled — used where there's no visible text
  // input to drop the path into (pond upload/send).
  async function browsePath() {
    const result = await apiJSON("/api/browse-file", {});
    if (result.canceled) return null;
    return result.path;
  }

  function fmtBytes(n) {
    if (n < 1024) return n + " B";
    if (n < 1024 * 1024) return (n / 1024).toFixed(1) + " KB";
    return (n / (1024 * 1024)).toFixed(1) + " MB";
  }

  // ---- Ponds tab ----

  let currentPondID = null;
  let currentMemberID = null;
  let isHostSelf = false; // true when viewing the host's own pond in-process
  let pondUploadPath = "";
  let pondSendPath = "";

  // pondAPIBase routes every pond-detail call at either the normal
  // member-over-the-wire endpoints, or — when the host is browsing their
  // own pond — the in-process /api/host/self endpoints. Same view, same
  // JS, just a different backend underneath.
  function pondAPIBase() {
    return isHostSelf ? "/api/host/self" : `/api/ponds/${currentPondID}`;
  }

  async function refreshPondsList() {
    if (currentPondID) return; // detail view owns the screen for now
    const list = document.getElementById("ponds-list");
    list.innerHTML = "";

    // The pond this device hosts (if any) is just another row here — same
    // list, same click-to-open, same back button — rather than a special
    // path reachable only from the Host tab.
    let hostStatus = null;
    try {
      hostStatus = await apiJSON("/api/host/status");
    } catch (err) {
      hostStatus = null;
    }
    if (hostStatus && hostStatus.hosting) {
      list.appendChild(
        pondRow(hostStatus.pond_name, "Owner (hosting)", hostStatus.online, hostStatus.inbox_count, () =>
          openPond(hostStatus.pond_id, hostStatus.pond_name, hostStatus.owner_member_id, "Owner", true)
        )
      );
    }

    let ponds;
    try {
      ponds = await apiJSON("/api/ponds");
    } catch (err) {
      ponds = [];
    }
    for (const p of ponds) {
      list.appendChild(
        pondRow(p.pond_name, p.display_name, p.online, p.inbox_count, () =>
          openPond(p.pond_id, p.pond_name, p.member_id, p.display_name, false)
        )
      );
    }
  }

  function pondRow(pondName, who, online, inboxCount, onClick) {
    const row = document.createElement("div");
    row.className = "pond-row";
    const dot = `<span class="dot ${online ? "online" : "offline"}"></span>`;
    const badge = inboxCount > 0 ? `<span class="badge">${inboxCount}</span>` : "";
    row.innerHTML = `<span>${dot}${pondName} — ${who}</span>${badge}`;
    row.addEventListener("click", onClick);
    return row;
  }

  async function openPond(pondID, pondName, memberID, displayName, selfMode) {
    currentPondID = pondID;
    currentMemberID = memberID;
    isHostSelf = !!selfMode;
    document.getElementById("ponds-join-form").classList.add("hidden");
    document.getElementById("ponds-list").classList.add("hidden");
    document.getElementById("pond-detail").classList.remove("hidden");
    document.getElementById("pond-detail-name").textContent = pondName;
    document.getElementById("pond-detail-profile").textContent =
      `You: ${displayName} (member ID ${memberID})`;
    pondUploadPath = "";
    pondSendPath = "";
    document.getElementById("pond-upload-path").textContent = "";
    document.getElementById("pond-send-path").textContent = "";
    await Promise.all([refreshPondShared(), refreshPondInbox(), refreshPondMembers()]);
  }

  document.getElementById("pond-back-btn").addEventListener("click", () => {
    currentPondID = null;
    currentMemberID = null;
    isHostSelf = false;
    document.getElementById("pond-detail").classList.add("hidden");
    document.getElementById("ponds-join-form").classList.remove("hidden");
    document.getElementById("ponds-list").classList.remove("hidden");
    refreshPondsList();
  });

  function renderFileList(containerId, files, actionsFor) {
    const el = document.getElementById(containerId);
    el.innerHTML = "";
    if (!files || files.length === 0) {
      el.innerHTML = '<div class="muted">(empty)</div>';
      return;
    }
    for (const f of files) {
      const row = document.createElement("div");
      row.className = "list-row";
      const who = f.uploader_name ? `uploaded by ${f.uploader_name}` : "";
      row.innerHTML = `<span class="meta">${f.name} — ${fmtBytes(f.size)} ${who}</span><span class="actions"></span>`;
      row.querySelector(".actions").append(...actionsFor(f));
      el.appendChild(row);
    }
  }

  function actionBtn(label, onClick) {
    const b = document.createElement("button");
    b.className = "secondary";
    b.type = "button";
    b.textContent = label;
    b.addEventListener("click", onClick);
    return b;
  }

  async function refreshPondShared() {
    const files = await apiJSON(`${pondAPIBase()}/files?space=shared`);
    renderFileList("pond-shared-list", files, (f) => [
      actionBtn("Download", async () => {
        try {
          const r = await apiJSON(`${pondAPIBase()}/download`, { file_id: f.id });
          notify(`Downloaded ${f.name} to ${r.out_dir}`);
        } catch (err) {
          notify("Error: " + err.message, true);
        }
      }),
      actionBtn("Delete", async () => {
        try {
          await apiJSON(`${pondAPIBase()}/delete`, { file_id: f.id });
          notify(`Deleted ${f.name}.`);
          refreshPondShared();
        } catch (err) {
          notify("Error: " + err.message, true);
        }
      }),
    ]);
  }

  async function refreshPondInbox() {
    const files = await apiJSON(`${pondAPIBase()}/files?space=inbox`);
    renderFileList("pond-inbox-list", files, (f) => [
      actionBtn("Accept", async () => {
        try {
          const r = await apiJSON(`${pondAPIBase()}/inbox/accept`, { file_id: f.id });
          notify(`Downloaded ${f.name} to ${r.out_dir}`);
          refreshPondInbox();
          refreshPondsList();
        } catch (err) {
          notify("Error: " + err.message, true);
        }
      }),
      actionBtn("Decline", async () => {
        try {
          await apiJSON(`${pondAPIBase()}/inbox/decline`, { file_id: f.id });
          notify(`Declined ${f.name}.`);
          refreshPondInbox();
        } catch (err) {
          notify("Error: " + err.message, true);
        }
      }),
    ]);
  }

  async function refreshPondMembers() {
    const members = await apiJSON(`${pondAPIBase()}/members`);
    const list = document.getElementById("pond-members-list");
    list.innerHTML = "";
    const select = document.getElementById("pond-send-member");
    select.innerHTML = "";
    for (const m of members) {
      const row = document.createElement("div");
      row.className = "list-row";
      const admin = m.is_admin ? " (admin)" : "";
      row.innerHTML = `<span class="meta">${m.display_name}${admin}</span>`;
      list.appendChild(row);

      if (m.member_id === currentMemberID) continue; // can't send to yourself
      const opt = document.createElement("option");
      opt.value = m.member_id;
      opt.textContent = m.display_name;
      select.appendChild(opt);
    }
  }

  document.getElementById("pond-join-btn").addEventListener("click", async () => {
    const code = document.getElementById("pond-join-code").value.trim();
    const displayName = document.getElementById("pond-join-name").value.trim();
    if (!code) return notify("Enter an invite code first.", true);
    if (!displayName) return notify("Enter a display name first.", true);
    setStatus("Joining...");
    try {
      await apiJSON("/api/ponds/join", { code, display_name: displayName });
      document.getElementById("pond-join-code").value = "";
      document.getElementById("pond-join-name").value = "";
      notify("Joined.");
      refreshPondsList();
    } catch (err) {
      notify("Error: " + err.message, true);
    }
  });

  document.getElementById("pond-upload-browse-btn").addEventListener("click", async () => {
    const path = await browsePath();
    if (path) {
      pondUploadPath = path;
      document.getElementById("pond-upload-path").textContent = path;
    }
  });

  document.getElementById("pond-upload-btn").addEventListener("click", async () => {
    if (!pondUploadPath) return notify("Choose a file first.", true);
    setStatus("Uploading...");
    try {
      await apiJSON(`${pondAPIBase()}/upload`, { path: pondUploadPath });
      notify("Uploaded.");
      refreshPondShared();
    } catch (err) {
      notify("Error: " + err.message, true);
    }
  });

  document.getElementById("pond-send-browse-btn").addEventListener("click", async () => {
    const path = await browsePath();
    if (path) {
      pondSendPath = path;
      document.getElementById("pond-send-path").textContent = path;
    }
  });

  document.getElementById("pond-send-btn").addEventListener("click", async () => {
    const toMemberID = document.getElementById("pond-send-member").value;
    if (!pondSendPath) return notify("Choose a file first.", true);
    if (!toMemberID) return notify("Pick a recipient first.", true);
    setStatus("Sending...");
    try {
      await apiJSON(`${pondAPIBase()}/send`, { to_member_id: toMemberID, path: pondSendPath });
      notify("Sent.");
    } catch (err) {
      notify("Error: " + err.message, true);
    }
  });

  // ---- Host tab ----

  // settingsDirty guards the settings form against the 5s poll stomping on
  // an edit in progress — without this, an unsaved checkbox silently
  // reverts to the server's value the next time refreshHostStatus runs.
  let settingsDirty = false;
  const settingsFieldIDs = [
    "host-set-shared", "host-set-mailroom", "host-set-invite",
    "host-set-m2m", "host-set-cap", "host-set-expiry",
  ];
  settingsFieldIDs.forEach((id) => {
    document.getElementById(id).addEventListener("input", () => {
      settingsDirty = true;
      document.getElementById("host-settings-dirty").classList.remove("hidden");
    });
  });

  async function refreshHostStatus() {
    let s;
    try {
      s = await apiJSON("/api/host/status");
    } catch (err) {
      return;
    }
    const createForm = document.getElementById("host-create-form");
    const hostStatusEl = document.getElementById("host-status");
    if (!s.hosting) {
      createForm.classList.remove("hidden");
      hostStatusEl.classList.add("hidden");
      return;
    }
    createForm.classList.add("hidden");
    hostStatusEl.classList.remove("hidden");

    document.getElementById("host-name").textContent = `${s.pond_name} (${s.pond_id})`;
    document.getElementById("host-online").textContent = s.online ? "Online" : "Offline — reconnecting...";
    const capGB = (s.settings.storage_cap_bytes / (1024 * 1024 * 1024)).toFixed(1);
    document.getElementById("host-storage").textContent =
      `Storage: ${fmtBytes(s.storage_used)} of ${capGB} GB`;

    const list = document.getElementById("host-members-list");
    list.innerHTML = "";
    for (const m of s.members || []) {
      const row = document.createElement("div");
      row.className = "list-row";
      const admin = m.is_admin ? " (admin)" : "";
      const accepts = m.accepts_direct ? "accepting direct sends" : "not accepting direct sends";
      row.innerHTML = `<span class="meta">${m.display_name}${admin} — ${accepts}</span>`;
      list.appendChild(row);
    }

    if (settingsDirty) return; // don't clobber an edit in progress
    document.getElementById("host-set-shared").checked = s.settings.shared_enabled;
    document.getElementById("host-set-mailroom").checked = s.settings.mailroom_enabled;
    document.getElementById("host-set-invite").checked = s.settings.members_can_invite;
    document.getElementById("host-set-m2m").checked = s.settings.member_to_member;
    document.getElementById("host-set-cap").value = s.settings.storage_cap_bytes;
    document.getElementById("host-set-expiry").value = s.settings.mailroom_expiry_days;
  }

  document.getElementById("host-create-btn").addEventListener("click", async () => {
    const name = document.getElementById("host-create-name").value.trim();
    if (!name) return notify("Enter a pond name first.", true);
    setStatus("Creating pond...");
    try {
      await apiJSON("/api/host/create", { name });
      notify("Pond created.");
      refreshHostStatus();
    } catch (err) {
      notify("Error: " + err.message, true);
    }
  });

  document.getElementById("host-invite-btn").addEventListener("click", async () => {
    try {
      const r = await apiJSON("/api/host/invite", {});
      const el = document.getElementById("host-invite-code");
      el.textContent = r.code + " (click to copy)";
      el.classList.remove("hidden");
      el.onclick = () => {
        navigator.clipboard.writeText(r.code);
        showToast("Copied to clipboard!");
      };
    } catch (err) {
      notify("Error: " + err.message, true);
    }
  });

  document.getElementById("host-save-settings-btn").addEventListener("click", async () => {
    const settings = {
      shared_enabled: document.getElementById("host-set-shared").checked,
      mailroom_enabled: document.getElementById("host-set-mailroom").checked,
      members_can_invite: document.getElementById("host-set-invite").checked,
      member_to_member: document.getElementById("host-set-m2m").checked,
      storage_cap_bytes: parseInt(document.getElementById("host-set-cap").value, 10) || 0,
      mailroom_expiry_days: parseInt(document.getElementById("host-set-expiry").value, 10) || 0,
    };
    try {
      await apiJSON("/api/host/settings", settings);
      settingsDirty = false;
      document.getElementById("host-settings-dirty").classList.add("hidden");
      notify("Settings saved.");
      refreshHostStatus();
    } catch (err) {
      notify("Error: " + err.message, true);
    }
  });

  // Keep whatever's currently visible fresh without a manual refresh —
  // cheap local calls, not worth wiring more SSE event types for. An open
  // pond's own lists (shared/inbox/members) need this too, or changes made
  // by another member never show up until you back out and reopen it.
  setInterval(() => {
    if (currentPondID) {
      refreshPondShared();
      refreshPondInbox();
      refreshPondMembers();
    } else if (document.getElementById("tab-ponds").classList.contains("active")) {
      refreshPondsList();
    }
    if (document.getElementById("tab-host").classList.contains("active")) refreshHostStatus();
  }, 5000);
})();
