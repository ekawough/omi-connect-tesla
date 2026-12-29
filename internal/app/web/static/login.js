const $ = (id) => document.getElementById(id);
const uid = $("login").dataset.uid;

async function post(path, body) {
  const r = await fetch(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  const j = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(j.error || "Something went wrong. Please try again.");
  return j;
}

function show(text, bad) {
  $("msg").textContent = text;
  $("msg").className = "message" + (bad ? " bad" : "");
}

async function send(button) {
  button.disabled = true;
  show("Sending");
  try {
    await post("/api/code", { uid });
    $("send").hidden = true;
    $("codeform").hidden = false;
    $("code").focus();
    show("Look for a notification from Omi.");
  } catch (e) { show(e.message, true); }
  button.disabled = false;
}

$("send").onclick = () => send($("send"));
$("resend").onclick = () => send($("resend"));
$("codeform").onsubmit = async (e) => {
  e.preventDefault();
  try {
    await post("/api/login", { uid, code: $("code").value });
    location.replace("/");
  } catch (err) { show(err.message, true); }
};
