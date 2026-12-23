import { Call as $Call } from "/wails/runtime.js";

// Wails v3.1 identifies services by their full Go import path.
const service = "github.com/naheeju/klip-desktop/internal/desktop.Service.";
const api = (method, ...args) => $Call.ByName(service + method, ...args);
const $ = (id) => document.getElementById(id);
let currentFilter = "";
let currentState = null;
let expandedHistory = "";
let expandedContent = null;
let toastTimer = null;

function toast(message) {
  const element = $("toast");
  element.textContent = message;
  element.classList.add("visible");
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => element.classList.remove("visible"), 2300);
}

function escapeText(value) { return String(value ?? ""); }
function formatTime(value) {
  if (!value) return "Baru saja";
  const date = new Date(value);
  return new Intl.DateTimeFormat("id-ID", { hour: "2-digit", minute: "2-digit" }).format(date);
}
function timeLeft(value) {
  const seconds = Math.max(0, Math.ceil((new Date(value).getTime() - Date.now()) / 1000));
  return `${String(Math.floor(seconds / 60)).padStart(2, "0")}:${String(seconds % 60).padStart(2, "0")}`;
}
function button(label, className, onClick) {
  const node = document.createElement("button");
  node.type = "button";
  node.className = className;
  node.textContent = label;
  node.addEventListener("click", onClick);
  return node;
}

function renderDevices(devices = []) {
  const root = $("devices");
  root.replaceChildren();
  if (!devices.length) {
    const empty = document.createElement("div");
    empty.className = "empty-card";
    empty.innerHTML = '<div class="empty-icon">⌁</div><strong>Belum ada perangkat</strong><p>Sambungkan HP untuk mulai salin teks dan gambar dua arah.</p>';
    root.append(empty);
    return;
  }
  for (const device of devices) {
    const card = document.createElement("article");
    card.className = "device-card";
    const icon = document.createElement("div");
    icon.className = "device-icon";
    icon.textContent = "▯";
    const main = document.createElement("div");
    main.className = "device-main";
    const title = document.createElement("strong");
    title.textContent = escapeText(device.name || "Perangkat Android");
    const sub = document.createElement("div");
    sub.className = "device-sub";
    const status = document.createElement("span");
    status.className = `status-pill ${device.connected ? "connected" : ""}`;
    status.textContent = device.connected ? "Tersambung" : "Terputus";
    sub.append(status);
    if (device.ip) {
      const ip = document.createElement("span");
      ip.textContent = device.ip;
      sub.append(ip);
    }
    main.append(title, sub);
    const actions = document.createElement("div");
    actions.className = "device-actions";
    actions.append(button("Lupain HP", "text-action", async () => {
      if (!window.confirm(`Lupain ${device.name || "perangkat ini"}? Perangkat harus scan QR lagi untuk tersambung.`)) return;
      try { await api("ForgetDevice", device.id); toast("Perangkat dihapus"); await refresh(); }
      catch (error) { toast(`Gagal menghapus perangkat: ${error}`); }
    }));
    card.append(icon, main, actions);
    root.append(card);
  }
}

function renderPairing(pairing) {
  const panel = $("pairing-panel");
  const showButton = $("show-qr");
  if (!pairing) {
    panel.hidden = true;
    showButton.disabled = false;
    return;
  }
  panel.hidden = false;
  showButton.disabled = true;
  $("pairing-qr").src = pairing.imageDataUrl;
  $("pairing-countdown").textContent = timeLeft(pairing.expiresAt);
}

async function renderHistory() {
  const root = $("history");
  try {
    const entries = await api("ListHistory", currentFilter);
    $("history-count").textContent = `${entries.length} item`;
    root.replaceChildren();
    if (!entries.length) {
      const empty = document.createElement("div");
      empty.className = "history-empty";
      empty.textContent = "Belum ada yang disalin. Apa pun yang kamu salin akan muncul di sini.";
      root.append(empty);
      return;
    }
    for (const entry of entries) {
      const row = document.createElement("article");
      row.className = "history-row";
      const main = document.createElement("div");
      main.className = "history-row-main";
      const kind = document.createElement("div");
      kind.className = "history-kind";
      kind.textContent = entry.type === "image" ? "▧" : "T";
      const summary = document.createElement("div");
      summary.className = "history-summary";
      const title = document.createElement("strong");
      title.textContent = entry.type === "image" ? `Gambar · ${Math.max(1, Math.round(entry.size / 1024))} KB` : (entry.preview || "Teks kosong");
      const meta = document.createElement("small");
      meta.textContent = `${entry.source === "phone" ? "Dari HP" : "Dari laptop"} · ${formatTime(entry.copiedAt)}`;
      summary.append(title, meta);
      const copy = button("Salin lagi", "copy-button", async (event) => {
        event.stopPropagation();
        try { await api("CopyHistory", entry.id); toast("Disalin ke clipboard"); }
        catch (error) { toast(`Gagal menyalin: ${error}`); }
      });
      main.append(kind, summary, copy);
      main.addEventListener("click", async () => {
        if (expandedHistory === entry.id) {
          expandedHistory = "";
          expandedContent = null;
          await renderHistory();
          return;
        }
        expandedHistory = entry.id;
        try { expandedContent = await api("GetHistoryContent", entry.id); }
        catch (error) { expandedContent = null; toast(`Riwayat tidak tersedia: ${error}`); }
        await renderHistory();
      });
      row.append(main);
      if (expandedHistory === entry.id && expandedContent?.id === entry.id) {
        const detail = document.createElement("div");
        detail.className = "history-detail";
        if (expandedContent.imageDataUrl) {
          const image = document.createElement("img");
          image.src = expandedContent.imageDataUrl;
          image.alt = "Pratinjau gambar clipboard";
          detail.append(image);
        } else {
          const pre = document.createElement("pre");
          pre.textContent = expandedContent.text || "";
          detail.append(pre);
        }
        row.append(detail);
      }
      root.append(row);
    }
  } catch (error) {
    root.textContent = `Riwayat belum tersedia: ${error}`;
  }
}

async function refresh() {
  try {
    currentState = await api("GetState");
    renderDevices(currentState.devices || []);
    renderPairing(currentState.pairing || null);
    $("server-label").textContent = currentState.listening ? "Siap menyinkronkan" : "Server terputus";
    $("autostart").checked = Boolean(currentState.autostart);
  } catch (error) {
    $("server-label").textContent = "Tidak tersambung";
  }
  await renderHistory();
}

$("show-qr").addEventListener("click", async () => {
  const control = $("show-qr");
  control.disabled = true;
  try { await api("StartPairing"); await refresh(); toast("QR siap dipindai"); }
  catch (error) { toast(`Gagal membuat QR: ${error}`); control.disabled = false; }
});
$("cancel-pairing").addEventListener("click", async () => {
  try { await api("CancelPairing"); await refresh(); toast("Pairing dibatalkan"); }
  catch (error) { toast(`Gagal membatalkan pairing: ${error}`); }
});
$("autostart").addEventListener("change", async (event) => {
  try { await api("SetAutostart", event.target.checked); toast(event.target.checked ? "Klip akan jalan saat login" : "Autostart dimatikan"); }
  catch (error) { event.target.checked = !event.target.checked; toast(`Pengaturan gagal disimpan: ${error}`); }
});
for (const filter of document.querySelectorAll(".filter")) {
  filter.addEventListener("click", async () => {
    currentFilter = filter.dataset.filter || "";
    expandedHistory = "";
    expandedContent = null;
    document.querySelectorAll(".filter").forEach((item) => item.classList.toggle("active", item === filter));
    await renderHistory();
  });
}

await refresh();
setInterval(async () => {
  await refresh();
}, 2500);
