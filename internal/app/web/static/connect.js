const $ = (id) => document.getElementById(id);
const steps = ["signin", "approve", "again", "policy", "choose", "done"];
let step = "";
let newest = null; // time of the newest command when the page opened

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

function show(name) {
  step = name;
  steps.forEach((s) => { $(s).hidden = s !== name; });
  $("settings").hidden = name === "signin" || name === "choose" || name === "policy";
}

// load asks our server where this person is. With check it also asks Tesla if
// the car has approved us.
async function load(check) {
  const s = await api("/api/state" + (check ? "?key=1" : ""));
  if (!s.connected) return fresh ? undefined : show("signin");
  $("name").textContent = s.demo ? "Your pretend car" : s.car_name || "Your car";
  $("owner").checked = s.owner_voice;
  $("disconnect").textContent = s.demo ? "Stop using the pretend car" : "Disconnect and delete my data";
  $("carpick").hidden = s.cars.length < 2;
  if (document.activeElement !== $("cars")) {
    $("cars").replaceChildren(...s.cars.map((c) => new Option(c.name, c.id, c.chosen, c.chosen)));
  }
  if (s.signed_out) return show("again");
  if (check) {
    if (s.pair_url) $("pairlink").href = s.pair_url;
    show(s.pair_url ? "approve" : !s.privacy_agreed ? "policy" : s.voice_chosen ? "done" : "choose");
    if (s.key_unknown) say("We could not ask Tesla if your car approved this. If a command fails, open this page again.");
  }
  const last = s.history[0];
  if (newest === null) newest = last ? last.at : "";
  else if (last && last.at !== newest) {
    newest = last.at;
    $("heard").textContent = last.ok ? "Heard you. Your car did it in " + (last.ms / 1000).toFixed(1) + " seconds." : "Heard you, but it did not work. " + last.detail;
    $("heard").hidden = false;
  }
}

const retry = (e) => say(e.message, "bad");

$("recheck").onclick = async () => {
  say("Asking Tesla");
  try {
    await load(true);
    say(step === "approve" ? "Your car has not approved it yet. It can take a minute." : "", "");
  } catch (e) { retry(e); }
};
const choose = (strict) => {
  if (fresh) {
    api("/api/begin", { privacy: true, voice: strict ? "strict" : "quick", risk: !strict }).then(() => { location.href = "/connect"; }, retry);
    return;
  }
  api("/api/settings", { owner_voice: strict, risk: !strict }).then(() => load(true)).catch(retry);
};
$("privacy").onchange = (e) => { $("tesla").disabled = !e.target.checked; };
// A new person chooses how it unlocks before signing in to Tesla.
let fresh = false;
$("tesla").onclick = () => { fresh = true; show("choose"); };
$("privacy2").onchange = (e) => { $("agreed").disabled = !e.target.checked; };
$("agreed").onclick = () => api("/api/settings", { privacy: true }).then(() => load(true)).catch(retry);
$("agree").onchange = (e) => { $("quick").disabled = !e.target.checked; };
$("quick").onclick = () => choose(false);
$("strict").onclick = () => choose(true);
$("trydemo").onclick = () => api("/api/demo-car", {}).then(() => location.reload(), retry);
// Turning the careful setting off goes through the risk box, never straight to saving.
$("owner").onchange = (e) => {
  if (!e.target.checked) { e.target.checked = true; $("agree").checked = false; $("quick").disabled = true; show("choose"); return; }
  api("/api/settings", { owner_voice: true }).then(() => say("Saved", "good"), (err) => { e.target.checked = false; retry(err); });
};
$("cars").onchange = (e) => api("/api/settings", { car: Number(e.target.value) }).then(() => location.reload(), retry);

// Two taps, because it cannot be undone.
let sure = false;
$("disconnect").onclick = async () => {
  if (!sure) {
    sure = true;
    $("disconnect").textContent = "Tap again to confirm";
    setTimeout(() => { sure = false; load().catch(() => {}); }, 4000);
    return;
  }
  try { location.href = (await api("/api/disconnect", {})).revoke_url || "/"; } catch (e) { retry(e); }
};

// Coming back from the Tesla app should just work, without a tap.
document.addEventListener("visibilitychange", () => {
  if (!document.hidden && step === "approve") load(true).catch(() => {});
});
load(true).catch(retry);
setInterval(() => { if (!document.hidden && step === "done") load().catch(() => {}); }, 2000);
