const terminalNode = document.getElementById("terminal");
const tabStripNode = document.getElementById("tab-strip");
const statusPathNode = document.getElementById("status-path");
const statusBadgeNode = document.getElementById("status-badge");
const statusSecondaryNode = document.getElementById("status-secondary");
const emptyStateNode = document.getElementById("empty-state");
const launchDialogNode = document.getElementById("launch-dialog");
const directoryListNode = document.getElementById("directory-list");
const directoryPathInput = document.getElementById("directory-path");
const dialogMessageNode = document.getElementById("dialog-message");
const runAsRootInput = document.getElementById("run-as-root");

const terminal = new Terminal({
  cursorBlink: true,
  convertEol: true,
  fontFamily: '"Iosevka Term", "JetBrains Mono", monospace',
  fontSize: 14,
  lineHeight: 1.2,
  scrollback: 5000,
  theme: {
    background: "#05070b",
    foreground: "#f3f2ef",
    cursor: "#f59e0b",
    cursorAccent: "#05070b",
    selectionBackground: "rgba(245, 158, 11, 0.28)"
  }
});

const fitAddon = new FitAddon.FitAddon();
terminal.loadAddon(fitAddon);
terminal.open(terminalNode);

const state = {
  sessions: [],
  activeSessionId: null,
  socket: null,
  socketSessionId: null,
  browsePath: "",
  browseParent: "",
  dialogOpen: false
};

function escapeHTML(value) {
  return value
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;");
}

function activeSession() {
  return state.sessions.find((session) => session.id === state.activeSessionId) || null;
}

function setDialogMessage(message, isError = false) {
  dialogMessageNode.textContent = message;
  dialogMessageNode.classList.toggle("error", isError);
}

function updateStatus() {
  const session = activeSession();

  if (!session) {
    statusPathNode.textContent = "Нет активной сессии";
    statusBadgeNode.textContent = "idle";
    statusSecondaryNode.textContent = "Создайте вкладку и выберите папку, откуда запускать codex.";
    emptyStateNode.hidden = state.sessions.length > 0;
    return;
  }

  statusPathNode.textContent = session.dir;

  if (session.running) {
    statusBadgeNode.textContent = session.as_root ? "running / root" : `running / ${session.user}`;
  } else if (typeof session.exit_code === "number") {
    statusBadgeNode.textContent = `exit ${session.exit_code}`;
  } else {
    statusBadgeNode.textContent = "stopped";
  }

  const detailParts = [session.title];
  if (session.as_root) {
    detailParts.push("root");
  } else if (session.user) {
    detailParts.push(session.user);
  }

  if (!session.running && session.exit_error) {
    detailParts.push(session.exit_error);
  }

  statusSecondaryNode.textContent = detailParts.join(" • ");
  emptyStateNode.hidden = true;
}

function renderTabs() {
  if (state.sessions.length === 0) {
    tabStripNode.innerHTML = "";
    updateStatus();
    return;
  }

  const tabsHTML = state.sessions.map((session) => {
    const activeClass = session.id === state.activeSessionId ? " active" : "";
    const dotClass = session.running ? "tab-dot running" : "tab-dot";
    const title = escapeHTML(session.title);
    const dir = escapeHTML(session.dir);

    return `
      <button class="tab-button${activeClass}" type="button" data-tab-id="${session.id}" title="${dir}">
        <span class="tab-label">${title}</span>
        <span class="tab-meta">
          <span class="${dotClass}"></span>
          <span>${session.as_root ? "root" : session.user}</span>
          <span class="tab-close" data-close-id="${session.id}" aria-label="Закрыть вкладку">×</span>
        </span>
      </button>
    `;
  }).join("");

  tabStripNode.innerHTML = tabsHTML;
  updateStatus();
}

function closeSocket() {
  if (state.socket) {
    state.socket.close();
  }

  state.socket = null;
  state.socketSessionId = null;
}

function wsURL(pathname) {
  const url = new URL(pathname, window.location.href);
  url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
  return url;
}

function base64ToBytes(value) {
  const binary = atob(value);
  const bytes = new Uint8Array(binary.length);

  for (let index = 0; index < binary.length; index += 1) {
    bytes[index] = binary.charCodeAt(index);
  }

  return bytes;
}

function sendResize() {
  if (!state.socket || state.socket.readyState !== WebSocket.OPEN || !state.socketSessionId) {
    return;
  }

  state.socket.send(JSON.stringify({
    type: "resize",
    cols: terminal.cols,
    rows: terminal.rows
  }));
}

function fitAndResize() {
  fitAddon.fit();
  sendResize();
}

function connectActiveSession() {
  const session = activeSession();
  if (!session) {
    closeSocket();
    terminal.reset();
    updateStatus();
    return;
  }

  if (state.socketSessionId === session.id && state.socket && state.socket.readyState <= WebSocket.OPEN) {
    updateStatus();
    return;
  }

  closeSocket();
  terminal.reset();
  terminal.write("\r\n[ connecting to codex session ]\r\n");

  const socket = new WebSocket(wsURL(`/api/sessions/${session.id}/ws`));
  socket.binaryType = "arraybuffer";

  state.socket = socket;
  state.socketSessionId = session.id;

  socket.addEventListener("open", () => {
    if (state.socketSessionId !== session.id) {
      return;
    }

    fitAndResize();
    terminal.focus();
  });

  socket.addEventListener("message", (event) => {
    if (state.socketSessionId !== session.id) {
      return;
    }

    if (typeof event.data === "string") {
      const message = JSON.parse(event.data);

      if (message.type === "snapshot") {
        terminal.reset();
        if (message.data) {
          terminal.write(base64ToBytes(message.data));
        }
        fitAndResize();
        return;
      }

      if (message.type === "state") {
        const current = activeSession();
        if (current && current.id === session.id) {
          current.running = message.running ?? current.running;
          current.exit_code = message.exit_code;
          current.exit_error = message.exit_error || "";
          renderTabs();
        }
      }

      return;
    }

    terminal.write(new Uint8Array(event.data));
  });

  socket.addEventListener("close", () => {
    if (state.socketSessionId === session.id) {
      state.socket = null;
      state.socketSessionId = null;
      refreshSessions({ keepActive: true });
    }
  });
}

async function refreshSessions({ keepActive = true } = {}) {
  const response = await fetch("/api/sessions", {
    headers: {
      "Accept": "application/json"
    }
  });

  if (!response.ok) {
    throw new Error("Не удалось получить список сессий");
  }

  const payload = await response.json();
  state.sessions = payload.sessions || [];

  if (state.sessions.length === 0) {
    state.activeSessionId = null;
    closeSocket();
    terminal.reset();
    renderTabs();
    emptyStateNode.hidden = false;
    return;
  }

  const activeStillExists = keepActive && state.sessions.some((session) => session.id === state.activeSessionId);
  if (!activeStillExists) {
    state.activeSessionId = state.sessions[0].id;
  }

  renderTabs();
  connectActiveSession();
}

async function loadDirectories(path = "") {
  setDialogMessage("Загружаю папки…");

  const url = new URL("/api/directories", window.location.href);
  if (path) {
    url.searchParams.set("path", path);
  }

  const response = await fetch(url, {
    headers: {
      "Accept": "application/json"
    }
  });

  const payload = await response.json();
  if (!response.ok) {
    throw new Error(payload.error || "Не удалось прочитать папку");
  }

  state.browsePath = payload.path;
  state.browseParent = payload.parent || "";
  directoryPathInput.value = payload.path;

  if (!payload.entries || payload.entries.length === 0) {
    directoryListNode.innerHTML = '<div class="directory-empty">В этой папке нет вложенных директорий.</div>';
  } else {
    directoryListNode.innerHTML = payload.entries.map((entry) => `
      <button class="directory-entry" type="button" data-dir-path="${escapeHTML(entry.path)}">
        <span class="directory-name">${escapeHTML(entry.name)}</span>
        <span class="directory-path">${escapeHTML(entry.path)}</span>
      </button>
    `).join("");
  }

  setDialogMessage("Текущая папка выбрана. Можно запускать.");
}

async function createSession() {
  setDialogMessage("Запускаю Codex…");

  const response = await fetch("/api/sessions", {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      "Accept": "application/json"
    },
    body: JSON.stringify({
      dir: state.browsePath || directoryPathInput.value.trim(),
      as_root: runAsRootInput.checked
    })
  });

  const payload = await response.json();
  if (!response.ok) {
    throw new Error(payload.error || "Не удалось запустить новую сессию");
  }

  state.dialogOpen = false;
  launchDialogNode.hidden = true;
  state.activeSessionId = payload.id;
  await refreshSessions({ keepActive: true });
}

function openDialog() {
  state.dialogOpen = true;
  launchDialogNode.hidden = false;
  setDialogMessage("");

  const preferredPath = state.browsePath || activeSession()?.dir || "";
  loadDirectories(preferredPath).catch((error) => {
    setDialogMessage(error.message, true);
    directoryListNode.innerHTML = '<div class="directory-empty">Не удалось загрузить директории.</div>';
  });
}

function closeDialog() {
  state.dialogOpen = false;
  launchDialogNode.hidden = true;
}

async function closeSession(id) {
  const response = await fetch(`/api/sessions/${id}`, {
    method: "DELETE"
  });

  if (!response.ok && response.status !== 404) {
    throw new Error("Не удалось закрыть вкладку");
  }

  if (state.activeSessionId === id) {
    closeSocket();
  }

  await refreshSessions({ keepActive: false });
}

tabStripNode.addEventListener("click", (event) => {
  const closeTarget = event.target.closest("[data-close-id]");
  if (closeTarget) {
    event.preventDefault();
    event.stopPropagation();
    closeSession(closeTarget.dataset.closeId).catch((error) => {
      statusSecondaryNode.textContent = error.message;
    });
    return;
  }

  const tabTarget = event.target.closest("[data-tab-id]");
  if (!tabTarget) {
    return;
  }

  state.activeSessionId = tabTarget.dataset.tabId;
  renderTabs();
  connectActiveSession();
});

directoryListNode.addEventListener("click", (event) => {
  const button = event.target.closest("[data-dir-path]");
  if (!button) {
    return;
  }

  loadDirectories(button.dataset.dirPath).catch((error) => {
    setDialogMessage(error.message, true);
  });
});

document.getElementById("open-launcher").addEventListener("click", openDialog);
document.getElementById("empty-launcher").addEventListener("click", openDialog);
document.getElementById("close-launcher").addEventListener("click", closeDialog);
document.getElementById("load-directory").addEventListener("click", () => {
  loadDirectories(directoryPathInput.value.trim()).catch((error) => {
    setDialogMessage(error.message, true);
  });
});
document.getElementById("go-parent").addEventListener("click", () => {
  if (!state.browseParent) {
    return;
  }

  loadDirectories(state.browseParent).catch((error) => {
    setDialogMessage(error.message, true);
  });
});
document.getElementById("select-directory").addEventListener("click", () => {
  createSession().catch((error) => {
    setDialogMessage(error.message, true);
  });
});

directoryPathInput.addEventListener("keydown", (event) => {
  if (event.key === "Enter") {
    event.preventDefault();
    loadDirectories(directoryPathInput.value.trim()).catch((error) => {
      setDialogMessage(error.message, true);
    });
  }
});

window.addEventListener("keydown", (event) => {
  if (event.key === "Escape" && state.dialogOpen) {
    closeDialog();
  }
});

terminal.onData((data) => {
  if (!state.socket || state.socket.readyState !== WebSocket.OPEN) {
    return;
  }

  state.socket.send(JSON.stringify({
    type: "input",
    data
  }));
});

const resizeObserver = new ResizeObserver(() => {
  fitAndResize();
});

resizeObserver.observe(terminalNode);
window.addEventListener("resize", fitAndResize);

refreshSessions().catch((error) => {
  statusPathNode.textContent = "Ошибка";
  statusBadgeNode.textContent = "offline";
  statusSecondaryNode.textContent = error.message;
});

setInterval(() => {
  refreshSessions({ keepActive: true }).catch(() => {});
}, 4000);
