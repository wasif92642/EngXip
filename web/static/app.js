import { Phone } from "./sip.js";

const $ = (id) => document.getElementById(id);
let phone, onHold = false;

$("ws").value = location.protocol === "https:" ? `wss://${location.hostname}:7443` : `ws://${location.hostname}:5066`;

async function microphone() {
  if (!$("testtone").checked) return navigator.mediaDevices.getUserMedia({ audio: true });
  const ctx = new AudioContext();
  const osc = new OscillatorNode(ctx, { frequency: 440 });
  const out = ctx.createMediaStreamDestination();
  osc.connect(new GainNode(ctx, { gain: 0.2 })).connect(out);
  osc.start();
  return out.stream;
}

function state(name, detail = "") {
  $("status").textContent = detail ? `${name} (${detail})` : name;
  const talking = name === "talking" || name === "on hold";
  const busy = talking || ["calling", "ringing", "incoming"].includes(name);
  $("call").disabled = busy || !phone;
  $("answer").disabled = name !== "incoming";
  $("hangup").disabled = !busy;
  $("hold").disabled = $("transfer").disabled = !talking;
  if (!talking) onHold = false;
  $("hold").textContent = onHold ? "Resume" : "Hold";
}

const run = (fn) => async () => {
  try {
    await fn();
  } catch (e) {
    await phone?.hangup(); // tell the PBX, so the other side is not left hanging
    state("error", e.message);
  }
};

$("register").onclick = run(async () => {
  phone?.ws.close();
  phone = new Phone({
    url: $("ws").value, user: $("ext").value.trim(), password: $("pass").value,
    stream: microphone, onState: state, onRemote: (s) => ($("remote").srcObject = s),
  });
  state("registering");
  await phone.connect();
});
$("call").onclick = run(() => phone.dial($("number").value.trim()));
$("answer").onclick = run(() => phone.answer());
$("hangup").onclick = run(() => phone.hangup());
$("hold").onclick = run(() => { onHold = !onHold; return phone.hold(onHold); });
$("transfer").onclick = run(() => phone.transfer($("number").value.trim()));
for (const d of "123456789*0#") {
  const b = document.createElement("button");
  b.textContent = d;
  b.onclick = () => phone?.dtmf(d);
  $("pad").append(b);
}

// Console: trunk health and call diagnosis through the REST API.

const api = async (path, text) => {
  const res = await fetch("/api/v1/" + path, { headers: { Authorization: "Bearer " + $("key").value.trim() } });
  if (!res.ok) throw new Error(`${res.status} ${res.statusText}`);
  return text ? res.text() : res.json();
};

function table(id, head, rows) {
  const t = $(id);
  t.replaceChildren();
  for (const [i, cells] of [head, ...rows].entries()) {
    const tr = t.insertRow();
    for (const cell of cells) {
      const td = document.createElement(i ? "td" : "th");
      td.append(cell ?? "");
      tr.append(td);
    }
  }
}

const yesNo = (v) => (v === undefined ? "–" : v ? "yes" : "NO");

async function show(id) {
  const [call, ladder] = await Promise.all([api(`calls/${id}`), api(`calls/${id}/ladder`, true)]);
  const lines = [
    ...(call.diagnosis ?? []).map((d) => "! " + d),
    ...call.events.map((e) => `${e.time.slice(11, 23)}  ${e.text}`),
    "",
    ...(call.legs ?? []).map((l) => `${l.label}: ${l.kind} ${l.codec} rx=${l.rx_packets} tx=${l.tx_packets} lost=${l.lost} jitter=${l.jitter_ms.toFixed(1)}ms`),
    "",
    ladder,
  ];
  $("detail").textContent = lines.join("\n");
  $("detail").hidden = false;
}

async function refresh() {
  const [trunks, live, past] = await Promise.all([api("status/trunks"), api("calls"), api("history")]);
  table("trunks", ["Name", "Registered", "Reachable", "Calls", "Problem"],
    trunks.map((t) => [t.name, yesNo(t.registered), yesNo(t.reachable), String(t.active_calls),
      t.last_error ? `${t.last_code || ""} ${t.last_error}. ${t.hint ?? ""}` : ""]));
  table("calls", ["Time", "From", "To", "State", ""], [...live, ...past.slice(0, 20)].map((c) => {
    const b = document.createElement("button");
    b.textContent = "Debug";
    b.onclick = () => show(c.id);
    return [new Date(c.start).toLocaleTimeString(), c.from, c.to, c.sip_code ? `${c.state} ${c.sip_code}` : c.state, b];
  }));
}

let poll;
$("load").onclick = async () => {
  clearInterval(poll);
  const tick = () => refresh().then(
    () => ($("apistate").textContent = "connected"),
    (e) => ($("apistate").textContent = e.message));
  await tick();
  poll = setInterval(tick, 3000);
};
state("not registered");
