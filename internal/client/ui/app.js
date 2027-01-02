(() => {
  "use strict";

  const hashParams = new URLSearchParams(window.location.hash.replace(/^#/, ""));
  let resolvedToken = hashParams.get("token") || "";
  if (resolvedToken) {
    try { sessionStorage.setItem("pulsedesk_local_token", resolvedToken); } catch (_) {}
    try { history.replaceState(null, "", window.location.pathname); } catch (_) {}
  } else {
    try { resolvedToken = sessionStorage.getItem("pulsedesk_local_token") || ""; } catch (_) {}
  }
  const LOCAL_TOKEN = resolvedToken;

  const state = {
    status: null,
    onlineMap: {},
    session: null, // { id, targetId, mode, transport, ws, hostInfo }
    fsPath: "/",
    fsEntries: [],
    downloads: {},
    uploadWaiters: {},
    tunnels: [],
    frameCount: 0,
    gotFirstFrame: false,
    decodingFrame: false,
    pendingFrame: null,
    lastFpsTick: Date.now(),
    lastWidth: 1280,
    lastHeight: 720,
    reqSeq: 1,
    activeDrawer: null,
    serverFormInitialized: false,
  };

  const $ = (id) => document.getElementById(id);

  let toastTimer = null;
  function toast(msg) {
    const el = $("toast");
    el.textContent = msg;
    el.classList.remove("hidden");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => el.classList.add("hidden"), 2600);
  }

  function formatID(raw) {
    const d = String(raw || "").replace(/\D/g, "").slice(0, 9);
    if (d.length <= 3) return d;
    if (d.length <= 6) return `${d.slice(0, 3)} ${d.slice(3)}`;
    return `${d.slice(0, 3)} ${d.slice(3, 6)} ${d.slice(6, 9)}`;
  }

  function formatBytes(n) {
    const num = Number(n) || 0;
    if (num < 1024) return `${num} B`;
    if (num < 1024 * 1024) return `${(num / 1024).toFixed(1)} KB`;
    return `${(num / (1024 * 1024)).toFixed(2)} MB`;
  }

  function transportLabel(t, viaNode = "") {
    if (t === "lan") return "局域网直连 · E2EE";
    if (t === "p2p") return "P2P 直连 · E2EE";
    if (viaNode === "global" || t === "relay:global") return "海外加密中继 (Google) · E2EE";
    if (viaNode === "cn" || t === "relay:cn") return "大陆加密中继 (VPS) · E2EE";
    return "VPS 加密中继 · E2EE";
  }

  async function api(path, body = null, method = body ? "POST" : "GET") {
    const opts = {
      method,
      headers: { "X-Local-Token": LOCAL_TOKEN },
    };
    if (body !== null) {
      opts.headers["Content-Type"] = "application/json";
      opts.body = JSON.stringify(body);
    }
    const res = await fetch(path, opts);
    return res.json();
  }

  async function sha256Hex(buf) {
    const digest = await crypto.subtle.digest("SHA-256", buf);
    return Array.from(new Uint8Array(digest)).map((b) => b.toString(16).padStart(2, "0")).join("");
  }

  function uint8ToB64(bytes) {
    let bin = "";
    const step = 0x8000;
    for (let i = 0; i < bytes.length; i += step) {
      bin += String.fromCharCode(...bytes.subarray(i, i + step));
    }
    return btoa(bin);
  }

  function b64ToUint8(b64) {
    const bin = atob(b64);
    const out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out;
  }

  // ==================== TABS ====================
  const tabBtns = Array.from(document.querySelectorAll('[role="tab"]'));
  function activateTab(tabId) {
    for (const btn of tabBtns) {
      const selected = btn.id === tabId;
      btn.setAttribute("aria-selected", selected ? "true" : "false");
      const panel = $(btn.getAttribute("aria-controls"));
      if (panel) panel.classList.toggle("hidden", !selected);
    }
  }
  tabBtns.forEach((btn, idx) => {
    btn.addEventListener("click", () => activateTab(btn.id));
    btn.addEventListener("keydown", (e) => {
      if (e.key === "ArrowRight") activateTab(tabBtns[(idx + 1) % tabBtns.length].id);
      if (e.key === "ArrowLeft") activateTab(tabBtns[(idx - 1 + tabBtns.length) % tabBtns.length].id);
    });
  });

  function syncRegionModeGroups() {
    const mode = document.querySelector('input[name="cfg-region-mode"]:checked')?.value || "auto";
    const isCustom = mode === "custom";
    $("group-dual-nodes").classList.toggle("hidden", isCustom);
    $("group-custom-node").classList.toggle("hidden", !isCustom);
  }

  document.querySelectorAll('input[name="cfg-region-mode"]').forEach((radio) => {
    radio.addEventListener("change", syncRegionModeGroups);
  });

  $("btn-goto-server").addEventListener("click", () => {
    activateTab("tab-server");
    const checked = document.querySelector('input[name="cfg-region-mode"]:checked');
    if (checked) checked.focus();
  });

  // ==================== STATUS & COCKPIT ====================
  async function refreshStatus() {
    try {
      const st = await api("/local/status");
      state.status = st;
      renderStatus(st);
    } catch (_) {}
  }

  function renderStatus(st) {
    const vps = $("vps-badge");
    const shortLabel = st.activeNodeShort || (st.activeNode === "global" ? "海外节点 (Google)" : st.activeNode === "cn" ? "大陆节点 (VPS)" : "VPS");
    if (st.serverConnected) {
      if (st.activeNode === "global") {
        vps.textContent = `已连接 · ${shortLabel}${st.standbyConnected ? " · 跨区互通" : ""}`;
      } else if (st.activeNode === "cn") {
        vps.textContent = `已连接 · ${shortLabel} · NAT: ${st.natType || "cone"}`;
      } else {
        vps.textContent = `已连接 VPS · NAT: ${st.natType || "cone"}`;
      }
      vps.className = "badge badge-ok";
    } else {
      vps.textContent = st.serverError ? `未连接 (${st.serverError.slice(0, 26)})` : `未连接 · ${shortLabel}`;
      vps.className = "badge badge-warn";
    }

    const activeLine = $("routing-active-line");
    const reasonLine = $("routing-reason-line");
    const stbyBadge = $("routing-standby-badge");
    if (activeLine) {
      const modeNames = { auto: "智能分流", cn: "固定大陆", global: "固定海外", custom: "自定义" };
      const mName = modeNames[st.regionMode] || "智能分流";
      activeLine.textContent = `当前节点: ${st.activeNodeLabel || shortLabel} (${mName}${st.idServer ? ` · ${st.idServer}` : ""})`;
    }
    if (reasonLine) {
      reasonLine.textContent = st.regionReason || "根据网络所属区域自动选择最优服务端";
    }
    if (stbyBadge) {
      if (st.standbyConnected) {
        stbyBadge.textContent = "大陆跨区互通已连接";
        stbyBadge.className = "badge badge-ok";
      } else {
        stbyBadge.className = "badge hidden";
      }
    }

    $("my-id-btn").textContent = st.deviceIdDisplay || formatID(st.deviceId);
    $("host-meta").textContent = `${st.hostname || ""} · ${st.os || ""}/${st.arch || ""}`;
    $("my-temp-pass").textContent = st.tempPass || "------";
    $("fixed-pass-flag").textContent = st.hasFixedPass ? "(已设置固定密码)" : "";
    $("direct-port-note").textContent = `直连监听端口: ${st.directPort} · 采集模式: ${st.captureMode || "-"}`;

    $("chk-paused").checked = Boolean(st.paused);
    $("chk-viewonly").checked = Boolean(st.viewOnly);
    $("chk-terminal").checked = Boolean(st.allowTerminal);
    $("chk-tunnel").checked = Boolean(st.allowTunnel);

    const active = st.activeSessions || [];
    const banner = $("incoming-banner");
    if (active.length > 0) {
      banner.classList.remove("hidden");
      $("incoming-text").textContent = `当前有 ${active.length} 个远程设备正在连接本机 (${active[0].remoteIp})`;
    } else {
      banner.classList.add("hidden");
    }

    const actList = $("activity-list");
    actList.textContent = "";
    for (const item of (st.activities || []).slice(0, 12)) {
      const li = document.createElement("li");
      const tm = document.createElement("span");
      tm.className = "activity-time";
      const d = new Date(item.timeMs);
      tm.textContent = d.toTimeString().slice(0, 8);
      const tx = document.createElement("span");
      tx.textContent = item.message;
      li.append(tm, tx);
      actList.appendChild(li);
    }

    if (!state.serverFormInitialized) {
      const modeVal = st.regionMode || "auto";
      const radio = document.querySelector(`input[name="cfg-region-mode"][value="${modeVal}"]`);
      if (radio) radio.checked = true;
      $("cfg-cn-server").value = st.cnServer || "";
      $("cfg-cn-relay").value = st.cnRelay || "";
      $("cfg-cn-key").value = st.cnKey || "";
      $("cfg-global-server").value = st.globalServer || "";
      $("cfg-global-key").value = st.globalKey || "";
      $("cfg-id-server").value = st.customIdServer || st.idServer || "";
      $("cfg-relay-server").value = st.customRelayServer || st.relayServer || "";
      $("cfg-server-key").value = st.customServerKey || st.serverKey || "";
      $("cfg-always-relay").checked = Boolean(st.alwaysRelay);
      syncRegionModeGroups();
      state.serverFormInitialized = true;
    }

    renderFavorites(st.favorites || []);
    renderRecents(st.recents || []);
  }

  function renderFavorites(list) {
    const tb = $("fav-tbody");
    tb.textContent = "";
    if (!list.length) {
      const tr = document.createElement("tr");
      const td = document.createElement("td");
      td.colSpan = 4;
      td.className = "meta-note";
      td.textContent = "暂无收藏设备。填入 9 位识别码并点击保存收藏。";
      tr.appendChild(td);
      tb.appendChild(tr);
      return;
    }
    for (const f of list) {
      const tr = document.createElement("tr");
      const tdStatus = document.createElement("td");
      const dot = document.createElement("span");
      const st = state.onlineMap[f.id];
      dot.className = `dot ${st === true ? "dot-online" : "dot-offline"}`;
      tdStatus.append(dot, document.createTextNode(st === true ? " 在线" : st === false ? " 离线" : " 待查询"));

      const tdId = document.createElement("td");
      tdId.className = "mono";
      tdId.textContent = formatID(f.id);

      const tdAlias = document.createElement("td");
      tdAlias.textContent = f.alias || "-";

      const tdAct = document.createElement("td");
      tdAct.className = "row-actions";
      const useBtn = document.createElement("button");
      useBtn.type = "button";
      useBtn.className = "btn-sm btn-primary";
      useBtn.textContent = "填入连接";
      useBtn.addEventListener("click", () => {
        $("target-id").value = formatID(f.id);
        $("target-pass").focus();
      });
      const delBtn = document.createElement("button");
      delBtn.type = "button";
      delBtn.className = "btn-sm";
      delBtn.textContent = "移除";
      delBtn.addEventListener("click", async () => {
        await api("/local/favorites", { action: "remove", id: f.id });
        refreshStatus();
      });
      tdAct.append(useBtn, delBtn);

      tr.append(tdStatus, tdId, tdAlias, tdAct);
      tb.appendChild(tr);
    }
  }

  function renderRecents(list) {
    const tb = $("recent-tbody");
    tb.textContent = "";
    if (!list.length) {
      const tr = document.createElement("tr");
      const td = document.createElement("td");
      td.colSpan = 4;
      td.className = "meta-note";
      td.textContent = "暂无最近连接记录。";
      tr.appendChild(td);
      tb.appendChild(tr);
      return;
    }
    for (const r of list) {
      const tr = document.createElement("tr");
      const tdId = document.createElement("td");
      tdId.className = "mono";
      tdId.textContent = formatID(r.id) + (r.alias ? ` (${r.alias})` : "");
      const tdMode = document.createElement("td");
      tdMode.textContent = r.mode || "desktop";
      const tdTrans = document.createElement("td");
      tdTrans.textContent = transportLabel(r.transport);
      const tdAct = document.createElement("td");
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "btn-sm";
      btn.textContent = "填入连接";
      btn.addEventListener("click", () => {
        $("target-id").value = formatID(r.id);
        $("target-pass").focus();
      });
      tdAct.appendChild(btn);
      tr.append(tdId, tdMode, tdTrans, tdAct);
      tb.appendChild(tr);
    }
  }

  async function refreshOnline() {
    const favs = (state.status && state.status.favorites) || [];
    if (!favs.length) return;
    const ids = favs.map((f) => f.id);
    const res = await api("/local/online", { ids });
    if (res.ok && Array.isArray(res.online)) {
      ids.forEach((id, idx) => { state.onlineMap[id] = Boolean(res.online[idx]); });
      renderFavorites(favs);
    }
  }

  // Copy helpers
  async function copyText(t, label) {
    try {
      await navigator.clipboard.writeText(t);
      toast(`已复制${label}`);
    } catch (_) {
      toast(`${label}: ${t}`);
    }
  }

  $("my-id-btn").addEventListener("click", () => copyText(state.status?.deviceId || "", "识别码"));
  $("btn-copy-id").addEventListener("click", () => copyText(state.status?.deviceId || "", "识别码"));
  $("btn-copy-pass").addEventListener("click", () => copyText(state.status?.tempPass || "", "临时密码"));
  $("btn-refresh-pass").addEventListener("click", async () => {
    await api("/local/pass/refresh", {});
    toast("已生成新的临时密码");
    refreshStatus();
  });
  $("btn-kick-all").addEventListener("click", async () => {
    await api("/local/kick", {});
    toast("已断开所有入站远控会话");
    refreshStatus();
  });

  for (const [id, key] of [
    ["chk-paused", "paused"],
    ["chk-viewonly", "viewOnly"],
    ["chk-terminal", "allowTerminal"],
    ["chk-tunnel", "allowTunnel"],
  ]) {
    $(id).addEventListener("change", async (e) => {
      await api("/local/flags", { [key]: e.target.checked });
      refreshStatus();
    });
  }

  $("target-id").addEventListener("input", (e) => {
    const fmt = formatID(e.target.value);
    if (e.target.value !== fmt) e.target.value = fmt;
  });

  $("fav-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const id = $("fav-id").value;
    const alias = $("fav-alias").value;
    await api("/local/favorites", { action: "upsert", id, alias });
    $("fav-id").value = "";
    $("fav-alias").value = "";
    await refreshStatus();
    refreshOnline();
    toast("已保存到地址簿");
  });

  $("btn-refresh-online").addEventListener("click", async () => {
    await refreshOnline();
    toast("已刷新在线状态");
  });

  $("server-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const regionMode = document.querySelector('input[name="cfg-region-mode"]:checked')?.value || "auto";
    const body = {
      regionMode,
      cnServer: $("cfg-cn-server").value.trim(),
      cnRelay: $("cfg-cn-relay").value.trim(),
      cnKey: $("cfg-cn-key").value.trim(),
      globalServer: $("cfg-global-server").value.trim(),
      globalKey: $("cfg-global-key").value.trim(),
      idServer: $("cfg-id-server").value.trim(),
      relayServer: $("cfg-relay-server").value.trim(),
      serverKey: $("cfg-server-key").value.trim(),
      alwaysRelay: $("cfg-always-relay").checked,
    };
    const fp = $("cfg-fixed-pass").value;
    if (fp !== "") body.fixedPass = fp;
    const res = await api("/local/server", body);
    $("cfg-fixed-pass").value = "";
    if (res && res.status) {
      state.status = res.status;
      renderStatus(res.status);
    }
    toast("已保存分流配置并重新连接");
    setTimeout(refreshStatus, 600);
  });

  $("btn-exit").addEventListener("click", async () => {
    await api("/local/exit", {});
    toast("正在安全退出...");
  });

  // ==================== CONNECT & SESSION ====================
  $("connect-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const errEl = $("connect-error");
    errEl.classList.add("hidden");
    const btn = $("btn-connect");
    btn.disabled = true;
    btn.textContent = "正在建立 E2EE 加密连接...";

    const mode = document.querySelector('input[name="conn-mode"]:checked')?.value || "desktop";
    try {
      const res = await api("/local/connect", {
        targetId: $("target-id").value,
        password: $("target-pass").value,
        mode,
        forceRelay: $("chk-force-relay").checked,
      });
      if (!res.ok) {
        errEl.textContent = res.error || "连接失败";
        errEl.classList.remove("hidden");
        return;
      }
      openSessionView(res);
    } catch (err) {
      errEl.textContent = String(err.message || err);
      errEl.classList.remove("hidden");
    } finally {
      btn.disabled = false;
      btn.textContent = "立即连接";
    }
  });

  function showCanvasStatus(text) {
    const box = $("canvas-status");
    const txt = $("canvas-status-text");
    if (!box || !txt) return;
    txt.textContent = text;
    box.classList.remove("hidden");
  }

  function hideCanvasStatus() {
    $("canvas-status")?.classList.add("hidden");
  }

  function openSessionView(res) {
    const wsURL = `ws://${window.location.host}/local/ws/session?sid=${encodeURIComponent(res.sessionId)}&token=${encodeURIComponent(LOCAL_TOKEN)}`;
    const ws = new WebSocket(wsURL);
    ws.binaryType = "arraybuffer";

    state.session = {
      id: res.sessionId,
      targetId: res.targetId,
      mode: res.mode,
      transport: res.transport,
      viaNode: res.viaNode || "",
      hostInfo: res.hostInfo || {},
      ws,
    };
    state.tunnels = [];
    state.downloads = {};
    state.uploadWaiters = {};
    state.fsPath = "/";
    state.fsEntries = [];
    state.frameCount = 0;
    state.gotFirstFrame = false;
    state.pendingFrame = null;
    state.lastFpsTick = Date.now();
    $("term-output").textContent = "";
    $("stream-stats").textContent = "-- FPS";

    const hw = Number(res.hostInfo?.width) || 0;
    const hh = Number(res.hostInfo?.height) || 0;
    if (hw > 0 && hh > 0) {
      canvas.width = hw;
      canvas.height = hh;
    }
    ctx.fillStyle = "#070a0e";
    ctx.fillRect(0, 0, canvas.width, canvas.height);

    if (!res.mode || res.mode === "desktop" || res.mode === "view") {
      showCanvasStatus("正在同步远程桌面画面...");
    } else {
      hideCanvasStatus();
    }

    const hostOS = String(res.hostInfo?.os || "").toLowerCase();
    document.querySelectorAll("[data-action^='android_']").forEach((btn) => {
      btn.style.display = (!hostOS || hostOS === "android") ? "" : "none";
    });
    document.querySelectorAll("[data-action='ctrl_alt_del'], [data-action='task_mgr'], [data-action='win_r']").forEach((btn) => {
      btn.style.display = hostOS === "android" ? "none" : "";
    });

    $("cockpit-view").classList.add("hidden");
    $("session-view").classList.remove("hidden");
    $("sess-peer-label").textContent = `${formatID(res.targetId)} · ${res.hostInfo?.hostname || "远程设备"}`;
    $("transport-badge").textContent = transportLabel(res.transport, res.viaNode);
    $("opt-lock-input").checked = Boolean(res.hostInfo?.viewOnly);
    requestAnimationFrame(fitCanvasToStage);

    ws.addEventListener("message", async (ev) => {
      if (typeof ev.data === "string") {
        let msg;
        try { msg = JSON.parse(ev.data); } catch (_) { return; }
        handleSessionJSON(msg);
      } else if (ev.data instanceof ArrayBuffer) {
        enqueueScreenFrame(new Uint8Array(ev.data));
      } else if (ev.data instanceof Blob) {
        try {
          const ab = await ev.data.arrayBuffer();
          enqueueScreenFrame(new Uint8Array(ab));
        } catch (_) {}
      }
    });

    ws.addEventListener("close", () => {
      if (state.session && state.session.ws === ws) {
        closeSessionView("会话已结束");
      }
    });

    ws.addEventListener("open", () => {
      if (res.mode === "files") openDrawer("files");
      else if (res.mode === "terminal") openDrawer("terminal");
      else if (res.mode === "tunnel") openDrawer("tunnel");
      else {
        closeDrawer();
        sendWS("desktop.keyframe", {});
      }
    });
  }

  function closeSessionView(msg) {
    const s = state.session;
    state.session = null;
    state.pendingFrame = null;
    state.downloads = {};
    state.uploadWaiters = {};
    hideCanvasStatus();
    if (s && s.ws) {
      try { s.ws.close(); } catch (_) {}
    }
    $("session-view").classList.add("hidden");
    $("cockpit-view").classList.remove("hidden");
    closeDrawer();
    if (msg) toast(msg);
    refreshStatus();
  }

  function sendWS(type, payload = {}, reqId = "") {
    if (!state.session || !state.session.ws || state.session.ws.readyState !== 1) return;
    const env = { type, payload };
    if (reqId) env.reqId = reqId;
    state.session.ws.send(JSON.stringify(env));
  }

  $("btn-disconnect").addEventListener("click", async () => {
    const sid = state.session?.id;
    if (sid) await api("/local/disconnect", { sessionId: sid }).catch(() => {});
    closeSessionView("已断开连接");
  });

  // ==================== SCREEN CANVAS ====================
  const canvas = $("remote-canvas");
  const ctx = canvas.getContext("2d");

  function fitCanvasToStage() {
    const st = $("canvas-stage");
    if (!st || canvas.classList.contains("actual-size")) {
      canvas.style.width = "";
      canvas.style.height = "";
      return;
    }
    const cw = Math.max(1, canvas.width || 1280);
    const ch = Math.max(1, canvas.height || 720);
    const sw = Math.max(120, st.clientWidth - 8);
    const sh = Math.max(120, st.clientHeight - 8);
    const scale = Math.min(sw / cw, sh / ch);
    canvas.style.width = `${Math.max(1, Math.round(cw * scale))}px`;
    canvas.style.height = `${Math.max(1, Math.round(ch * scale))}px`;
  }
  window.addEventListener("resize", fitCanvasToStage);

  function enqueueScreenFrame(bytes) {
    state.pendingFrame = bytes;
    if (!state.decodingFrame) {
      drainPendingFrames();
    }
  }

  async function drainPendingFrames() {
    state.decodingFrame = true;
    try {
      while (state.pendingFrame && state.session) {
        const next = state.pendingFrame;
        state.pendingFrame = null;
        await renderScreenBinary(next);
      }
    } finally {
      state.decodingFrame = false;
    }
  }

  async function renderScreenBinary(bytes) {
    if (bytes.length < 16 || bytes[0] !== 0x57) return;
    const frameType = bytes[1];
    const dv = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
    const w = dv.getUint16(4, true);
    const h = dv.getUint16(6, true);
    const seq = dv.getUint32(8, true);
    const pLen = dv.getUint32(12, true);
    if (16 + pLen !== bytes.length) return;

    const mime = frameType === 0x02 ? "image/png" : "image/jpeg";
    const blob = new Blob([bytes.subarray(16)], { type: mime });
    let bmp = null;
    try {
      bmp = await createImageBitmap(blob);
      if (!state.session) return;
      if (canvas.width !== w || canvas.height !== h) {
        canvas.width = w;
        canvas.height = h;
        fitCanvasToStage();
      }
      state.lastWidth = w;
      state.lastHeight = h;
      ctx.drawImage(bmp, 0, 0);
      if (seq > 0) {
        sendWS("desktop.ack", { seq });
      }

      hideCanvasStatus();
      state.frameCount++;
      const now = Date.now();
      if (!state.gotFirstFrame) {
        state.gotFirstFrame = true;
        fitCanvasToStage();
        $("stream-stats").textContent = `${w}×${h} · 实时`;
      } else if (now - state.lastFpsTick >= 1000) {
        const fps = ((state.frameCount * 1000) / (now - state.lastFpsTick)).toFixed(1);
        $("stream-stats").textContent = `${w}×${h} · ${fps} FPS`;
        state.frameCount = 0;
        state.lastFpsTick = now;
      }
    } catch (_) {
    } finally {
      if (bmp) {
        try { bmp.close(); } catch (_) {}
      }
    }
  }

  function normCoords(e) {
    const r = canvas.getBoundingClientRect();
    const nx = Math.max(0, Math.min(1, (e.clientX - r.left) / Math.max(1, r.width)));
    const ny = Math.max(0, Math.min(1, (e.clientY - r.top) / Math.max(1, r.height)));
    return { nx, ny };
  }

  function btnName(b) {
    if (b === 2) return "right";
    if (b === 1) return "middle";
    return "left";
  }

  function inputLocked() {
    return $("opt-lock-input").checked;
  }

  canvas.addEventListener("contextmenu", (e) => e.preventDefault());
  canvas.addEventListener("mousemove", (e) => {
    if (inputLocked()) return;
    const { nx, ny } = normCoords(e);
    sendWS("input.mouse", { op: "move", nx, ny });
  });
  canvas.addEventListener("mousedown", (e) => {
    canvas.focus();
    if (inputLocked()) return;
    const { nx, ny } = normCoords(e);
    sendWS("input.mouse", { op: "down", nx, ny, button: btnName(e.button) });
  });
  canvas.addEventListener("mouseup", (e) => {
    if (inputLocked()) return;
    const { nx, ny } = normCoords(e);
    sendWS("input.mouse", { op: "up", nx, ny, button: btnName(e.button) });
  });
  canvas.addEventListener("wheel", (e) => {
    if (inputLocked()) return;
    e.preventDefault();
    const { nx, ny } = normCoords(e);
    sendWS("input.mouse", { op: "wheel", nx, ny, deltaY: e.deltaY });
  }, { passive: false });

  canvas.addEventListener("keydown", (e) => {
    if (inputLocked() || e.isComposing || e.key === "Process") return;
    e.preventDefault();
    sendWS("input.key", { op: "down", key: e.key });
  });
  canvas.addEventListener("keyup", (e) => {
    if (inputLocked() || e.isComposing || e.key === "Process") return;
    e.preventDefault();
    sendWS("input.key", { op: "up", key: e.key });
  });
  canvas.addEventListener("compositionend", (e) => {
    if (!inputLocked() && e.data) {
      sendWS("input.text", { text: e.data });
    }
  });

  // Drag-and-drop file upload directly onto canvas
  const stage = $("canvas-stage");
  stage.addEventListener("dragover", (e) => {
    e.preventDefault();
    stage.classList.add("drop-active");
  });
  stage.addEventListener("dragleave", () => stage.classList.remove("drop-active"));
  stage.addEventListener("drop", async (e) => {
    e.preventDefault();
    stage.classList.remove("drop-active");
    if (e.dataTransfer?.files?.length) {
      openDrawer("files");
      for (const file of e.dataTransfer.files) {
        await uploadSingleFile(file, state.fsPath);
      }
      sendWS("fs.list", { path: state.fsPath }, `ls-${state.reqSeq++}`);
    }
  });

  $("opt-quality").addEventListener("input", (e) => {
    $("opt-quality-val").textContent = e.target.value;
    sendWS("desktop.config", { quality: Number(e.target.value) });
  });
  $("opt-fps").addEventListener("input", (e) => {
    $("opt-fps-val").textContent = e.target.value;
    sendWS("desktop.config", { fps: Number(e.target.value) });
  });
  $("opt-actual-size").addEventListener("change", (e) => {
    canvas.classList.toggle("actual-size", e.target.checked);
    fitCanvasToStage();
  });
  document.querySelectorAll("[data-action]").forEach((btn) => {
    btn.addEventListener("click", () => {
      sendWS("input.shortcut", { action: btn.dataset.action });
      toast(`已发送快捷操作: ${btn.textContent}`);
    });
  });
  $("btn-keyframe").addEventListener("click", () => sendWS("desktop.keyframe", {}));
  $("btn-retry-frame")?.addEventListener("click", () => {
    sendWS("desktop.resume", {});
    sendWS("desktop.keyframe", {});
    toast("已请求重新同步远程画面");
  });
  $("btn-shot").addEventListener("click", () => {
    const a = document.createElement("a");
    a.href = canvas.toDataURL("image/png");
    a.download = `pulsedesk-${state.session?.targetId || "screen"}-${Date.now()}.png`;
    a.click();
  });
  $("btn-fullscreen").addEventListener("click", () => {
    if (!document.fullscreenElement) stage.requestFullscreen?.().catch(() => {});
    else document.exitFullscreen?.().catch(() => {});
  });

  // ==================== DRAWERS ====================
  function openDrawer(name) {
    state.activeDrawer = name;
    $("session-drawer").classList.remove("hidden");
    const titles = { files: "文件管理", terminal: "远程终端", clipboard: "剪贴板与键入", tunnel: "TCP 端口隧道" };
    $("drawer-title").textContent = titles[name] || name;
    for (const k of ["files", "terminal", "clipboard", "tunnel"]) {
      $(`drawer-${k}`).classList.toggle("hidden", k !== name);
    }
    if (name === "files") sendWS("fs.list", { path: state.fsPath }, `ls-${state.reqSeq++}`);
    if (name === "terminal") sendWS("term.open", { termId: "default" });
    if (name === "tunnel") refreshTunnels();
  }

  function closeDrawer() {
    state.activeDrawer = null;
    $("session-drawer").classList.add("hidden");
  }

  document.querySelectorAll("[data-drawer]").forEach((btn) => {
    btn.addEventListener("click", () => {
      const target = btn.dataset.drawer;
      if (state.activeDrawer === target) closeDrawer();
      else openDrawer(target);
    });
  });
  $("btn-close-drawer").addEventListener("click", closeDrawer);

  // ==================== JSON MESSAGES ====================
  function handleSessionJSON(msg) {
    const p = msg.payload || {};
    switch (msg.type) {
      case "session.meta":
        if (p.tunnels) { state.tunnels = p.tunnels; renderTunnels(); }
        break;
      case "desktop.status":
        if (p.ok === false) {
          showCanvasStatus(`远程画面暂不可用：${p.error || "被控端采集受限"}`);
        } else {
          hideCanvasStatus();
        }
        break;
      case "session.closed":
      case "host.kick":
        closeSessionView(p.message || p.reason || "连接已被被控端断开");
        break;
      case "host.updateCaps":
        if (typeof p.viewOnly === "boolean") $("opt-lock-input").checked = p.viewOnly;
        break;
      case "fs.list.res":
        state.fsPath = p.path || "/";
        state.fsEntries = p.entries || [];
        renderFS();
        break;
      case "fs.op.res":
        sendWS("fs.list", { path: state.fsPath }, `ls-${state.reqSeq++}`);
        break;
      case "fs.error":
        toast(p.message || "文件操作失败");
        break;
      case "fs.uploadAck":
        if (state.uploadWaiters[p.transferId]?.ack) state.uploadWaiters[p.transferId].ack();
        break;
      case "fs.uploadDone":
        if (state.uploadWaiters[p.transferId]?.done) state.uploadWaiters[p.transferId].done(p);
        toast("文件上传并校验成功");
        break;
      case "fs.downloadChunk": {
        const tid = p.transferId;
        if (!state.downloads[tid]) state.downloads[tid] = { name: p.name, chunks: [] };
        state.downloads[tid].chunks.push(b64ToUint8(p.dataB64));
        break;
      }
      case "fs.downloadEnd": {
        const dl = state.downloads[p.transferId];
        delete state.downloads[p.transferId];
        if (!dl) break;
        const blob = new Blob(dl.chunks);
        const url = URL.createObjectURL(blob);
        const a = document.createElement("a");
        a.href = url;
        a.download = p.name || dl.name || "download.bin";
        document.body.appendChild(a);
        a.click();
        a.remove();
        setTimeout(() => URL.revokeObjectURL(url), 60000);
        toast(`已下载 ${a.download}`);
        break;
      }
      case "term.data": {
        const out = $("term-output");
        out.textContent += p.data || "";
        if (out.textContent.length > 100000) out.textContent = out.textContent.slice(-80000);
        out.scrollTop = out.scrollHeight;
        break;
      }
      case "clipboard.ack":
        toast(p.ok ? "已写入远程剪贴板" : `剪贴板失败: ${p.error || ""}`);
        break;
      case "tunnel.list":
        state.tunnels = p.tunnels || [];
        renderTunnels();
        break;
    }
  }

  // ==================== FILE MANAGER ====================
  function renderFS() {
    $("fs-breadcrumbs").textContent = state.fsPath;
    const filter = $("fs-filter").value.trim().toLowerCase();
    const tb = $("fs-tbody");
    tb.textContent = "";
    const entries = state.fsEntries.filter((e) => !filter || e.name.toLowerCase().includes(filter));
    if (!entries.length) {
      const tr = document.createElement("tr");
      const td = document.createElement("td");
      td.colSpan = 3;
      td.className = "meta-note";
      td.textContent = "目录为空";
      tr.appendChild(td);
      tb.appendChild(tr);
      return;
    }
    for (const e of entries) {
      const tr = document.createElement("tr");
      const tdName = document.createElement("td");
      if (e.isDir) {
        const btn = document.createElement("button");
        btn.type = "button";
        btn.className = "btn-sm btn-ghost";
        btn.textContent = `[目录] ${e.name}`;
        btn.addEventListener("click", () => sendWS("fs.list", { path: e.path }, `ls-${state.reqSeq++}`));
        tdName.appendChild(btn);
      } else {
        tdName.textContent = e.name;
      }
      const tdSize = document.createElement("td");
      tdSize.className = "mono meta-note";
      tdSize.textContent = e.isDir ? "-" : formatBytes(e.size);

      const tdAct = document.createElement("td");
      tdAct.className = "row-actions";
      if (!e.isDir) {
        const dl = document.createElement("button");
        dl.type = "button";
        dl.className = "btn-sm";
        dl.textContent = "下载";
        dl.addEventListener("click", () => sendWS("fs.download", { path: e.path }, `dl-${state.reqSeq++}`));
        tdAct.appendChild(dl);
      }
      const ren = document.createElement("button");
      ren.type = "button";
      ren.className = "btn-sm";
      ren.textContent = "重命名";
      ren.addEventListener("click", () => {
        const nv = prompt("输入新名称:", e.name);
        if (!nv || nv === e.name) return;
        const parent = e.path.slice(0, e.path.lastIndexOf("/")) || "";
        const to = `${parent}/${nv}`.replace(/\/+/g, "/");
        sendWS("fs.rename", { from: e.path, to }, `ren-${state.reqSeq++}`);
      });
      const del = document.createElement("button");
      del.type = "button";
      del.className = "btn-sm";
      del.textContent = "删除";
      del.addEventListener("click", () => {
        if (!confirm(`确定删除 ${e.name}？`)) return;
        sendWS("fs.delete", { path: e.path }, `del-${state.reqSeq++}`);
      });
      tdAct.append(ren, del);

      tr.append(tdName, tdSize, tdAct);
      tb.appendChild(tr);
    }
  }

  $("fs-filter").addEventListener("input", renderFS);
  $("btn-fs-refresh").addEventListener("click", () => sendWS("fs.list", { path: state.fsPath }, `ls-${state.reqSeq++}`));
  $("btn-fs-up").addEventListener("click", () => {
    const p = state.fsPath.replace(/\/+$/, "");
    const idx = p.lastIndexOf("/");
    const up = idx <= 0 ? "/" : p.slice(0, idx);
    sendWS("fs.list", { path: up }, `ls-${state.reqSeq++}`);
  });
  $("btn-fs-mkdir").addEventListener("click", () => {
    const name = prompt("新文件夹名称:");
    if (!name) return;
    const path = `${state.fsPath.replace(/\/+$/, "")}/${name}`.replace(/\/+/g, "/");
    sendWS("fs.mkdir", { path }, `mk-${state.reqSeq++}`);
  });

  async function uploadSingleFile(file, dir) {
    const tid = `up-${Date.now()}-${state.reqSeq++}`;
    const ab = await file.arrayBuffer();
    const bytes = new Uint8Array(ab);
    const hash = await sha256Hex(ab);

    const ackP = new Promise((resolve) => {
      state.uploadWaiters[tid] = { ack: resolve };
    });
    sendWS("fs.uploadStart", { transferId: tid, dir, name: file.name, size: bytes.length }, tid);
    await Promise.race([ackP, new Promise((r) => setTimeout(r, 4000))]);

    const chunkSize = 32 * 1024;
    for (let off = 0; off < bytes.length; off += chunkSize) {
      const slice = bytes.subarray(off, Math.min(off + chunkSize, bytes.length));
      sendWS("fs.uploadChunk", { transferId: tid, dataB64: uint8ToB64(slice) });
    }
    const doneP = new Promise((resolve) => {
      state.uploadWaiters[tid] = { done: resolve };
    });
    sendWS("fs.uploadEnd", { transferId: tid, sha256: hash }, tid);
    await Promise.race([doneP, new Promise((r) => setTimeout(r, 8000))]);
    delete state.uploadWaiters[tid];
  }

  $("fs-upload-input").addEventListener("change", async (e) => {
    const files = Array.from(e.target.files || []);
    for (const f of files) {
      await uploadSingleFile(f, state.fsPath);
    }
    e.target.value = "";
    sendWS("fs.list", { path: state.fsPath }, `ls-${state.reqSeq++}`);
  });

  // ==================== TERMINAL ====================
  $("btn-term-open").addEventListener("click", () => sendWS("term.open", { termId: "default" }));
  $("btn-term-ctrlc").addEventListener("click", () => sendWS("term.input", { termId: "default", data: "\x03" }));
  $("btn-term-clear").addEventListener("click", () => { $("term-output").textContent = ""; });
  $("term-form").addEventListener("submit", (e) => {
    e.preventDefault();
    const val = $("term-input").value;
    sendWS("term.input", { termId: "default", data: val + "\n" });
    $("term-input").value = "";
  });

  // ==================== CLIPBOARD ====================
  $("btn-clip-set").addEventListener("click", () => {
    sendWS("clipboard.set", { text: $("clip-text").value }, `cb-${state.reqSeq++}`);
  });
  $("btn-clip-type").addEventListener("click", () => {
    sendWS("input.text", { text: $("clip-text").value });
    toast("已发送到远程输入");
  });

  // ==================== TUNNELS ====================
  async function refreshTunnels() {
    if (!state.session) return;
    const res = await api(`/local/tunnel/list?sessionId=${encodeURIComponent(state.session.id)}`);
    if (res.ok) {
      state.tunnels = res.tunnels || [];
      renderTunnels();
    }
  }

  function renderTunnels() {
    const tb = $("tun-tbody");
    tb.textContent = "";
    if (!state.tunnels.length) {
      const tr = document.createElement("tr");
      const td = document.createElement("td");
      td.colSpan = 3;
      td.className = "meta-note";
      td.textContent = "暂无端口转发规则";
      tr.appendChild(td);
      tb.appendChild(tr);
      return;
    }
    for (const t of state.tunnels) {
      const tr = document.createElement("tr");
      const tdMap = document.createElement("td");
      tdMap.className = "mono";
      tdMap.textContent = `127.0.0.1:${t.localPort} -> ${t.targetHost}:${t.targetPort}`;
      const tdSt = document.createElement("td");
      tdSt.className = "meta-note";
      tdSt.textContent = t.lastError ? t.lastError : `连接 ${t.activeConns} · ↑${formatBytes(t.bytesTx)} ↓${formatBytes(t.bytesRx)}`;
      const tdAct = document.createElement("td");
      const rm = document.createElement("button");
      rm.type = "button";
      rm.className = "btn-sm";
      rm.textContent = "移除";
      rm.addEventListener("click", async () => {
        const res = await api("/local/tunnel/remove", { sessionId: state.session.id, id: t.id });
        if (res.ok) {
          state.tunnels = res.tunnels || [];
          renderTunnels();
        }
      });
      tdAct.appendChild(rm);
      tr.append(tdMap, tdSt, tdAct);
      tb.appendChild(tr);
    }
  }

  $("tunnel-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    if (!state.session) return;
    const res = await api("/local/tunnel/add", {
      sessionId: state.session.id,
      localPort: Number($("tun-local-port").value) || 0,
      targetHost: $("tun-target-host").value.trim() || "127.0.0.1",
      targetPort: Number($("tun-target-port").value),
    });
    if (!res.ok) {
      toast(res.error || "添加隧道失败");
      return;
    }
    state.tunnels = res.tunnels || [];
    renderTunnels();
    toast(`隧道已开启: 127.0.0.1:${res.tunnel.localPort}`);
  });

  // Init polling
  refreshStatus().then(() => refreshOnline());
  setInterval(() => {
    if (!state.session) refreshStatus();
  }, 2500);
  setInterval(() => {
    if (!state.session) refreshOnline();
    else if (state.activeDrawer === "tunnel") refreshTunnels();
  }, 8000);
})();
