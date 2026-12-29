const $ = (id) => document.getElementById(id);
let key = "";

async function post(path, body) {
  const r = await fetch(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  const j = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(j.error || "Something went wrong. Please try again.");
  return j;
}

function show(text, bad) {
  $("msg").textContent = text;
  $("msg").className = "message " + (bad ? "bad" : "good");
}

async function unlock(k) {
  try {
    const s = await post("/api/setup/open", { key: k });
    key = k;
    sessionStorage.setItem("setup", k); // phones reload the tab when you switch apps
    $("f-webhook").textContent = s.webhook;
    $("f-home").textContent = s.home;
    $("f-tools").textContent = s.tools;
    $("qr").src = s.qr;
    $("scan").hidden = matchMedia("(pointer: coarse)").matches; // already on a phone
    $("unlock").hidden = true;
    $("steps").hidden = false;
    show(s.done ? "Omi is already connected. Saving again replaces the app." : "");
  } catch (e) { show(e.message, true); }
}

$("unlock").onsubmit = (e) => { e.preventDefault(); unlock($("key").value.trim()); };

document.querySelectorAll("[data-copy]").forEach((b) => {
  b.onclick = async () => {
    const el = $(b.dataset.copy);
    try {
      await navigator.clipboard.writeText(el.textContent);
      b.textContent = "Copied";
      setTimeout(() => { b.textContent = "Copy"; }, 1500);
    } catch {
      getSelection().selectAllChildren(el); // no clipboard here, so select it to copy by hand
    }
  };
});

$("save").onsubmit = async (e) => {
  e.preventDefault();
  try {
    await post("/api/setup/save", { key, id: $("appid").value, appKey: $("appkey").value });
    $("save").reset();
    show("Saved. Now install the app in Omi and open it.");
  } catch (err) { show(err.message, true); }
};

const given = location.hash.length > 1 ? decodeURIComponent(location.hash.slice(1)) : sessionStorage.getItem("setup");
if (location.hash) history.replaceState(null, "", location.pathname); // keep the key out of the history
if (given) unlock(given);
