const $ = (id) => document.getElementById(id);
let last = null;     // latest status of the car
let newest = "";     // newest history line we have drawn
let busy = false;

async function api(path, body) {
  const opt = body === undefined ? {} : { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) };
  let r;
  try { r = await fetch(path, opt); } catch { throw new Error("You seem to be offline. Please try again."); }
  if (r.status === 401) { location.reload(); throw new Error("Signed out."); }
  const j = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(j.error || "Something went wrong. Please try again.");
  return j;
}

function say(text, kind) {
  $("msg").textContent = text;
  $("msg").className = "message " + (kind || "");
}

// Each button offers what makes sense for the car right now.
const buttons = [
  (s) => s && !s.locked ? ["lock", "Lock"] : ["unlock", "Unlock"],
  (s) => s && s.climate_on ? ["climate_off", "Climate off"] : ["climate_on", "Climate on"],
  (s) => s && s.trunk_open ? ["trunk", "Close trunk"] : ["trunk", "Open trunk"],
  () => ["frunk", "Open frunk"],
  (s) => s && s.charge_port_open ? ["charge_port_close", "Close charge port"] : ["charge_port_open", "Open charge port"],
  (s) => s && s.windows_open ? ["windows_close", "Close windows"] : ["windows_vent", "Vent windows"],
  () => ["flash", "Flash lights"],
  () => ["honk", "Honk"],
];
buttons.forEach(() => {
  const b = document.createElement("button");
  b.className = "button";
  b.onclick = () => run(b.dataset.action, b.textContent);
  $("buttons").append(b);
});

function drawButtons() {
  [...$("buttons").children].forEach((b, i) => {
    const [action, label] = buttons[i](last);
    b.dataset.action = action;
    b.textContent = label;
    b.disabled = busy;
  });
}

function ago(t) {
  const s = (Date.now() - new Date(t)) / 1000;
  if (s < 60) return "just now";
  if (s < 5400) return Math.round(s / 60) + " min ago";
  if (s < 129600) return Math.round(s / 3600) + " hr ago";
  return Math.round(s / 86400) + " days ago";
}

function drawCar(s) {
  last = s;
  const c = $("car").classList;
  c.toggle("asleep", s.asleep);
  c.toggle("frunk", s.frunk_open);
  c.toggle("trunk", s.trunk_open);
  c.toggle("window", s.windows_open);
  c.toggle("port", s.charge_port_open);
  c.toggle("climate", s.climate_on);
  $("where").textContent = s.asleep ? "Asleep. Last seen " + ago(s.as_of) : s.climate_on ? "Awake. Climate on, " + s.target_f + "°" : "Awake. " + s.inside_f + "° inside";
  $("lockstate").textContent = s.locked ? "Locked" : "Unlocked";
  $("lockstate").classList.toggle("open", !s.locked);
  $("pct").textContent = s.battery + "%";
  $("range").textContent = s.range_miles + " miles" + (s.charging === "Charging" ? ", charging" : "");
  $("fill").style.width = s.battery + "%";
  $("limit").style.left = s.charge_limit + "%";
  drawButtons();
}

const labels = {
  lock: "Lock", unlock: "Unlock", trunk: "Trunk", frunk: "Frunk", climate_on: "Climate on", climate_off: "Climate off",
  set_temp: "Set temperature", defrost: "Defrost", seat_heat_on: "Seat heater on", seat_heat_off: "Seat heater off",
  charge_start: "Start charging", charge_stop: "Stop charging", charge_limit: "Charge limit", charge_port_open: "Open charge port",
  charge_port_close: "Close charge port", flash: "Flash lights", honk: "Honk", windows_vent: "Vent windows", windows_close: "Close windows",
  sentry_on: "Sentry on", sentry_off: "Sentry off", remote_start: "Start the car", status: "Check the car",
};

function animate(action) {
  if (action !== "flash" && action !== "honk") return;
  $("car").classList.add(action);
  setTimeout(() => $("car").classList.remove(action), 1500);
}

function drawHistory(list) {
  const first = list.length ? list[0].at + list[0].action : "none";
  if (first === newest) return false;
  const fresh = newest !== "";
  newest = first;
  $("history").replaceChildren(...list.map((e) => {
    const li = document.createElement("li"), a = document.createElement("span"), b = document.createElement("span");
    a.textContent = (labels[e.action] || e.action) + (e.ok ? "" : ". " + e.detail);
    if (!e.ok) a.className = "bad";
    b.textContent = (e.ms / 1000).toFixed(1) + " s" + (e.woke ? " with wake up" : "") + ", " + ago(e.at);
    li.append(a, b);
    return li;
  }));
  if (!list.length) $("history").innerHTML = "<li>Nothing yet. Try “Hey Tesla, flash the lights.”</li>";
  if (fresh && list.length && list[0].ok) animate(list[0].action);
  return fresh;
}

async function readCar() {
  const r = await api("/api/status");
  if (r.status) drawCar(r.status);
  else if (!r.ok) $("where").textContent = r.text;
}

async function load(checkKey) {
  const s = await api("/api/state" + (checkKey ? "?key=1" : ""));
  $("app").hidden = !s.connected;
  $("none").hidden = s.connected;
  if (!s.connected) return s;
  $("name").textContent = s.car_name;
  $("expired").hidden = !s.signed_out;
  if (checkKey) {
    $("pair").hidden = !s.pair_url;
    if (s.pair_url) $("pairlink").href = s.pair_url;
  }
  $("owner").checked = s.owner_voice;
  $("sleep").hidden = !s.demo;
  $("disconnect").textContent = s.demo ? "Leave the demo car" : "Disconnect my Tesla";
  $("carpick").hidden = s.cars.length < 2;
  if (document.activeElement !== $("cars")) {
    $("cars").replaceChildren(...s.cars.map((c) => new Option(c.name, c.id, c.chosen, c.chosen)));
  }
  s.changed = drawHistory(s.history);
  return s;
}

async function during(text, work) {
  if (busy) return;
  busy = true;
  drawButtons();
  say(text);
  // A sleeping car can take half a minute. Say so rather than look stuck.
  const slow = setTimeout(() => say("Still working. A sleeping car can take up to a minute."), 2000);
  try { await work(); } catch (e) { say(e.message, "bad"); }
  clearTimeout(slow);
  busy = false;
  drawButtons();
}

function run(action, label) {
  return during(`Sending: ${label}`, async () => {
    const r = await api("/api/run", { name: action });
    say(r.text, r.ok ? "good" : "bad");
    await load();
    await readCar();
  });
}

function speak(text) {
  return during("Sending", async () => {
    const r = await api("/api/say", { text });
    say(r.text, r.heard ? "good" : "");
    await load();
    await readCar();
  });
}

$("say").onsubmit = (e) => {
  e.preventDefault();
  const t = $("text").value.trim();
  if (t) speak(t).then(() => $("text").select());
};

const Rec = window.SpeechRecognition || window.webkitSpeechRecognition;
if (Rec) {
  $("mic").hidden = false;
  $("mic").onclick = () => {
    const rec = new Rec();
    rec.lang = "en-US";
    $("mic").classList.add("live");
    say("Listening. Start with “Hey Tesla”.");
    rec.onresult = (e) => { const t = e.results[0][0].transcript; $("text").value = t; speak(t); };
    rec.onerror = () => say("The microphone did not work. You can type instead.", "bad");
    rec.onend = () => $("mic").classList.remove("live");
    rec.start();
  };
}

$("refresh").onclick = () => readCar().catch((e) => say(e.message, "bad"));
$("owner").onchange = (e) => api("/api/settings", { owner_voice: e.target.checked }).then(() => say("Saved", "good"), (err) => { e.target.checked = !e.target.checked; say(err.message, "bad"); });
$("cars").onchange = (e) => api("/api/settings", { car: Number(e.target.value) }).then(() => location.reload(), (err) => say(err.message, "bad"));
$("sleep").onclick = () => api("/api/sleep", {}).then(readCar).then(() => say("The demo car is asleep. Give it a command to see it wake."), (e) => say(e.message, "bad"));
$("trydemo").onclick = () => api("/api/demo-car", {}).then(() => location.reload(), (e) => { $("nonemsg").textContent = e.message; });

// Two taps, because it cannot be undone by accident.
let sure = false;
$("disconnect").onclick = async () => {
  if (!sure) { sure = true; $("disconnect").textContent = "Tap again to confirm"; setTimeout(() => { sure = false; load().catch(() => {}); }, 4000); return; }
  try {
    const r = await api("/api/disconnect", {});
    location.href = r.revoke_url || "/";
  } catch (e) { say(e.message, "bad"); }
};

(async () => {
  try {
    const s = await load(true);
    if (s.connected && !s.signed_out) await readCar();
  } catch (e) { $("app").hidden = false; $("where").textContent = e.message; }
  drawButtons();
  // Pick up commands spoken to Omi while this page is open. This asks our server
  // only. The car is read again only when something has happened.
  setInterval(async () => {
    if (document.hidden || busy) return;
    try { if ((await load()).changed) await readCar(); } catch { /* the next try may work */ }
  }, 2000);
})();
