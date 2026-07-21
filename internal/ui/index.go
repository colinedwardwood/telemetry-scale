package ui

// indexHTML is a self-contained live sizing view (no external assets).
const indexHTML = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Telemetry Scale</title>
<style>
  :root {
    --bg: #f3efe6;
    --ink: #1c1a16;
    --muted: #5c574e;
    --line: #d4cbb8;
    --panel: #fffdf8;
    --accent: #0b6e4f;
    --warn: #8a5a00;
  }
  * { box-sizing: border-box; }
  body {
    margin: 0;
    color: var(--ink);
    background:
      radial-gradient(ellipse 80% 50% at 10% -10%, #e7f0ea 0%, transparent 55%),
      var(--bg);
    font: 15px/1.45 "Iowan Old Style", "Palatino Linotype", Palatino, "Book Antiqua", Georgia, serif;
  }
  main {
    max-width: 960px;
    margin: 0 auto;
    padding: 2rem 1.25rem 3rem;
  }
  header {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    justify-content: space-between;
    gap: 0.75rem 1.5rem;
    margin-bottom: 1.75rem;
    border-bottom: 1px solid var(--line);
    padding-bottom: 1rem;
  }
  h1 {
    margin: 0;
    font-size: 1.75rem;
    letter-spacing: -0.02em;
    font-weight: 700;
  }
  .meta { color: var(--muted); font-size: 0.95rem; }
  .pill {
    display: inline-block;
    padding: 0.15rem 0.55rem;
    border: 1px solid var(--line);
    background: var(--panel);
    text-transform: uppercase;
    letter-spacing: 0.04em;
    font-size: 0.75rem;
  }
  .pill.low { color: var(--warn); }
  .pill.medium, .pill.high { color: var(--accent); }
  .grid {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 1rem;
    margin-bottom: 2rem;
  }
  @media (max-width: 720px) {
    .grid { grid-template-columns: 1fr; }
  }
  section.signal {
    background: var(--panel);
    border: 1px solid var(--line);
    padding: 1rem 1.1rem 1.15rem;
  }
  section.signal h2 {
    margin: 0 0 0.75rem;
    font-size: 0.8rem;
    text-transform: uppercase;
    letter-spacing: 0.06em;
    color: var(--muted);
    font-weight: 600;
  }
  .stat {
    display: flex;
    justify-content: space-between;
    gap: 1rem;
    padding: 0.25rem 0;
    border-top: 1px solid var(--line);
  }
  .stat:first-of-type { border-top: 0; }
  .stat .label { color: var(--muted); }
  .stat .value {
    font-variant-numeric: tabular-nums;
    font-family: "SF Mono", "Menlo", Consolas, monospace;
    font-size: 0.92rem;
  }
  h3 {
    margin: 0 0 0.75rem;
    font-size: 1.05rem;
  }
  table {
    width: 100%;
    border-collapse: collapse;
    background: var(--panel);
    border: 1px solid var(--line);
    font-size: 0.9rem;
  }
  th, td {
    text-align: left;
    padding: 0.55rem 0.7rem;
    border-bottom: 1px solid var(--line);
    font-variant-numeric: tabular-nums;
  }
  th {
    color: var(--muted);
    font-weight: 600;
    font-size: 0.75rem;
    text-transform: uppercase;
    letter-spacing: 0.04em;
  }
  td.num, th.num { text-align: right; font-family: "SF Mono", "Menlo", Consolas, monospace; }
  .notes {
    margin-top: 1.5rem;
    color: var(--muted);
    font-size: 0.9rem;
  }
  .notes li { margin: 0.25rem 0; }
  .err { color: #8b1e1e; margin: 1rem 0; }
  footer {
    margin-top: 2rem;
    color: var(--muted);
    font-size: 0.85rem;
  }
</style>
</head>
<body>
<main>
  <header>
    <div>
      <h1>Telemetry Scale</h1>
      <div class="meta" id="capture">Loading capture…</div>
    </div>
    <div>
      <span class="pill" id="confidence">—</span>
      <span class="meta" id="updated"></span>
    </div>
  </header>
  <p class="err" id="error" hidden></p>
  <div class="grid" id="totals"></div>
  <h3>By source</h3>
  <table>
    <thead>
      <tr>
        <th>Source</th>
        <th class="num">Active series</th>
        <th class="num">Projected DPM</th>
        <th class="num">Logs GB/mo</th>
        <th class="num">Traces GB/mo</th>
      </tr>
    </thead>
    <tbody id="by-source"></tbody>
  </table>
  <div id="facet-wrap" hidden>
    <h3 style="margin-top:1.75rem">By facet</h3>
    <table>
      <thead>
        <tr>
          <th>Facet</th>
          <th class="num">Active series</th>
          <th class="num">Projected DPM</th>
          <th class="num">Logs GB/mo</th>
          <th class="num">Traces GB/mo</th>
        </tr>
      </thead>
      <tbody id="by-facet"></tbody>
    </table>
  </div>
  <ul class="notes" id="notes"></ul>
  <footer>Read-only live view · refreshes every 2s · no auth · bind to localhost on untrusted networks</footer>
</main>
<script>
const esc = (s) => String(s)
  .replace(/&/g, "&amp;")
  .replace(/</g, "&lt;")
  .replace(/>/g, "&gt;")
  .replace(/"/g, "&quot;");
const fmt = (n, d=1) => {
  if (n === undefined || n === null || Number.isNaN(n)) return "0";
  return Number(n).toLocaleString(undefined, { maximumFractionDigits: d });
};
const signalCard = (title, rows) => {
  const body = rows.map(([label, value]) =>
    '<div class="stat"><span class="label">' + esc(label) + '</span><span class="value">' + esc(value) + '</span></div>'
  ).join("");
  return '<section class="signal"><h2>' + esc(title) + '</h2>' + body + '</section>';
};
const sourceRows = (map) => {
  const keys = Object.keys(map || {}).sort();
  if (!keys.length) return '<tr><td colspan="5">No data yet</td></tr>';
  return keys.map((k) => {
    const g = map[k] || {};
    const m = g.metrics || {}, l = g.logs || {}, tr = g.traces || {};
    return '<tr>' +
      '<td>' + esc(k) + '</td>' +
      '<td class="num">' + fmt(m.active_series || 0, 0) + '</td>' +
      '<td class="num">' + fmt(m.projected_dpm || 0, 1) + '</td>' +
      '<td class="num">' + fmt(l.projected_gb_month || 0, 3) + '</td>' +
      '<td class="num">' + fmt(tr.projected_gb_month || 0, 3) + '</td>' +
      '</tr>';
  }).join("");
};
async function refresh() {
  const errEl = document.getElementById("error");
  try {
    const res = await fetch("/api/report", { cache: "no-store" });
    if (!res.ok) throw new Error("HTTP " + res.status);
    const r = await res.json();
    errEl.hidden = true;
    const conf = document.getElementById("confidence");
    conf.textContent = r.confidence || "—";
    conf.className = "pill " + (r.confidence || "");
    document.getElementById("capture").textContent =
      (r.capture && r.capture.duration ? r.capture.duration : "0s") +
      " capture · started " +
      (r.capture && r.capture.started_at ? new Date(r.capture.started_at).toLocaleString() : "—");
    document.getElementById("updated").textContent = " · " + new Date().toLocaleTimeString();
    const t = r.totals || {};
    const m = t.metrics || {}, l = t.logs || {}, tr = t.traces || {};
    document.getElementById("totals").innerHTML =
      signalCard("Metrics", [
        ["Active series", fmt(m.active_series || 0, 0)],
        ["Samples/s", fmt(m.samples_per_second || 0, 2)],
        ["Projected DPM", fmt(m.projected_dpm || 0, 1)],
      ]) +
      signalCard("Logs", [
        ["Lines", fmt(l.lines || 0, 0)],
        ["Bytes/s", fmt(l.bytes_per_second || 0, 1)],
        ["Projected GB/mo", fmt(l.projected_gb_month || 0, 3)],
      ]) +
      signalCard("Traces", [
        ["Spans", fmt(tr.spans || 0, 0)],
        ["Bytes/s", fmt(tr.bytes_per_second || 0, 1)],
        ["Projected GB/mo", fmt(tr.projected_gb_month || 0, 3)],
      ]);
    document.getElementById("by-source").innerHTML = sourceRows(r.by_source);
    const facet = r.by_facet || {};
    const facetWrap = document.getElementById("facet-wrap");
    if (Object.keys(facet).length) {
      facetWrap.hidden = false;
      document.getElementById("by-facet").innerHTML = sourceRows(facet);
    } else {
      facetWrap.hidden = true;
    }
    const notes = r.notes || [];
    document.getElementById("notes").innerHTML = notes.map((n) => "<li>" + esc(n) + "</li>").join("");
  } catch (e) {
    errEl.hidden = false;
    errEl.textContent = "Failed to load report: " + e.message;
  }
}
refresh();
setInterval(refresh, 2000);
</script>
</body>
</html>
`
