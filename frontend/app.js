/* Пульт — логика дашборда.
   Каждые 5 секунд опрашивает api-gateway:
     /api/hosts, /api/metrics, /api/alerts, /health
   и обновляет графики Chart.js, живые значения и списки алертов. */

const API = `http://${location.hostname}:8080`;
const POLL_MS = 5000;
const POINTS = 60; // сколько точек держим на графиках

const css = (name) =>
  getComputedStyle(document.documentElement).getPropertyValue(name).trim();

const COLORS = {
  cpu: css("--cpu"),
  ram: css("--ram"),
  disk: css("--disk"),
  rx: css("--net-rx"),
  tx: css("--net-tx"),
  grid: "rgba(134, 148, 172, 0.12)",
  tick: css("--muted"),
};

let currentHost = null;

/* ---------- графики ---------- */

Chart.defaults.font.family = '"IBM Plex Mono", monospace';
Chart.defaults.font.size = 10.5;
Chart.defaults.color = COLORS.tick;

function makeLineChart(canvasId, datasets, yMax) {
  return new Chart(document.getElementById(canvasId), {
    type: "line",
    data: { labels: [], datasets },
    options: {
      responsive: true,
      maintainAspectRatio: false,
      animation: false,
      interaction: { mode: "index", intersect: false },
      plugins: {
        legend: {
          display: datasets.length > 1,
          labels: { boxWidth: 10, boxHeight: 2 },
        },
      },
      scales: {
        x: { grid: { color: COLORS.grid }, ticks: { maxTicksLimit: 8 } },
        y: {
          grid: { color: COLORS.grid },
          min: 0,
          ...(yMax ? { max: yMax } : {}),
        },
      },
    },
  });
}

const ds = (label, color, fill = false) => ({
  label,
  data: [],
  borderColor: color,
  backgroundColor: color + "22",
  borderWidth: 1.6,
  pointRadius: 0,
  tension: 0.3,
  fill,
});

const charts = {
  cpu: makeLineChart("chartCpu", [ds("CPU", COLORS.cpu, true)], 100),
  ram: makeLineChart("chartRam", [ds("RAM", COLORS.ram, true)], 100),
  disk: makeLineChart("chartDisk", [ds("Диск", COLORS.disk, true)], 100),
  net: makeLineChart("chartNet", [
    ds("приём ↓", COLORS.rx),
    ds("отдача ↑", COLORS.tx),
  ]),
};

/* ---------- запросы ---------- */

async function getJSON(path) {
  const resp = await fetch(API + path);
  if (!resp.ok) throw new Error(`${path}: HTTP ${resp.status}`);
  return resp.json();
}

async function refreshHosts() {
  const hosts = await getJSON("/api/hosts");
  const select = document.getElementById("hostSelect");
  const existing = [...select.options].map((o) => o.value);

  if (JSON.stringify(existing) !== JSON.stringify(hosts)) {
    select.innerHTML = "";
    for (const h of hosts) {
      const opt = document.createElement("option");
      opt.value = opt.textContent = h;
      select.appendChild(opt);
    }
  }
  if (!currentHost && hosts.length) currentHost = hosts[0];
  if (currentHost) select.value = currentHost;
}

async function refreshMetrics() {
  if (!currentHost) return;
  const rows = await getJSON(
    `/api/metrics?host=${encodeURIComponent(currentHost)}&limit=${POINTS}`
  );
  if (!rows.length) return;

  const labels = rows.map((r) =>
    new Date(r.created_at).toLocaleTimeString("ru-RU")
  );

  const apply = (chart, series) => {
    chart.data.labels = labels;
    series.forEach((s, i) => (chart.data.datasets[i].data = s));
    chart.update("none");
  };

  apply(charts.cpu, [rows.map((r) => r.cpu_percent)]);
  apply(charts.ram, [rows.map((r) => r.ram_percent)]);
  apply(charts.disk, [rows.map((r) => r.disk_percent)]);
  apply(charts.net, [
    rows.map((r) => r.net_rx_kbps),
    rows.map((r) => r.net_tx_kbps),
  ]);

  const last = rows[rows.length - 1];
  setKPI("Cpu", last.cpu_percent, "%");
  setKPI("Ram", last.ram_percent, "%");
  setKPI("Disk", last.disk_percent, "%");

  document.getElementById("kpiNet").textContent =
    `${fmt(last.net_rx_kbps)} / ${fmt(last.net_tx_kbps)} кбит/с`;
  const netLoad = Math.min(
    100,
    ((last.net_rx_kbps + last.net_tx_kbps) / 10000) * 100
  );
  document.getElementById("barNet").style.width = netLoad + "%";

  document.getElementById("lastUpdate").textContent =
    `последнее обновление: ${new Date(last.created_at).toLocaleTimeString("ru-RU")} · хост: ${currentHost}`;
}

function setKPI(name, value, unit) {
  document.getElementById("kpi" + name).textContent = fmt(value) + unit;
  document.getElementById("bar" + name).style.width =
    Math.min(100, value) + "%";
}

const fmt = (v) =>
  v >= 100 ? Math.round(v).toString() : (Math.round(v * 10) / 10).toString();

async function refreshAlerts() {
  const alerts = await getJSON("/api/alerts?limit=40");

  const threshold = alerts.filter((a) => a.type === "threshold");
  const ml = alerts.filter((a) => a.type === "ml_anomaly");

  renderAlerts("thresholdAlerts", threshold, (a) =>
    `<span class="badge ${a.metric}">${a.metric}</span>
     <span class="msg">${esc(a.message)}</span>`
  , "Пока тихо — пороги не превышались.");

  renderAlerts("mlAlerts", ml, (a) =>
    `<span class="badge conf">${Math.round(a.confidence * 100)}%</span>
     <span class="msg">${esc(a.message)}</span>`
  , "Модель не видит аномалий.");
}

function renderAlerts(listId, items, body, emptyText) {
  const ul = document.getElementById(listId);
  if (!items.length) {
    ul.innerHTML = `<li class="empty">${emptyText}</li>`;
    return;
  }
  ul.innerHTML = items
    .map(
      (a) => `<li>
        <span class="when">${new Date(a.created_at).toLocaleTimeString("ru-RU")}</span>
        ${body(a)}
      </li>`
    )
    .join("");
}

const esc = (s) =>
  s.replace(/[&<>"']/g, (c) =>
    ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c])
  );

async function refreshHealth() {
  try {
    const h = await getJSON("/health");
    document.getElementById("pulse").classList.remove("down");
    for (const [svc, status] of Object.entries(h)) {
      const el = document.querySelector(`.svc[data-svc="${svc}"]`);
      if (el) el.className = "svc " + (status === "ok" ? "ok" : "down");
    }
  } catch {
    document.getElementById("pulse").classList.add("down");
    document
      .querySelectorAll(".svc")
      .forEach((el) => (el.className = "svc down"));
  }
}

/* ---------- цикл обновления ---------- */

async function tick() {
  try {
    await refreshHosts();
    await Promise.all([refreshMetrics(), refreshAlerts(), refreshHealth()]);
  } catch (err) {
    console.error("ошибка обновления:", err);
    refreshHealth();
  }
}

document.getElementById("hostSelect").addEventListener("change", (e) => {
  currentHost = e.target.value;
  tick();
});

tick();
setInterval(tick, POLL_MS);
