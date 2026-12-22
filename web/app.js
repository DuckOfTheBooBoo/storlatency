"use strict";
const byId = id => document.getElementById(id);
const drive = byId("drive");
const series = byId("series");
const canvas = byId("chart");
const chart = canvas.getContext("2d");
const empty = byId("empty-chart");
const number = new Intl.NumberFormat(undefined, {maximumFractionDigits: 3});
const defaultWorkloads = [
  {ID:"sequential", Label:"Sequential read", Seconds:60, Depth:8, Block:"1 MiB"},
  {ID:"random", Label:"Random read", Seconds:120, Depth:1, Block:"4 KiB"},
  {ID:"queued", Label:"Queued random read", Seconds:120, Depth:32, Block:"4 KiB"},
  {ID:"streaming", Label:"Asset streaming", Seconds:300, Depth:8, Block:"Mixed blocks"}
];
const durations = seconds => `${seconds / 60} min`;
let drives = [];
let run;
let liveID = "";
let source;
let pending = false;

async function api(path, options) {
  const response = await fetch(path, options);
  if (!response.ok) throw new Error((await response.text()).trim());
  return response.json();
}

function selectedDrive() {
  return drives.find(item => item.ID === drive.value);
}

function setDriveStatus() {
  const selected = selectedDrive();
  byId("drive-status").textContent = selected
    ? selected.Blocked || `${selected.Profile.toUpperCase()} · Raw read access available`
    : "No supported native NVMe or SATA disks detected.";
}

async function loadDrives() {
  byId("refresh").disabled = true;
  try {
    const previous = drive.value;
    drives = await api("/api/drives");
    drive.replaceChildren();
    for (const item of drives) {
      const size = number.format(item.Size / 1e9);
      drive.add(new Option(`${item.ID} · ${item.Model || item.Profile.toUpperCase()} · ${size} GB`, item.ID));
    }
    if (drives.some(item => item.ID === previous)) drive.value = previous;
    else if (drives.some(item => !item.Blocked)) drive.value = drives.find(item => !item.Blocked).ID;
    if (!drives.length) drive.add(new Option("No supported drives", ""));
    setDriveStatus();
  } catch (error) {
    drives = [];
    drive.replaceChildren(new Option("Drive discovery unavailable", ""));
    byId("drive-status").textContent = error.message;
  } finally {
    byId("refresh").disabled = false;
    render();
  }
}

function definitions() {
  const profile = (run?.Drive || selectedDrive())?.Profile;
  return defaultWorkloads.map(test => test.ID === "queued" && profile === "hdd" ? {...test, Depth:8} : test);
}

function render() {
  const allowed = selectedDrive() && !selectedDrive().Blocked && !liveID && !pending;
  drive.disabled = !drives.length || pending;
  byId("all").disabled = !allowed;
  byId("current").hidden = !run || run.ID === liveID;
  byId("current").textContent = liveID ? "Back to current" : "Clear view";
  const status = byId("run-status");
  status.textContent = run?.State || (liveID ? "Running" : "Idle");
  status.dataset.active = String(status.textContent === "Running");
  const target = byId("result-target");
  target.hidden = !run;
  target.textContent = run ? `${run.Drive.Model || run.Drive.ID} · ${run.Drive.ID} · ${new Date(run.Started).toLocaleString()}` : "";
  const selected = series.value;
  const rows = byId("rows");
  const focusedTest = document.activeElement?.dataset.test;
  rows.replaceChildren();
  series.replaceChildren();
  for (const definition of definitions()) {
    const step = run?.Steps.find(item => item.Workload.ID === definition.ID);
    const workout = step?.Workload || definition;
    const row = rows.insertRow();
    const label = document.createElement("th");
    label.scope = "row";
    label.textContent = workout.Label;
    const detail = document.createElement("small");
    detail.textContent = `${definition.Block} · QD${workout.Depth} · ${durations(workout.Seconds)}${step ? " · " + step.State : ""}`;
    label.append(detail);
    row.append(label);
    for (const key of ["MBps","IOPS","MeanMS","P999MS","MaxMS"]) {
      const cell = row.insertCell();
      if (key === "MBps") cell.className = "speed";
      cell.textContent = step?.Result ? number.format(step.Result[key]) : "—";
    }
    const action = document.createElement("button");
    action.type = "button";
    action.className = "secondary";
    action.dataset.test = workout.ID;
    action.textContent = "Run";
    action.setAttribute("aria-label", "Run " + workout.Label.toLowerCase());
    action.disabled = !allowed;
    action.addEventListener("click", () => start(workout.ID));
    row.insertCell().append(action);
    if (focusedTest === workout.ID) action.focus({preventScroll:true});
    series.add(new Option(workout.Label, workout.ID));
  }
  series.value = selected || run?.Steps[0]?.Workload.ID || "sequential";
  const notes = [...(run?.Notes || []), ...(run?.Steps || []).filter(step => step.Error).map(step => `${step.Workload.Label}: ${step.Error}`)];
  const errors = byId("errors");
  errors.hidden = !notes.length;
  errors.textContent = notes.join(" · ");
  const files = byId("files");
  files.replaceChildren();
  for (const name of run?.Files || []) {
    const link = document.createElement("a");
    link.textContent = name;
    link.href = `/api/runs/${run.ID}/files/${encodeURIComponent(name)}`;
    const item = document.createElement("li");
    item.append(link);
    files.append(item);
  }
  byId("evidence").hidden = !files.children.length;
  drawChart();
}

function drawChart() {
  const width = canvas.clientWidth;
  const height = canvas.clientHeight;
  if (!width || !height) return;
  const pixel = window.devicePixelRatio || 1;
  canvas.width = width * pixel;
  canvas.height = height * pixel;
  chart.scale(pixel, pixel);
  const samples = run?.Samples?.filter(point => point.Test === series.value) || [];
  empty.hidden = samples.length > 0;
  const left = 45, right = width - 17, top = 14, bottom = height - 28;
  const extent = Math.max(1, ...(samples.map(point => point.Second)));
  const test = definitions().find(item => item.ID === series.value);
  const end = Math.max(extent, test?.Seconds || 60);
  const upper = Math.max(0, ...samples.map(item => item.MBps));
  const interval = 10 ** Math.floor(Math.log10(upper || 100));
  const peak = Math.max(1, Math.ceil(upper / interval)) * interval;
  chart.font = "11px Inter, sans-serif";
  chart.fillStyle = "#18251f";
  chart.strokeStyle = "#edf2ef";
  chart.textAlign = "right";
  chart.textBaseline = "middle";
  for (let i = 0; i <= 4; i++) {
    const y = bottom - (bottom - top) * i / 4;
    chart.fillText(number.format(peak * i / 4), left - 7, y);
    chart.beginPath();
    chart.moveTo(left, y);
    chart.lineTo(right, y);
    chart.stroke();
  }
  chart.textAlign = "center";
  for (let i = 0; i <= 4; i++) {
    chart.fillText(`${number.format(end * i / 4)}s`, left + (right - left) * i / 4, bottom + 16);
  }
  if (!samples.length) return;
  const coordinates = samples.map(point => [
    left + point.Second / end * (right - left),
    bottom - point.MBps / peak * (bottom - top)
  ]);
  chart.beginPath();
  for (const [index, [x,y]] of coordinates.entries()) {
    if (index === 0) chart.moveTo(x,y);
    else chart.lineTo(x,y);
  }
  const [lastX,lastY] = coordinates.at(-1);
  chart.lineTo(lastX,bottom);
  chart.lineTo(coordinates[0][0],bottom);
  chart.closePath();
  chart.fillStyle = "#a7edbd";
  chart.fill();
  chart.beginPath();
  for (const [index,[x,y]] of coordinates.entries()) {
    if (index === 0) chart.moveTo(x,y);
    else chart.lineTo(x,y);
  }
  chart.strokeStyle = "#18251f";
  chart.lineWidth = 2;
  chart.stroke();
  chart.beginPath();
  chart.arc(lastX,lastY,3,0,2*Math.PI);
  chart.fillStyle = "#18251f";
  chart.fill();
}

async function loadHistory() {
  const list = byId("history");
  try {
    const entries = await api("/api/runs");
    list.replaceChildren();
    entries.sort((a,b) => b.Started.localeCompare(a.Started));
    const active = entries.find(item => item.State === "Running");
    liveID = active?.ID || "";
    if (!entries.length) {
      const message = document.createElement("p");
      message.textContent = "No saved runs yet.";
      list.append(message);
    }
    for (const item of entries) {
      const button = document.createElement("button");
      const name = document.createElement("span");
      const time = document.createElement("small");
      name.textContent = `${item.Drive.Model || item.Drive.ID} · ${item.State}`;
      time.textContent = new Date(item.Started).toLocaleString();
      button.append(name,time);
      button.addEventListener("click", () => openRun(item.ID));
      list.append(button);
    }
    if (liveID && !source && !run) openRun(liveID);
    render();
  } catch (error) {
    list.textContent = error.message;
  }
}

function openRun(id, requestedTest) {
  if (source) source.close();
  const events = new EventSource(`/api/runs/${id}/events`);
  source = events;
  let first = true;
  events.onmessage = event => {
    if (events !== source) return;
    run = JSON.parse(event.data);
    if (first) {
      series.value = requestedTest === "all" ? "sequential" : requestedTest || run.Steps[0].Workload.ID;
      first = false;
    }
    if (run.State !== "Running") {
      events.close();
      source = undefined;
      loadHistory();
    }
    render();
  };
  events.onerror = () => {
    if (events !== source) return;
    byId("run-status").textContent = events.readyState === EventSource.CLOSED ? "Stream unavailable" : "Reconnecting";
    if (events.readyState === EventSource.CLOSED) source = undefined;
  };
}

async function start(test) {
  if (pending || liveID) return;
  pending = true;
  render();
  try {
    const {ID} = await api("/api/runs", {
      method:"POST",
      headers:{"Content-Type":"application/json"},
      body:JSON.stringify({Drive:drive.value, Test:test})
    });
    liveID = ID;
    run = undefined;
    openRun(ID, test);
  } catch (error) {
    byId("drive-status").textContent = error.message;
    await loadHistory();
  } finally {
    pending = false;
    render();
  }
}

byId("all").addEventListener("click", () => start("all"));
byId("refresh").addEventListener("click", loadDrives);
byId("current").addEventListener("click", () => {
  if (source) source.close();
  source = undefined;
  run = undefined;
  if (liveID) openRun(liveID);
  render();
});
drive.addEventListener("change", () => { setDriveStatus(); render(); });
series.addEventListener("change", drawChart);
new ResizeObserver(drawChart).observe(canvas);
render();
loadDrives();
loadHistory();

setInterval(() => { if (liveID && run?.ID !== liveID && !pending) loadHistory(); }, 5000);
